package dataimport

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/HMuSeaB/wbmux/internal/config"
)

// Job 描述一条"表格文件 → SQLite 表"的同步任务。
//
// 配置保存在 ~/.wbmux/dataimport.json，与主设置分开：主设置里有界面令牌等
// 敏感项，这里是普通数据配置，坏了也不该拖垮整个界面。
type Job struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Source 是 xlsx/csv/tsv 的路径（保存时转绝对路径）。
	Source string `json:"source"`
	// Sheet 仅 xlsx 使用；空表示第一个工作表。
	Sheet string `json:"sheet,omitempty"`
	// Table 是目标 SQLite 表名。
	Table string `json:"table"`
	// DBPath 为 SQLite 文件路径；空表示默认 ~/.wbmux/data/dashboard.db。
	DBPath string `json:"dbPath,omitempty"`
	// KeyColumns 是去重主键列；空表示整行内容做去重键。
	KeyColumns []string `json:"keyColumns,omitempty"`
	// IntervalMinutes 是自动同步间隔（分钟）；0 表示只手动同步。
	IntervalMinutes int       `json:"intervalMinutes,omitempty"`
	Enabled         bool      `json:"enabled"`
	CreatedAt       time.Time `json:"createdAt"`

	LastRunAt    *time.Time `json:"lastRunAt,omitempty"`
	LastStatus   string     `json:"lastStatus,omitempty"` // "ok" | "error"
	LastError    string     `json:"lastError,omitempty"`
	LastSeen     int        `json:"lastSeen,omitempty"`
	LastInserted int        `json:"lastInserted,omitempty"`
	LastSkipped  int        `json:"lastSkipped,omitempty"`
	// LastSchemaNote 记录最近一次同步发现的结构变化（新增/缺失列）。
	LastSchemaNote string `json:"lastSchemaNote,omitempty"`
}

// State 是 dataimport.json 的顶层结构。
type State struct {
	Version int   `json:"version"`
	Jobs    []Job `json:"jobs"`
}

const stateVersion = 1

var storeMu sync.Mutex

// StatePath 返回 dataimport.json 的路径。
func StatePath() (string, error) {
	dir, err := config.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "dataimport.json"), nil
}

// DefaultDBPath 返回默认的 SQLite 文件路径（~/.wbmux/data/dashboard.db）。
func DefaultDBPath() (string, error) {
	dir, err := config.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "data", "dashboard.db"), nil
}

// LoadJobs 读取全部任务。文件不存在时返回空列表。
func LoadJobs() (State, error) {
	storeMu.Lock()
	defer storeMu.Unlock()
	return loadJobsLocked()
}

func loadJobsLocked() (State, error) {
	p, err := StatePath()
	if err != nil {
		return State{}, err
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return State{Version: stateVersion}, nil
		}
		return State{}, fmt.Errorf("读取同步任务失败: %w", err)
	}
	var st State
	if err := json.Unmarshal(raw, &st); err != nil {
		return State{}, fmt.Errorf("解析 %s 失败: %w", p, err)
	}
	return st, nil
}

func saveJobsLocked(st State) error {
	p, err := StatePath()
	if err != nil {
		return err
	}
	config.GuardRealWrite(p)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return fmt.Errorf("创建设置目录失败: %w", err)
	}
	st.Version = stateVersion
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化任务失败: %w", err)
	}
	raw = append(raw, '\n')
	return atomicWriteFile(p, raw, 0o600)
}

func atomicWriteFile(p string, raw []byte, perm os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(p), ".dataimport-*.tmp")
	if err != nil {
		return fmt.Errorf("创建临时文件失败: %w", err)
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		return fmt.Errorf("写入失败: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("刷盘失败: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("关闭临时文件失败: %w", err)
	}
	_ = os.Chmod(tmp, perm)
	if err := os.Rename(tmp, p); err != nil {
		return fmt.Errorf("保存失败: %w", err)
	}
	_ = os.Chmod(p, perm)
	return nil
}

var identRe = regexp.MustCompile(`^[\p{L}_][\p{L}\p{N}_]*$`)

