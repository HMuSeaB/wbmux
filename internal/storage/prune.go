package storage

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Plan 是一次清理的计划：要动哪些文件、共多少。
// 预演与执行共用同一份算出来的 Plan，避免"看到的和实际删的不一致"。
type Plan struct {
	Opts  Options `json:"-"`
	Items []Item  `json:"items"`
	Bytes int64   `json:"bytes"`
	Files int     `json:"files"`
}

// Item 是计划里的一条。Dir 为真表示整目录回收（空会话）。
type Item struct {
	Path  string `json:"path"`
	Kind  Kind   `json:"kind"`
	Bytes int64  `json:"bytes"`
	Files int    `json:"files"`
	Dir   bool   `json:"dir,omitempty"`
}

// Result 是执行结果。
type Result struct {
	TrashedBytes int64    `json:"trashedBytes"`
	Trashed      int      `json:"trashed"`
	Failed       int      `json:"failed"`
	Errors       []string `json:"errors,omitempty"`
}

// PlanPrune 按 kinds 算出要清理的东西。只读，不动文件。
//
// kinds 为空时按 KindOrder 全选；未知的 kind 直接报错——静默忽略会让
// "我明明勾了日志"变成没删，而界面显示成功。
func PlanPrune(root string, kinds []Kind, opts Options) (Plan, error) {
	opts = opts.Fill()
	plan := Plan{Opts: opts}
	want := map[Kind]bool{}
	if len(kinds) == 0 {
		for _, k := range KindOrder {
			want[k] = true
		}
	} else {
		for _, k := range kinds {
			if indexOf(k) == len(KindOrder) {
				return Plan{}, fmt.Errorf("未知的清理类别: %s", k)
			}
			want[k] = true
		}
	}

	now := time.Now()
	cutoff := now.AddDate(0, 0, -opts.Days)
	if opts.All {
		cutoff = now
	}
	sessRoot := filepath.Join(root, "workspace", "sessions")

	if want[KindBackups] {
		// 按「会话的 modify_backup 目录」为单位先聚合：如果这个目录里的文件
		// **全部**命中（够老，或者全是构建产物），就整目录回收一条，而不是
		// 逐文件。逐个移回收站在本机约 30–50ms/文件，一万七千个要十几分钟，
		// 用户会以为卡死；整目录一次 SHFileOperation 就完事。
		_ = filepath.WalkDir(sessRoot, func(p string, d fs.DirEntry, err error) error {
			if err != nil || !d.IsDir() || !isBackupPath(p+string(filepath.Separator)) {
				return nil
			}
			var total, selected int64
			var selectedBytes, totalBytes int64
			_ = filepath.WalkDir(p, func(f string, fd fs.DirEntry, ferr error) error {
				if ferr != nil || fd.IsDir() {
					return nil
				}
				info, ierr := fd.Info()
				if ierr != nil {
					return nil
				}
				total++
				totalBytes += info.Size()
				old := info.ModTime().Before(cutoff)
				artifact := opts.BuildArtifacts && IsBuildArtifact(f)
				if old || artifact {
					selected++
					selectedBytes += info.Size()
				}
				return nil
			})
			if selected == 0 {
				return nil
			}
			if selected == total {
				plan.add(Item{Path: p, Kind: KindBackups, Bytes: totalBytes, Files: int(total), Dir: true})
				return fs.SkipDir
			}
			// 只有一部分命中：退回逐文件，别把没到期的备份一起带走。
			_ = filepath.WalkDir(p, func(f string, fd fs.DirEntry, ferr error) error {
				if ferr != nil || fd.IsDir() {
					return nil
				}
				info, ierr := fd.Info()
				if ierr != nil {
					return nil
				}
				old := info.ModTime().Before(cutoff)
				artifact := opts.BuildArtifacts && IsBuildArtifact(f)
				if old || artifact {
					plan.add(Item{Path: f, Kind: KindBackups, Bytes: info.Size(), Files: 1})
				}
				return nil
			})
			return fs.SkipDir
		})
	}

	for kind, rel := range map[Kind]string{
		KindLogs:          "logs",
		KindTraces:        "traces",
		KindClipboard:     "clipboard-images",
		KindChangesDetail: "changes-detail",
		KindFileHistory:   "file-history",
	} {
		if !want[kind] {
			continue
		}
		_ = filepath.WalkDir(filepath.Join(root, rel), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				// 与 Scan 同一条约定：sandbox 走自己的按天判据，
				// 尤其"清全部(All)"时绝不能顺手把今天正在写的日志带走。
				if kind == KindLogs && strings.EqualFold(d.Name(), "sandbox") {
					return fs.SkipDir
				}
				return nil
			}
			info, err := d.Info()
			if err != nil || !info.ModTime().Before(cutoff) {
				return nil
			}
			plan.add(Item{Path: p, Kind: kind, Bytes: info.Size(), Files: 1})
			return nil
		})
	}

	if want[KindSandboxLogs] {
		sbPlan, err := PlanSandboxPrune(root, SandboxRetentionDays)
		if err != nil {
			return Plan{}, err
		}
		for _, it := range sbPlan.Items {
			plan.add(it)
		}
	}

	if want[KindEmptySessions] {
		entries, err := os.ReadDir(sessRoot)
		if err != nil && !os.IsNotExist(err) {
			return Plan{}, err
		}
		emptyCut := now.AddDate(0, 0, -opts.EmptySessionDays)
		if opts.All {
			emptyCut = now
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			dir := filepath.Join(sessRoot, e.Name())
			info, err := e.Info()
			if err != nil || !info.ModTime().Before(emptyCut) {
				continue
			}
			var size int64
			files := 0
			_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return nil
				}
				if fi, err := d.Info(); err == nil {
					size += fi.Size()
					files++
				}
				return nil
			})
			if size < opts.MinEmptyBytes {
				plan.add(Item{Path: dir, Kind: KindEmptySessions, Bytes: size, Files: files, Dir: true})
			}
		}
	}

	sort.SliceStable(plan.Items, func(i, j int) bool {
		a, b := plan.Items[i], plan.Items[j]
		if a.Kind != b.Kind {
			return indexOf(a.Kind) < indexOf(b.Kind)
		}
		return a.Bytes > b.Bytes
	})
	return plan, nil
}

