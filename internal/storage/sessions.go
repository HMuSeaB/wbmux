package storage

import (
	"encoding/json"
	"io"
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
	// Dir 是该会话在 workspace/sessions 下的目录，界面「打开文件夹」用。
	Dir     string `json:"dir,omitempty"`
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
		usage := SessionUsage{ID: e.Name(), Dir: filepath.Join(sessRoot, e.Name())}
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

// TranscriptHint 是从来宾对话文件里捞出来的补充信息。
//
// # 为什么需要它
//
// 会话目录（workspace/sessions/<id>）本身不含标题，标题只存在客户端的库里。
// 库记录被删（用户在「会话中心」清理过）之后，面板只能显示 "会话 62ccdd69" ——
// 一排十六进制 ID，用户没法判断该清哪一条（2026-12-04 反馈："怎么一堆会话id"）。
//
// 但对话正文还在 projects/<项目slug>/<会话id>.jsonl 里，其中：
//   - {"type":"ai-title","aiTitle":"审查PR"} 是客户端生成的会话标题
//   - 目录名就是项目路径的 slug（d-4rchive-Code-wbmux）
//
// 所以标题与项目都能补回来。**只读前 128KB**：标题通常在前几行，全文扫描
// 会让页面等上十几秒（单文件可达数十 MB）。
type TranscriptHint struct {
	Title   string
	Project string // 项目 slug 原样，如 d-4rchive-Code-wbmux
}

const transcriptScanLimit = 128 << 10

// TranscriptHints 为给定会话 ID 找标题与项目。
//
// 找不到就返回空，调用方保留原样（显示 ID 前 8 位）——比编一个假标题好。
func TranscriptHints(root string, ids []string) map[string]TranscriptHint {
	out := make(map[string]TranscriptHint, len(ids))
	if len(ids) == 0 {
		return out
	}
	want := make(map[string]bool, len(ids))
	for _, id := range ids {
		want[strings.ToLower(id)] = true
	}

	projectsDir := filepath.Join(root, "projects")
	slugDirs, err := os.ReadDir(projectsDir)
	if err != nil {
		return out
	}
	found := 0
	for _, slug := range slugDirs {
		if found >= len(want) {
			break
		}
		if !slug.IsDir() {
			continue
		}
		files, err := os.ReadDir(filepath.Join(projectsDir, slug.Name()))
		if err != nil {
			continue
		}
		for _, f := range files {
			if f.IsDir() || !strings.HasSuffix(f.Name(), ".jsonl") {
				continue
			}
			id := strings.TrimSuffix(f.Name(), ".jsonl")
			if !want[strings.ToLower(id)] {
				continue
			}
			hint := readTranscriptHint(filepath.Join(projectsDir, slug.Name(), f.Name()))
			hint.Project = slug.Name()
			out[id] = hint
			found++
		}
	}
	return out
}

// readTranscriptHint 扫前 128KB 拿 ai-title；拿不到就用首条用户消息兜底。
func readTranscriptHint(path string) TranscriptHint {
	f, err := os.Open(path)
	if err != nil {
		return TranscriptHint{}
	}
	defer f.Close()

	buf := make([]byte, transcriptScanLimit)
	n, _ := io.ReadFull(f, buf)
	buf = buf[:n]

	var aiTitle, userLine string
	// 按行切，逐行只解析可能是标题/消息的行——整段解析不值得。
	//
	// 两个候选分开记：ai-title 可能出现在首条用户消息**之后**（实测就是），
	// 边扫边赋值会让用户消息抢先。所以先各自记下，最后按优先级取。
	for _, line := range strings.Split(string(buf), "\n") {
		if line == "" {
			continue
		}
		if aiTitle == "" && strings.Contains(line, `"ai-title"`) {
			var rec struct {
				AITitle string `json:"aiTitle"`
			}
			if json.Unmarshal([]byte(line), &rec) == nil {
				aiTitle = rec.AITitle
			}
			continue
		}
		if userLine == "" && strings.Contains(line, `"role":"user"`) {
			var rec struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			}
			if json.Unmarshal([]byte(line), &rec) == nil && len(rec.Content) > 0 {
				userLine = firstMeaningfulLine(rec.Content[0].Text)
			}
		}
	}
	hint := TranscriptHint{Title: aiTitle}
	if hint.Title == "" {
		hint.Title = userLine
	}
	return hint
}

// firstMeaningfulLine 从用户消息里挑一行能当标题的文字。
//
// 首条用户消息前面挂着 <system-reminder>…</system-reminder> 这类上下文块。
// 只跳过"以 < 开头的行"是不够的——块内部还有正文（OS Version、目录列表），
// 反而会被选中当标题（2026-12-04 单测当场抓到："上下文" 成了标题）。
// 所以先整块剥掉，再取第一行有实际内容的。
func firstMeaningfulLine(s string) string {
	s = stripReminderBlocks(s)
	for _, line := range strings.Split(s, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "<") || strings.HasPrefix(t, "#") {
			continue
		}
		if len(t) > 60 {
			// 按 rune 截断，避免把中文切坏
			r := []rune(t)
			if len(r) > 60 {
				t = string(r[:60]) + "…"
			}
		}
		return t
	}
	return ""
}

// stripReminderBlocks 删掉 <system-reminder …>…</system-reminder> 整块内容。
//
// 用循环而不是正则：块里可能出现嵌套的尖括号文本，正则容易在半路截断。
// 找不到配对闭合就丢掉剩余部分——标题宁缺，也不要一段上下文噪声。
func stripReminderBlocks(s string) string {
	for {
		start := strings.Index(s, "<system-reminder")
		if start < 0 {
			return s
		}
		rest := s[start:]
		end := strings.Index(rest, "</system-reminder>")
		if end < 0 {
			return s[:start]
		}
		s = s[:start] + rest[end+len("</system-reminder>"):]
	}
}