// validIdentifier 校验 SQLite 表名/列名：字母（含中文）或下划线开头，
// 只含字母数字下划线，且不以内部保留前缀开头。
func validIdentifier(name string) bool {
	if name == "" || len(name) > 128 || !identRe.MatchString(name) {
		return false
	}
	low := strings.ToLower(name)
	return !strings.HasPrefix(low, "sqlite_") && !strings.HasPrefix(low, "_wbmux_")
}

// DefaultTableName 从文件名推导一个合法的默认表名。
func DefaultTableName(source string) string {
	base := strings.TrimSuffix(filepath.Base(source), filepath.Ext(source))
	var b strings.Builder
	lastUnderscore := false
	for _, r := range base {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '_' || r > 127 && identRe.MatchString(string(r))
		if ok {
			b.WriteRune(r)
			lastUnderscore = false
			continue
		}
		if !lastUnderscore {
			b.WriteByte('_')
			lastUnderscore = true
		}
	}
	name := strings.Trim(b.String(), "_")
	if name == "" {
		name = "table"
	}
	first := []rune(name)[0]
	if first == '_' || (first >= '0' && first <= '9') {
		name = "t_" + name
	}
	if !validIdentifier(name) {
		name = "t_" + strings.Map(func(r rune) rune {
			if identRe.MatchString(string(r)) {
				return r
			}
			return '_'
		}, name)
	}
	return name
}

// newJobID 生成 12 位十六进制任务 ID。
func newJobID() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("job-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// ResolveDBPath 返回到任务实际使用的 SQLite 文件绝对路径。
func ResolveDBPath(j Job) (string, error) {
	if strings.TrimSpace(j.DBPath) == "" {
		return DefaultDBPath()
	}
	p := j.DBPath
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, p[2:])
		}
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("解析数据库路径失败: %w", err)
	}
	return abs, nil
}

// prepareJob 规范化并校验一个新任务，解析表名、主键列并解析一次源表头。
func prepareJob(j Job) (Job, error) {
	if strings.TrimSpace(j.Source) == "" {
		return Job{}, fmt.Errorf("缺少数据源路径 --source")
	}
	abs, err := filepath.Abs(j.Source)
	if err != nil {
		return Job{}, fmt.Errorf("解析数据源路径失败: %w", err)
	}
	if st, err := os.Stat(abs); err != nil {
		return Job{}, fmt.Errorf("数据源不可访问: %w", err)
	} else if st.IsDir() {
		return Job{}, fmt.Errorf("数据源是目录而不是文件: %s", abs)
	}
	j.Source = abs

	tbl, err := ParseFile(j.Source, j.Sheet)
	if err != nil {
		return Job{}, err
	}
	if strings.TrimSpace(j.Table) == "" {
		j.Table = DefaultTableName(j.Source)
	}
	j.Table = strings.TrimSpace(j.Table)
	if !validIdentifier(j.Table) {
		return Job{}, fmt.Errorf("表名 %q 不合法：只能用字母（含中文）、数字、下划线，且不能以 sqlite_ 或 _wbmux_ 开头", j.Table)
	}

	if len(j.KeyColumns) > 0 {
		keys, err := resolveKeyColumns(tbl.Headers, j.KeyColumns)
		if err != nil {
			return Job{}, err
		}
		j.KeyColumns = keys
	}
	if j.IntervalMinutes < 0 {
		return Job{}, fmt.Errorf("同步间隔不能为负数")
	}
	if strings.TrimSpace(j.Name) == "" {
		j.Name = j.Table
	}
	if j.ID == "" {
		j.ID = newJobID()
	}
	if j.CreatedAt.IsZero() {
		j.CreatedAt = time.Now()
	}
	return j, nil
}

