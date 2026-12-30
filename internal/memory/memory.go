// Package memory 是 wbmux 的本地长期记忆库。
//
// 思路来自 Hatchery 的《The Bitter Lesson for Agent Memory》：不建向量库、
// 不写摘要，把本机各 AI 助手的会话原始日志（对话、工具调用与返回结果）原样
// 收进一个 SQLite 库（FTS5 全文检索），查询时由 Agent 自己检索、按需读原文。
//
//	wbmux memory index       扫描 WorkBuddy（国内/国际）与 Claude Code 的会话 jsonl，增量入库
//	wbmux memory search 关键词   全文检索（trigram，1-2 字退回 LIKE）
//	wbmux memory mcp         以 MCP stdio 服务暴露 describe / search / read / query
//
// 库文件在 ~/.wbmux/memory/memory.db。写库与查询都借客户端自带的 Node 运行时
// （Electron 主程序 + ELECTRON_RUN_AS_NODE=1 → node:sqlite），见 runtime.go。
package memory

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

// 会话来源标识，同时写进 events.source。
const (
	SourceWBCN   = "wb-cn"   // WorkBuddy 国内版（~/.workbuddy）
	SourceWBIntl = "wb-intl" // WorkBuddy 国际版（~/.workbuddy-ai）
	SourceClaude = "claude"  // Claude Code（~/.claude）
)

// SourceLabel 返回界面展示用的来源名。
func SourceLabel(source string) string {
	switch source {
	case SourceWBCN:
		return "WorkBuddy 国内"
	case SourceWBIntl:
		return "WorkBuddy 国际"
	case SourceClaude:
		return "Claude Code"
	}
	return source
}

// Source 是一个会话来源及其待索引的 jsonl 文件。
type Source struct {
	Name  string   `json:"source"`
	Root  string   `json:"root"`
	Files []string `json:"files"`
}

// DefaultDBPath 返回记忆库的默认位置（~/.wbmux/memory/memory.db）。
func DefaultDBPath() (string, error) {
	dir, err := config.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "memory", "memory.db"), nil
}

// Discover 找出本机可索引的会话来源与文件。
//
// 只读扫描：目录不存在就跳过（没装 Claude Code 不该让整个索引失败）。
// 目前覆盖两类来源：WorkBuddy 国内/国际（<数据目录>/projects/**/*.jsonl）与
// Claude Code（~/.claude/projects/**/*.jsonl）。这两个来源的 jsonl 行结构
// 在 assets/memory.js 的 extractEvent 里解析；加新来源只需要在这里加目录、
// 在 extractEvent 加对应的提取分支。
func Discover(probe *variant.Probe) []Source {
	if probe == nil {
		probe = variant.DefaultProbe()
	}
	home := probe.Home
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	type spec struct{ name, root string }
	specs := []spec{
		{SourceWBCN, filepath.Join(probe.DataDir(variant.CN), "projects")},
		{SourceWBIntl, filepath.Join(probe.DataDir(variant.Intl), "projects")},
		{SourceClaude, filepath.Join(home, ".claude", "projects")},
	}
	var out []Source
	for _, sp := range specs {
		files := listJSONL(sp.root)
		if len(files) == 0 {
			continue
		}
		out = append(out, Source{Name: sp.name, Root: sp.root, Files: files})
	}
	return out
}

func listJSONL(root string) []string {
	var files []string
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // 单个目录读不了不该拖垮整次扫描
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasSuffix(strings.ToLower(d.Name()), ".jsonl") {
			files = append(files, path)
		}
		return nil
	})
	sort.Strings(files)
	return files
}

// IndexOptions 控制一次索引。
type IndexOptions struct {
	// Full 为 true 时删掉旧库从头重建（清空历史索引）。
	Full bool
}

// IndexResult 是一次索引的汇总。
type IndexResult struct {
	ScannedFiles int    `json:"scannedFiles"`
	IndexedFiles int    `json:"indexedFiles"` // 本次有新内容写入的文件数
	NewEvents    int64  `json:"newEvents"`
	SkippedLines int64  `json:"skippedLines"` // 解析不了的行（坏 JSON）
	DurationMs   int64  `json:"durationMs"`
	DBPath       string `json:"dbPath"`
	DBSizeBytes  int64  `json:"dbSizeBytes"`
}

