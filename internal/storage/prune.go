package storage

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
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
	sessRoot := filepath.Join(root, "workspace", "sessions")

	if want[KindBackups] {
		_ = filepath.WalkDir(sessRoot, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !isBackupPath(p) {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return nil
			}
			old := info.ModTime().Before(cutoff)
			artifact := opts.BuildArtifacts && IsBuildArtifact(p)
			if old || artifact {
				plan.add(Item{Path: p, Kind: KindBackups, Bytes: info.Size(), Files: 1})
			}
			return nil
		})
	}

	for kind, rel := range map[Kind]string{
		KindLogs:      "logs",
		KindTraces:    "traces",
		KindClipboard: "clipboard-images",
	} {
		if !want[kind] {
			continue
		}
		_ = filepath.WalkDir(filepath.Join(root, rel), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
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

	if want[KindEmptySessions] {
		entries, err := os.ReadDir(sessRoot)
		if err != nil && !os.IsNotExist(err) {
			return Plan{}, err
		}
		emptyCut := now.AddDate(0, 0, -opts.EmptySessionDays)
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