// resolveKeyColumns 把用户给的主键列名对齐到规范化后的表头名（精确或忽略大小写）。
func resolveKeyColumns(headers []string, want []string) ([]string, error) {
	lookup := map[string]string{}
	for _, h := range headers {
		lookup[h] = h
		lookup[strings.ToLower(h)] = h
	}
	out := make([]string, 0, len(want))
	seen := map[string]bool{}
	for _, w := range want {
		w = cleanHeader(w)
		if w == "" {
			continue
		}
		hit, ok := lookup[w]
		if !ok {
			hit, ok = lookup[strings.ToLower(w)]
		}
		if !ok {
			return nil, fmt.Errorf("主键列 %q 不在表头中，现有列：%s", w, strings.Join(headers, "、"))
		}
		if !seen[hit] {
			seen[hit] = true
			out = append(out, hit)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("主键列列表为空")
	}
	return out, nil
}

// AddJob 校验并新增任务。ID 重复会被拒绝。
func AddJob(j Job) (Job, error) {
	storeMu.Lock()
	defer storeMu.Unlock()
	st, err := loadJobsLocked()
	if err != nil {
		return Job{}, err
	}
	prepared, err := prepareJob(j)
	if err != nil {
		return Job{}, err
	}
	for _, ex := range st.Jobs {
		if ex.ID == prepared.ID {
			return Job{}, fmt.Errorf("任务 ID %q 已存在", prepared.ID)
		}
	}
	st.Jobs = append(st.Jobs, prepared)
	if err := saveJobsLocked(st); err != nil {
		return Job{}, err
	}
	return prepared, nil
}

// FindJob 按 ID 或名称查任务。
func FindJob(idOrName string) (Job, bool, error) {
	st, err := LoadJobs()
	if err != nil {
		return Job{}, false, err
	}
	key := strings.TrimSpace(idOrName)
	for _, j := range st.Jobs {
		if j.ID == key {
			return j, true, nil
		}
	}
	for _, j := range st.Jobs {
		if j.Name == key || j.Table == key {
			return j, true, nil
		}
	}
	for _, j := range st.Jobs {
		if strings.EqualFold(j.Name, key) {
			return j, true, nil
		}
	}
	return Job{}, false, nil
}

// UpdateJob 在锁内更新指定任务。fn 返回错误时放弃保存。
func UpdateJob(id string, fn func(*Job) error) (Job, error) {
	storeMu.Lock()
	defer storeMu.Unlock()
	st, err := loadJobsLocked()
	if err != nil {
		return Job{}, err
	}
	for i := range st.Jobs {
		if st.Jobs[i].ID != id {
			continue
		}
		if fn != nil {
			if err := fn(&st.Jobs[i]); err != nil {
				return Job{}, err
			}
		}
		if err := saveJobsLocked(st); err != nil {
			return Job{}, err
		}
		return st.Jobs[i], nil
	}
	return Job{}, fmt.Errorf("找不到任务 %q", id)
}

// RemoveJob 删除任务（不删除已导入的 SQLite 数据）。
func RemoveJob(idOrName string) (Job, bool, error) {
	storeMu.Lock()
	defer storeMu.Unlock()
	st, err := loadJobsLocked()
	if err != nil {
		return Job{}, false, err
	}
	idx := -1
	for i, j := range st.Jobs {
		if j.ID == idOrName {
			idx = i
			break
		}
	}
	if idx < 0 {
		for i, j := range st.Jobs {
			if j.Name == idOrName || strings.EqualFold(j.Name, idOrName) || j.Table == idOrName {
				idx = i
				break
			}
		}
	}
	if idx < 0 {
		return Job{}, false, nil
	}
	removed := st.Jobs[idx]
	st.Jobs = append(st.Jobs[:idx], st.Jobs[idx+1:]...)
	if err := saveJobsLocked(st); err != nil {
		return Job{}, false, err
	}
	return removed, true, nil
}

// SortJobs 按创建时间、ID 稳定排序（供列表展示）。
func SortJobs(jobs []Job) {
	sort.SliceStable(jobs, func(i, k int) bool {
		if !jobs[i].CreatedAt.Equal(jobs[k].CreatedAt) {
			return jobs[i].CreatedAt.Before(jobs[k].CreatedAt)
		}
		return jobs[i].ID < jobs[k].ID
	})
}
