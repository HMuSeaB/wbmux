// Package storage 盘点并清理客户端数据目录里的"缓存类"占用。
//
// # 管什么、不管什么
//
// 管：modify_backup（agent 改文件前的副本）、logs、traces、clipboard-images，
// 以及 workspace/sessions 下那些 0MB 的空壳会话目录。
//
// 不管：binaries（删了要重下）、plugins（已装插件）、blobs（历史对话里的
// 图片，删了对话就残缺）。这三类在 Audit 里**不出现**，免得界面上有人顺手勾上。
//
// # 为什么与 internal/sessions 分开
//
// sessions 包管的是"对话本身"（库行 + 正文 jsonl），删除不可逆，判据是
// keepDays/keepPerProject；这里管的是"客户端自己的缓存"，删掉只是变慢或
// 丢改前副本，判据是文件年龄。两者的风险面不同，混在一个包里会让
// "删除"这个动作的语义变模糊。
//
// # 为什么全部走回收站
//
// 备份是"改之前的副本"，删了没有第二次机会；日志是排障证据。都放回收站，
// 后悔能还原。Execute 的 trash 依赖注入，测试用假实现，不碰真实回收站。
package storage

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Kind 是可清理的类别。
type Kind string

const (
	KindBackups       Kind = "backups"       // modify_backup
	KindLogs          Kind = "logs"          // logs/（不含 sandbox 子目录）
	KindSandboxLogs   Kind = "sandboxLogs"   // logs/sandbox/<YYYYMMDD>/（命令审计日志）
	KindTraces        Kind = "traces"        // traces/
	KindClipboard     Kind = "clipboard"     // clipboard-images/
	KindChangesDetail Kind = "changesDetail" // changes-detail/（每会话的改动记录）
	KindFileHistory   Kind = "fileHistory"   // file-history/（每会话的文件历史版本）
	KindEmptySessions Kind = "emptySessions" // 0MB 且久未动的会话目录
)

// 类别顺序固定，界面按这个顺序渲染，别用 map 遍历。
var KindOrder = []Kind{
	KindBackups, KindLogs, KindSandboxLogs, KindTraces, KindClipboard,
	KindChangesDetail, KindFileHistory, KindEmptySessions,
}

var kindLabels = map[Kind]string{
	KindBackups:       "改前备份（modify_backup）",
	KindLogs:          "运行日志",
	KindSandboxLogs:   "沙箱审计日志",
	KindTraces:        "调试追踪",
	KindClipboard:     "剪贴板截图",
	KindChangesDetail: "改动明细（changes-detail）",
	KindFileHistory:   "文件历史版本（file-history）",
	KindEmptySessions: "空会话目录",
}

// Label 返回中文名，未登记的原样返回。
func (k Kind) Label() string {
	if v, ok := kindLabels[k]; ok {
		return v
	}
	return string(k)
}

// Options 是判据。零值会被 Fill 成默认值，调用方不必逐个填。
type Options struct {
	// Days 是"多久以前算旧"，作用于 backups/logs/traces/clipboard。
	Days int
	// EmptySessionDays 是空会话的判定年龄，比 Days 短——这类目录几乎没有内容。
	EmptySessionDays int
	// MinEmptyBytes 小于它的会话目录算空壳。默认 200KB：
	// 真正有对话的会话会带上 jsonl 与快照，不会小到这个量级。
	MinEmptyBytes int64
	// All 为真时忽略年龄判据：凡是这个类别里的东西都算可回收。
	//
	// 为什么需要：备份/日志默认留 14 天，可用户看到"占用 2.85GB、可回收 0 B"
	// 会以为清不掉（2026-12-03 用户的反馈）。事实是判据太保守，而界面上没有
	// 地方能表达"我现在就想全清"。
	All bool
	// BuildArtifacts 为真时，备份里的编译产物不论年龄都算可回收。
	// 它们能由重新构建得到，留着没有任何恢复价值，却是体积最贵的一类。
	BuildArtifacts bool
}

