package storage

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// SessionUsage 是单个会话目录的占用拆解。
//
// # 为什么按会话拆，而不是只给总数
//
// 用户看到"备份 2.85GB"时，下一个问题必然是"哪个会话的"。只给分类总量
// （备份/日志/追踪）能回答"清哪一类"，回答不了"清谁的"——而真实场景里
// 往往是某个在跑构建的会话独自占了 2GB（2026-12-02 实测：单会话 2.1GB，
// 其中 .pdb 副本 519MB、对话正文副本 378MB），清其他会话根本没意义。
//
// 三个分量分开算，因为它们**删掉的后果完全不同**：
//
//	BackupBytes  modify_backup，改前副本，删掉只丢"撤销上次修改"
//	MetaBytes    .modify_backup_meta，备份索引，删了不可回滚但也不占地方
//	OtherBytes   这个会话目录里的其它东西（快照、锁文件），默认不动
type SessionUsage struct {
	ID      string `json:"id"`
	Title   string `json:"title,omitempty"`
	Project string `json:"project,omitempty"`
	Backup  int64  `json:"backupBytes"`
	Meta    int64  `json:"metaBytes"`
	Other   int64  `json:"otherBytes"`
	Bytes   int64  `json:"bytes"`
	Files   int    `json:"files"`
	LastMod int64  `json:"lastModMs"`
	// Reclaimable 是按当前判据能从**这个会话的备份**里回收多少。
	Reclaimable int64 `json:"reclaimableBytes"`
}

// Sessions 扫一遍 workspace/sessions，给出每个会话的占用。
//
// 只走一次文件树：分类靠路径段判断（modify_backup / .modify_backup_meta），
// 这与 PlanPrune 用的是同一套判断，保证"看到的"和"能删的"对得上。
func Sessions(root string, opts Options) []SessionUsage {
	opts = opts.Fill()
	now := time.Now()
	cutoff := now.AddDate(0, 0, -opts.Days)
	if opts.All {
		cutoff = now
	}

	sessRoot := filepath.Join(root, "workspace", "sessions")
	entries, err := os.ReadDir(sessRoot)
	if err != nil {
		return nil
	}

	out := make([]SessionUsage, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		usage := SessionUsage{ID: e.Name()}
		if info, err := e.Info(); err == nil {
			usage.LastMod = info.ModTime().UnixMilli()
		}
		dir := filepath.Join(sessRoot, e.Name())
		_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			info, ierr := d.Info()
			if ierr != nil {
				return nil
			}
			lower := strings.ToLower(p)
			switch {
			case isBackupPath(p):
				usage.Backup += info.Size()
				usage.Files++
				if info.ModTime().Before(cutoff) || (opts.BuildArtifacts && IsBuildArtifact(p)) {
					usage.Reclaimable += info.Size()
				}
			case strings.Contains(lower, `.modify_backup_meta`):
				usage.Meta += info.Size()
				usage.Files++
			default:
				usage.Other += info.Size()
				usage.Files++
			}
			return nil
		})
		usage.Bytes = usage.Backup + usage.Meta + usage.Other
		// 空目录（0 字节、0 文件）不占位，列出来只是噪声。
		if usage.Bytes == 0 && usage.Files == 0 {
			continue
		}
		out = append(out, usage)
	}

	sort.SliceStable(out, func(i, j int) bool { return out[i].Bytes > out[j].Bytes })
	return out
}

// PlanSessionPrune 只给某一个会话的备份做计划。
//
// 判据与整体清理一致（年龄或产物），但范围收窄到一个目录：用户点"清这条"
// 时，不该顺手动别人的备份。
func PlanSessionPrune(root, sessionID string, opts Options) (Plan, error) {
	opts = opts.Fill()
	plan := Plan{Opts: opts}
	now := time.Now()
	cutoff := now.AddDate(0, 0, -opts.Days)
	if opts.All {
		cutoff = now
	}
	dir := filepath.Join(root, "workspace", "sessions", sessionID, "modify_backup")
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !isBackupPath(p) {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		if info.ModTime().Before(cutoff) || (opts.BuildArtifacts && IsBuildArtifact(p)) {
			plan.add(Item{Path: p, Kind: KindBackups, Bytes: info.Size(), Files: 1})
		}
		return nil
	})
	return plan, nil
}

// PlanSessionsPrune 给多个会话的备份做计划（项目级清理用）。
//
// 与逐条清理同一套判据，只是把范围扩到一组会话——项目下十几条会话逐条点
// 太烦，而"清这个项目"是用户真实会有的念头。仍然是备份目录，不碰正文。
func PlanSessionsPrune(root string, ids []string, opts Options) (Plan, error) {
	merged := Plan{Opts: opts.Fill()}
	for _, id := range ids {
		p, err := PlanSessionPrune(root, id, opts)
		if err != nil {
			return Plan{}, err
		}
		merged.Items = append(merged.Items, p.Items...)
		merged.Bytes += p.Bytes
		merged.Files += p.Files
	}
	return merged, nil
}