func (p *Plan) add(it Item) {
	p.Items = append(p.Items, it)
	p.Bytes += it.Bytes
	p.Files += it.Files
}

// Execute 执行计划。trash 由调用方注入：生产传 sessions.MoveToTrash，
// 测试传假实现——测试绝不能碰真实回收站。
//
// 单个失败不中断：备份文件可能正被客户端占用，跳过它比整批放弃好，
// 但失败条目要逐条回给界面，不能只给一个"部分成功"。
func Execute(plan Plan, trash func(string) error) Result {
	var res Result
	for _, it := range plan.Items {
		if err := trash(it.Path); err != nil {
			res.Failed++
			if len(res.Errors) < 20 {
				res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", filepath.Base(it.Path), err))
			}
			continue
		}
		res.Trashed++
		res.TrashedBytes += it.Bytes
	}
	return res
}

// ExecuteBatched 与 Execute 同义，但把路径攒成批交给 batch 一次处理。
//
// 为什么需要：逐条移回收站在本机 30–50ms/次，上万条要十几分钟。批处理把
// 一万七千次系统调用压成几百次。批内失败无法定位到具体路径，所以**整批失败
// 就退化成逐条重试**——只有这样，返回里的 failed 才是可信的单条结果。
//
// 目录项不参与批处理：SHFileOperation 对目录与文件的处理方式不同，混在一批
// 里出问题时更难定位，而目录项本来就只有几十个。
func ExecuteBatched(plan Plan, batch func([]string) error, single func(string) error, chunk int) Result {
	if chunk <= 0 {
		chunk = 200
	}
	var res Result

	var files []Item
	for _, it := range plan.Items {
		if it.Dir {
			if err := single(it.Path); err != nil {
				res.Failed++
				if len(res.Errors) < 20 {
					res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", filepath.Base(it.Path), err))
				}
				continue
			}
			res.Trashed++
			res.TrashedBytes += it.Bytes
			continue
		}
		files = append(files, it)
	}

	paths := func(items []Item) []string {
		out := make([]string, len(items))
		for i, it := range items {
			out[i] = it.Path
		}
		return out
	}

	for start := 0; start < len(files); start += chunk {
		end := start + chunk
		if end > len(files) {
			end = len(files)
		}
		batchItems := files[start:end]
		if err := batch(paths(batchItems)); err != nil {
			// 批失败：逐条重试，才能把失败归到具体文件上
			for _, it := range batchItems {
				if e := single(it.Path); e != nil {
					res.Failed++
					if len(res.Errors) < 20 {
						res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", filepath.Base(it.Path), e))
					}
					continue
				}
				res.Trashed++
				res.TrashedBytes += it.Bytes
			}
			continue
		}
		for _, it := range batchItems {
			res.Trashed++
			res.TrashedBytes += it.Bytes
		}
	}
	return res
}