// Index 增量索引本机全部来源。
func Index(probe *variant.Probe, opts IndexOptions) (*IndexResult, error) {
	dbPath, err := DefaultDBPath()
	if err != nil {
		return nil, err
	}
	return indexTo(probe, dbPath, Discover(probe), opts)
}

// indexTo 把给定来源索引进指定库。dbPath 显式传入便于测试（不碰真实 ~/.wbmux）。
func indexTo(probe *variant.Probe, dbPath string, sources []Source, opts IndexOptions) (*IndexResult, error) {
	if opts.Full {
		// 重建：删库（含 WAL/SHM）再让脚本从头建。
		for _, p := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
			_ = os.Remove(p)
		}
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		return nil, fmt.Errorf("创建记忆库目录失败: %w", err)
	}
	spec := map[string]any{"cmd": "index", "dbPath": dbPath, "sources": sources}
	line, err := runScript(probe, spec, 15*time.Minute)
	if err != nil {
		return nil, err
	}
	var res IndexResult
	if err := json.Unmarshal(line, &res); err != nil {
		return nil, fmt.Errorf("解析索引结果失败: %w", err)
	}
	res.DBPath = dbPath
	if st, err := os.Stat(dbPath); err == nil {
		res.DBSizeBytes = st.Size()
	}
	return &res, nil
}

// SourceStat 是按来源汇总的统计。
type SourceStat struct {
	Source   string `json:"source"`
	Sessions int64  `json:"sessions"`
	Events   int64  `json:"events"`
}

// SessionBrief 是会话列表里的一条摘要。
type SessionBrief struct {
	SessionID string `json:"sessionId"`
	Source    string `json:"source"`
	Project   string `json:"project"`
	Title     string `json:"title"`
	Events    int64  `json:"events"`
	FirstTs   int64  `json:"firstTs"`
	LastTs    int64  `json:"lastTs"`
}

// Stats 是记忆库的只读统计。
type Stats struct {
	Exists      bool           `json:"exists"`
	DBPath      string         `json:"dbPath"`
	DBSizeBytes int64          `json:"dbSizeBytes"`
	Events      int64          `json:"events"`
	Sessions    int64          `json:"sessions"`
	Files       int64          `json:"files"`
	FirstTs     int64          `json:"firstTs"`
	LastTs      int64          `json:"lastTs"`
	Sources     []SourceStat   `json:"sources"`
	Recent      []SessionBrief `json:"recent"`
}

// GetStats 读取记忆库统计。库不存在时返回 Exists=false 而不是报错。
func GetStats(probe *variant.Probe) (*Stats, error) {
	dbPath, err := DefaultDBPath()
	if err != nil {
		return nil, err
	}
	return statsAt(probe, dbPath)
}

func statsAt(probe *variant.Probe, dbPath string) (*Stats, error) {
	spec := map[string]any{"cmd": "stats", "dbPath": dbPath}
	line, err := runScript(probe, spec, 60*time.Second)
	if err != nil {
		return nil, err
	}
	var st Stats
	if err := json.Unmarshal(line, &st); err != nil {
		return nil, fmt.Errorf("解析统计结果失败: %w", err)
	}
	if st.Sources == nil {
		st.Sources = []SourceStat{}
	}
	if st.Recent == nil {
		st.Recent = []SessionBrief{}
	}
	return &st, nil
}