// Fill 补默认值：14 天、7 天、200KB。
func (o Options) Fill() Options {
	if o.Days <= 0 {
		o.Days = 14
	}
	if o.EmptySessionDays <= 0 {
		o.EmptySessionDays = 7
	}
	if o.MinEmptyBytes <= 0 {
		o.MinEmptyBytes = 200 * 1024
	}
	return o
}

// Category 是一类占用的统计结果。
type Category struct {
	Key   Kind   `json:"key"`
	Label string `json:"label"`
	// Dir 是该类别对应的目录，供界面「打开文件夹」在资源管理器里核对内容。
	// 同一类别可能散落在多个子目录（如 modify_backup 在每个会话下），
	// 这里给的是覆盖它的最上层目录。
	Dir   string `json:"dir,omitempty"`
	Bytes int64  `json:"bytes"`
	Files int    `json:"files"`
	// Reclaimable 是按当前判据**可回收**的部分：旧文件，或（备份里）
	// 能重新构建出来的产物。界面只承诺这个数，不承诺 Bytes。
	ReclaimableBytes int64 `json:"reclaimableBytes"`
	ReclaimableFiles int   `json:"reclaimableFiles"`
}

// Report 是一次盘点结果，只读。
type Report struct {
	Root       string     `json:"root"`
	Days       int        `json:"days"`
	Categories []Category `json:"categories"`
	TotalBytes int64      `json:"totalBytes"`
	// 会话目录总体情况，用来解释"空会话"这一类。
	SessionsTotal int `json:"sessionsTotal"`
	SessionsEmpty int `json:"sessionsEmpty"`
	// All 表示这次盘点忽略年龄判据（"清全部"模式）。
	All bool `json:"all"`
	// ExclusionsEnabled 表示排除规则的守护是否开着（用户在面板上点过补齐、
	// 且没点撤销）。界面据此显示"守护中"或"未启用"。
	ExclusionsEnabled bool `json:"exclusionsEnabled"`
}

// 编译产物的后缀与路径段。与 tools/wb-cleanup.ps1 里的表保持一致；
// 两边都改的时候别忘了对方（README 里写了这条约定）。
var artifactExts = []string{".pdb", ".ilk", ".exp", ".obj", ".lib", ".o", ".a", ".dylib"}

