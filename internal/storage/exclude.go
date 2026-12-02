package storage

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// BuildExcludes 是往客户端备份排除清单里追加的**通配规则**。
//
// 为什么要加：客户端默认清单里有 node_modules、.git、各种语言缓存，却没有
// target/、obj/、*.pdb。而 modify_backup 是"改文件前的副本"，构建一次就
// 把几十个 35MB 的 pdb 抄进来——2026-12-01 实测单个会话 2.1GB 全是它们。
// 删旧的治不了新增的，必须从这里堵。
//
// 只追加不删除：这份文件归客户端所有，可能被它重写；我们能做的是"把缺的补上"，
// 不动它已有的判断。RemoveBuildExcludes 提供对称的回退。
var BuildExcludes = []string{
	"**/target/**", "**/dist/**", "**/build/**", "**/out/**",
	"**/obj/**", "**/bin/Debug/**", "**/bin/Release/**",
	"**/*.pdb", "**/*.ilk", "**/*.exp", "**/*.lib",
	"**/*.dSYM/**", "**/*.o", "**/*.a",
}

// ClientDataSubdirs 是客户端**自己的**数据子目录，按绝对路径排除。
//
// 为什么必须单独列：客户端的默认排除清单里已经有 debug / statsig / plugins /
// binaries 这些自留地，唯独漏了 projects（对话正文 jsonl）和 workspace
// （sessions 里的 modify_backup）。结果是它在备份自己的备份、也在备份
// 每轮都会变化的对话文件——2026-12-02 实测单个会话的 2.1GB 备份里，
// .jsonl 副本占 378MB / 1991 个文件，每聊一轮就多一份。
//
// 这些目录里没有用户代码：agent 真正编辑的仓库在 D:\ 下，不受影响。
// 排除它们等于"让客户端别把自己算成工作区文件"。
var ClientDataSubdirs = []string{
	"projects", "workspace", "logs", "traces", "blobs",
	"file-history", "changes-detail", "file-tree-manifests",
}

// ExcludePatterns 返回某台机器上要补齐的完整规则列表：
// 通配规则 + 该数据根下的客户端自留目录（绝对路径）。
func ExcludePatterns(root string) []string {
	out := append([]string(nil), BuildExcludes...)
	for _, sub := range ClientDataSubdirs {
		out = append(out, filepath.Join(root, sub))
	}
	return out
}

// Exclusion 是一次排除规则变更的结果。
type Exclusion struct {
	Sessions int      `json:"sessions"` // 命中的活跃会话数
	Added    int      `json:"added"`    // 实际补齐的规则条数（跨会话累加）
	Removed  int      `json:"removed"`
	Errors   []string `json:"errors,omitempty"`
}

const excludeFile = "excluded_backup_roots.json"

// activeSessionDirs 返回最近 activeDays 天动过的会话目录。
//
// 为什么只改活跃的：老会话不会再跑构建，改它们只是制造无意义的写，
// 而且会让"哪些会话被我们改过"这件事变得难以追溯。
func activeSessionDirs(root string, activeDays int) []string {
	cut := time.Now().AddDate(0, 0, -activeDays)
	sessRoot := filepath.Join(root, "workspace", "sessions")
	entries, err := os.ReadDir(sessRoot)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().Before(cut) {
			continue
		}
		out = append(out, filepath.Join(sessRoot, e.Name()))
	}
	sort.Strings(out)
	return out
}

// readExcludeRoots 用 map 而不是结构体读，是为了**保住我们不认识的字段**：
// 客户端以后加字段时，用结构体回写会把它悄悄抹掉。
func readExcludeRoots(path string) (map[string]any, []string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, nil, fmt.Errorf("排除清单不是合法 JSON: %w", err)
	}
	var roots []string
	if arr, ok := doc["excludedBackupRoots"].([]any); ok {
		for _, v := range arr {
			if s, ok := v.(string); ok {
				roots = append(roots, s)
			}
		}
	}
	return doc, roots, nil
}

// writeExcludeRoots 写回。紧凑格式与客户端自身写法一致，避免每次读都产生
// 一大片 diff（这份文件在会话目录里，用户偶尔会直接看）。
func writeExcludeRoots(path string, doc map[string]any, roots []string) error {
	arr := make([]any, len(roots))
	for i, s := range roots {
		arr[i] = s
	}
	doc["excludedBackupRoots"] = arr
	buf, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	return os.WriteFile(path, buf, 0o600)
}