// SearchQuery 是全文检索的参数。
type SearchQuery struct {
	Query     string `json:"query"`
	Source    string `json:"source,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
	Limit     int    `json:"limit,omitempty"`
}

// Hit 是一条检索结果。
type Hit struct {
	ID        int64  `json:"id"`
	Source    string `json:"source"`
	SessionID string `json:"sessionId"`
	Project   string `json:"project"`
	TS        int64  `json:"ts"`
	Role      string `json:"role"`
	Kind      string `json:"kind"`
	Snippet   string `json:"snippet"`
	Line      int    `json:"line"`
	File      string `json:"file"`
}

// SearchResult 是检索返回。
type SearchResult struct {
	Query string `json:"query"`
	Mode  string `json:"mode"` // "fts"（trigram）或 "like"（1-2 字退回全表模糊）
	Total int64  `json:"total"`
	Hits  []Hit  `json:"hits"`
}

// Search 在记忆库里全文检索。1-2 个字符的短词退回 LIKE 子串匹配（trigram 建不出 <3 字符的索引）。
func Search(probe *variant.Probe, q SearchQuery) (*SearchResult, error) {
	dbPath, err := DefaultDBPath()
	if err != nil {
		return nil, err
	}
	return searchAt(probe, dbPath, q)
}

func searchAt(probe *variant.Probe, dbPath string, q SearchQuery) (*SearchResult, error) {
	if strings.TrimSpace(q.Query) == "" {
		return nil, fmt.Errorf("缺少检索词")
	}
	if q.Limit <= 0 {
		q.Limit = 8
	}
	spec := map[string]any{
		"cmd": "search", "dbPath": dbPath, "query": q.Query,
		"source": q.Source, "sessionId": q.SessionID, "limit": q.Limit,
	}
	line, err := runScript(probe, spec, 2*time.Minute)
	if err != nil {
		return nil, err
	}
	var res SearchResult
	if err := json.Unmarshal(line, &res); err != nil {
		return nil, fmt.Errorf("解析检索结果失败: %w", err)
	}
	if res.Hits == nil {
		res.Hits = []Hit{}
	}
	return &res, nil
}

// Event 是读出的一条完整事件。
type Event struct {
	ID        int64  `json:"id"`
	Source    string `json:"source"`
	SessionID string `json:"sessionId"`
	Project   string `json:"project"`
	TS        int64  `json:"ts"`
	Role      string `json:"role"`
	Kind      string `json:"kind"`
	Text      string `json:"text"`
	Raw       string `json:"raw,omitempty"`
	File      string `json:"file"`
	Line      int    `json:"line"`
}

// ReadQuery 指定要读哪些事件。
type ReadQuery struct {
	IDs        []int64 `json:"ids,omitempty"`
	SessionID  string  `json:"sessionId,omitempty"`
	Limit      int     `json:"limit,omitempty"`
	IncludeRaw bool    `json:"includeRaw,omitempty"`
	MaxText    int     `json:"maxText,omitempty"`
}

// Read 按 id 或会话读原文。
func Read(probe *variant.Probe, q ReadQuery) ([]Event, error) {
	dbPath, err := DefaultDBPath()
	if err != nil {
		return nil, err
	}
	return readAt(probe, dbPath, q)
}

func readAt(probe *variant.Probe, dbPath string, q ReadQuery) ([]Event, error) {
	if len(q.IDs) == 0 && strings.TrimSpace(q.SessionID) == "" {
		return nil, fmt.Errorf("需要 ids 或 sessionId")
	}
	spec := map[string]any{
		"cmd": "read", "dbPath": dbPath, "ids": q.IDs, "sessionId": q.SessionID,
		"limit": q.Limit, "includeRaw": q.IncludeRaw, "maxText": q.MaxText,
	}
	line, err := runScript(probe, spec, 2*time.Minute)
	if err != nil {
		return nil, err
	}
	var res struct {
		Events []Event `json:"events"`
	}
	if err := json.Unmarshal(line, &res); err != nil {
		return nil, fmt.Errorf("解析读取结果失败: %w", err)
	}
	if res.Events == nil {
		res.Events = []Event{}
	}
	return res.Events, nil
}

// SQLResult 是只读 SQL 查询的结果。
type SQLResult struct {
	Columns   []string         `json:"columns"`
	Rows      []map[string]any `json:"rows"`
	RowCount  int              `json:"rowCount"`
	Truncated bool             `json:"truncated"`
}

// QuerySQL 在记忆库上执行一条只读 SQL（SELECT / WITH）。
// 约束：只读连接（任何写都会被 SQLite 拒绝）、单条语句、最多 200 行。
func QuerySQL(probe *variant.Probe, sql string) (*SQLResult, error) {
	dbPath, err := DefaultDBPath()
	if err != nil {
		return nil, err
	}
	return QuerySQLAt(probe, dbPath, sql)
}

// QuerySQLAt 同 QuerySQL，库路径显式给出（测试用）。
func QuerySQLAt(probe *variant.Probe, dbPath, sql string) (*SQLResult, error) {
	spec := map[string]any{"cmd": "query", "dbPath": dbPath, "sql": sql}
	line, err := runScript(probe, spec, time.Minute)
	if err != nil {
		return nil, err
	}
	var res SQLResult
	if err := json.Unmarshal(line, &res); err != nil {
		return nil, fmt.Errorf("解析查询结果失败: %w", err)
	}
	if res.Rows == nil {
		res.Rows = []map[string]any{}
	}
	if res.Columns == nil {
		res.Columns = []string{}
	}
	return &res, nil
}