var artifactSegments = []string{`\target\`, `\obj\`, `\bin\release\`, `\bin\debug\`, ".dsym"}

// IsBuildArtifact 判断是不是编译产物副本。
// 只看文件名后缀与路径段，不看内容——备份里混着源码副本，不能按类型猜。
func IsBuildArtifact(path string) bool {
	lower := strings.ToLower(path)
	base := strings.ToLower(filepath.Base(lower))
	for _, ext := range artifactExts {
		if strings.HasSuffix(base, ext) {
			return true
		}
	}
	for _, seg := range artifactSegments {
		if strings.Contains(lower, seg) {
			return true
		}
	}
	return false
}

// isBackupPath 判断路径是否在某个 modify_backup 目录里。
// 注意这是**路径段**判断，不是文件名判断——用文件名永远匹配不到。
func isBackupPath(path string) bool {
	lower := strings.ToLower(path)
	return strings.Contains(lower, `\modify_backup\`) || strings.Contains(lower, "/modify_backup/")
}

// Scan 盘点一次。只读，不移动任何文件。
//
// 名字不叫 Audit：类型已经叫 Report，函数用 Scan 与 internal/sessions.Scan
// 的命名保持一致，读代码的人不用记两套词。
func Scan(root string, opts Options) (Report, error) {
	opts = opts.Fill()
	now := time.Now()
	cutoff := now.AddDate(0, 0, -opts.Days)
	if opts.All {
		cutoff = now
	}
	out := Report{Root: root, Days: opts.Days, ExclusionsEnabled: ExclusionsEnabled(root)}
	out.All = opts.All

	sums := map[Kind]*Category{}
	for _, k := range KindOrder {
		sums[k] = &Category{Key: k, Label: k.Label()}
	}

	// 1) 会话目录：备份与空壳一次性走完，避免对同一棵树走两遍。
	sessRoot := filepath.Join(root, "workspace", "sessions")
	if entries, err := os.ReadDir(sessRoot); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			out.SessionsTotal++
			dir := filepath.Join(sessRoot, e.Name())
			var dirBytes int64
			err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return nil
				}
				info, err := d.Info()
				if err != nil {
					return nil
				}
				dirBytes += info.Size()
				if !isBackupPath(p) {
					return nil
				}
				c := sums[KindBackups]
				c.Bytes += info.Size()
				c.Files++
				if info.ModTime().Before(cutoff) || (opts.BuildArtifacts && IsBuildArtifact(p)) {
					c.ReclaimableBytes += info.Size()
					c.ReclaimableFiles++
				}
				return nil
			})
			if err != nil {
				continue
			}
			// 空壳判定：整个目录小 + 久未动。用目录 mtime 而不是内部文件——
			// 空目录里只剩锁文件，文件 mtime 会被客户端反复刷新。
			if dirBytes < opts.MinEmptyBytes {
				emptyCut := now.AddDate(0, 0, -opts.EmptySessionDays)
				if opts.All {
					emptyCut = now
				}
				if info, err := e.Info(); err == nil && info.ModTime().Before(emptyCut) {
					out.SessionsEmpty++
					c := sums[KindEmptySessions]
					c.Bytes += dirBytes
					c.Files++
					c.ReclaimableBytes += dirBytes
					c.ReclaimableFiles++
				}
			}
		}
	}

	// 2) 独立目录：日志（不含 sandbox）、追踪、剪贴板。
	for kind, rel := range map[Kind]string{
		KindLogs:          "logs",
		KindTraces:        "traces",
		KindClipboard:     "clipboard-images",
		KindChangesDetail: "changes-detail",
		KindFileHistory:   "file-history",
	} {
		c := sums[kind]
		dir := filepath.Join(root, rel)
		_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				// logs/sandbox 单独成类：按天目录判定，判据不同。这里跳过，
				// 否则同一批文件会被两个类别各算一遍，总占用凭空翻倍。
				if kind == KindLogs && strings.EqualFold(d.Name(), "sandbox") {
					return fs.SkipDir
				}
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return nil
			}
			c.Bytes += info.Size()
			c.Files++
			if info.ModTime().Before(cutoff) {
				c.ReclaimableBytes += info.Size()
				c.ReclaimableFiles++
			}
			return nil
		})
	}

	// 3) 沙箱审计日志：按天目录统计，可回收判据是"整天都够旧"，不看单文件 mtime。
	sb := ScanSandbox(root, SandboxRetentionDays)
	{
		c := sums[KindSandboxLogs]
		c.Bytes = sb.TotalBytes
		c.Files = sb.TotalFiles
		c.ReclaimableBytes = sb.ReclaimableBytes
		c.ReclaimableFiles = sb.ReclaimableFiles
	}

	for _, k := range KindOrder {
		c := sums[k]
		c.Dir = categoryDir(root, k)
		out.TotalBytes += c.Bytes
		out.Categories = append(out.Categories, *c)
	}
	sort.SliceStable(out.Categories, func(i, j int) bool {
		return indexOf(out.Categories[i].Key) < indexOf(out.Categories[j].Key)
	})
	return out, nil
}

// categoryDir 返回某个类别对应的可打开目录（界面「打开文件夹」用）。
func categoryDir(root string, k Kind) string {
	switch k {
	case KindBackups, KindEmptySessions:
		return filepath.Join(root, "workspace", "sessions")
	case KindLogs:
		return filepath.Join(root, "logs")
	case KindSandboxLogs:
		return filepath.Join(root, "logs", "sandbox")
	case KindTraces:
		return filepath.Join(root, "traces")
	case KindClipboard:
		return filepath.Join(root, "clipboard-images")
	case KindChangesDetail:
		return filepath.Join(root, "changes-detail")
	case KindFileHistory:
		return filepath.Join(root, "file-history")
	default:
		return root
	}
}

func indexOf(k Kind) int {
	for i, v := range KindOrder {
		if v == k {
			return i
		}
	}
	return len(KindOrder)
}