// AddBuildExcludes 给活跃会话补上构建产物规则。纯函数式的遍历 + 写回，
// 单个会话失败记进 Errors，不中断其余。
func AddBuildExcludes(root string, activeDays int) Exclusion {
	if activeDays <= 0 {
		activeDays = 30
	}
	var res Exclusion
	for _, dir := range activeSessionDirs(root, activeDays) {
		path := filepath.Join(dir, excludeFile)
		doc, roots, err := readExcludeRoots(path)
		if err != nil {
			// 文件不存在不算错：那个会话没被客户端启用过备份。
			if !os.IsNotExist(err) {
				res.Errors = append(res.Errors, filepath.Base(dir)+": "+err.Error())
			}
			continue
		}
		have := map[string]bool{}
		for _, r := range roots {
			have[r] = true
		}
		added := 0
		for _, p := range ExcludePatterns(root) {
			if !have[p] {
				roots = append(roots, p)
				added++
			}
		}
		if added == 0 {
			res.Sessions++
			continue
		}
		if err := writeExcludeRoots(path, doc, roots); err != nil {
			res.Errors = append(res.Errors, filepath.Base(dir)+": "+err.Error())
			continue
		}
		res.Sessions++
		res.Added += added
	}
	return res
}

// RemoveBuildExcludes 撤销我们加过的规则，其余规则原样保留。
// 面板上"撤销"按钮用它——排除错了要能退回去，否则用户只能去手改 JSON。
func RemoveBuildExcludes(root string, activeDays int) Exclusion {
	if activeDays <= 0 {
		activeDays = 30
	}
	ours := map[string]bool{}
	for _, p := range ExcludePatterns(root) {
		ours[p] = true
	}
	var res Exclusion
	for _, dir := range activeSessionDirs(root, activeDays) {
		path := filepath.Join(dir, excludeFile)
		doc, roots, err := readExcludeRoots(path)
		if err != nil {
			continue
		}
		kept := make([]string, 0, len(roots))
		removed := 0
		for _, r := range roots {
			if ours[r] {
				removed++
				continue
			}
			kept = append(kept, r)
		}
		if removed == 0 {
			res.Sessions++
			continue
		}
		if err := writeExcludeRoots(path, doc, kept); err != nil {
			res.Errors = append(res.Errors, filepath.Base(dir)+": "+err.Error())
			continue
		}
		res.Sessions++
		res.Removed += removed
	}
	return res
}

// markerFile 记录"用户是否要求保持排除规则"。
//
// 为什么需要它：客户端每次会话启动都会用内置默认值**重写**
// excluded_backup_roots.json（默认值来自 bundle 里的
// getExcludedBackupRootsForInjection），我们追加的规则会被整份抹掉——
// 2026-12-02 实测：重启客户端后，最新那份清单里 projects/workspace 全没了。
// 所以要有守护进程定期补，而"补不补"必须记住用户的选择，否则面板上的
// 「撤销」会在 90 秒后被守护进程顶回来。
const markerFile = "wbmux-exclusions.json"

func markerPath(root string) string { return filepath.Join(root, markerFile) }

// ExclusionsEnabled 读取"是否保持排除规则"。文件不存在视为未启用。
func ExclusionsEnabled(root string) bool {
	raw, err := os.ReadFile(markerPath(root))
	if err != nil {
		return false
	}
	var doc struct {
		Enabled bool `json:"enabled"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return false
	}
	return doc.Enabled
}

// SetExclusionsEnabled 记住用户的选择。
func SetExclusionsEnabled(root string, on bool) error {
	buf, err := json.Marshal(map[string]any{"enabled": on, "updatedAt": time.Now().UnixMilli()})
	if err != nil {
		return err
	}
	return os.WriteFile(markerPath(root), buf, 0o600)
}

// EnsureExclusions 在客户端把规则抹掉之后补回来。返回本次被补的会话数。
//
// 只补"缺的"，不动已有内容；文件不存在（会话没启用过备份）则跳过。
// 未启用（用户点过撤销，或从没点过补齐）时什么都不做。
func EnsureExclusions(root string, activeDays int) int {
	if !ExclusionsEnabled(root) {
		return 0
	}
	return AddBuildExcludes(root, activeDays).Sessions
}

// MissingExclusions 返回"缺我们规则的活跃会话数"。守护进程用它做廉价判断：
// 先数一遍，为 0 就直接跳过写盘，避免每 90 秒无谓地改文件（改文件会更新
// mtime，客户端看到 mtime 变化可能又触发它自己的写回）。
func MissingExclusions(root string, activeDays int) int {
	if activeDays <= 0 {
		activeDays = 30
	}
	want := ExcludePatterns(root)
	var missing int
	for _, dir := range activeSessionDirs(root, activeDays) {
		_, roots, err := readExcludeRoots(filepath.Join(dir, excludeFile))
		if err != nil {
			continue
		}
		have := map[string]bool{}
		for _, r := range roots {
			have[r] = true
		}
		for _, p := range want {
			if !have[p] {
				missing++
				break
			}
		}
	}
	return missing
}
