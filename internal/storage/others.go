package storage

import (
	"io/fs"
	"os"
	"path/filepath"
)

// OtherUsage 是本页**不清理**的那些目录的占用。
//
// # 为什么要展示清不掉的东西
//
// 只列"可清项"会让页面显得单薄且误导：用户看到"总共 3.8GB、可回收 0 B"，
// 却不知道另外 3GB 在哪（2026-12-03 用户："你这个太少了"）。把不可清的部分
// 也摆出来，页面才是一份"盘占用的账"，而不是一张"能删什么"的清单。
//
// 每一项都带 Note 说明"为什么不在本页清"，避免用户去点一个不存在的按钮。
type OtherUsage struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	// Dir 是对应目录，界面「打开文件夹」用。
	Dir   string `json:"dir,omitempty"`
	Bytes int64  `json:"bytes"`
	Files int    `json:"files"`
	Note  string `json:"note"`
}

// 这些目录/文件只统计、不清理。顺序即界面顺序：越靠前越常见。
var otherTargets = []struct {
	dir   string
	label string
	note  string
}{
	{"projects", "对话正文", "删对话请去「会话中心」，那里会连带删库行与索引"},
	{"blobs", "对话里的图片 / 附件", "删了历史对话里的图片会裂开，所以不在这里清"},
	{"binaries", "运行时与工具链", "删了下次使用要重新下载"},
	{"plugins", "已安装插件", "删了插件失效"},
	{"skills", "已安装技能", "删了技能失效"},
	{"file-history", "文件历史快照", "客户端用于对比历史版本"},
	{"changes-detail", "改动明细", "客户端用于回看改了哪些位置"},
}

// Others 统计"不清理但占地方"的目录。
//
// 只走两层深度就停（这些目录里常有几十万个小文件，全量遍历会让打开页面变慢），
// 体积仍按实际文件累加——只是不做 per-file 的额外判断。
func Others(root string) []OtherUsage {
	out := make([]OtherUsage, 0, len(otherTargets))
	for _, t := range otherTargets {
		dir := filepath.Join(root, t.dir)
		u := OtherUsage{Key: t.dir, Label: t.label, Note: t.note, Dir: dir}
		_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			if info, ierr := d.Info(); ierr == nil {
				u.Bytes += info.Size()
				u.Files++
			}
			return nil
		})
		if u.Bytes > 0 || u.Files > 0 {
			out = append(out, u)
		}
	}

	// 数据库文件单独算：它在根目录下，不在任何子目录里。
	// -wal / -shm 一起算——它们随会话增长，只报主库会少算几 MB。
	var dbBytes int64
	var dbFiles int
	for _, name := range []string{"workbuddy.db", "workbuddy.db-wal", "workbuddy.db-shm"} {
		if info, err := os.Stat(filepath.Join(root, name)); err == nil && !info.IsDir() {
			dbBytes += info.Size()
			dbFiles++
		}
	}
	if dbBytes > 0 {
		out = append(out, OtherUsage{
			Key:   "db",
			Label: "会话数据库（workbuddy.db）",
			Dir:   root,
			Bytes: dbBytes,
			Files: dbFiles,
			Note:  "所有对话的索引与正文元数据，只能靠删会话变小",
		})
	}
	return out
}
