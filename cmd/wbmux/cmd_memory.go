package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/HMuSeaB/wbmux/internal/memory"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

// cmdMemory 管理本地长期记忆库：把本机 AI 助手的会话原始日志（对话、工具调用
// 与返回结果）原样收进一个 SQLite（FTS5）库，供 Agent 在对话中按需检索。
//
// 思路来自 Hatchery 的《The Bitter Lesson for Agent Memory》：写入期不做摘要、
// 不建向量库，把"哪些信息将来有用"的判断留给读取时的模型自己。
func cmdMemory(args []string) error {
	f := newFlags()
	c := addCommon(f)
	f.Alias("h", "help")
	help := f.Bool("help", false)
	jsonOut := f.Bool("json", false)
	full := f.Bool("full", false)
	source := f.String("source", "")
	session := f.String("session", "")
	limit := f.String("limit", "")
	raw := f.Bool("raw", false)

	if err := f.Parse(args); err != nil {
		return err
	}
	u, err := newUIWith(c)
	if err != nil {
		return err
	}
	if *help || len(f.Args) == 0 {
		printMemoryHelp(u)
		return nil
	}
	sub := strings.ToLower(f.Args[0])
	rest := f.Args[1:]
	probe := variant.DefaultProbe()

	switch sub {
	case "index":
		return cmdMemoryIndex(u, probe, *full, *jsonOut)
	case "stats", "status":
		return cmdMemoryStats(u, probe, *jsonOut)
	case "search", "find":
		return cmdMemorySearch(u, probe, strings.Join(rest, " "), *source, *session, *limit, *jsonOut)
	case "read", "show":
		return cmdMemoryRead(u, probe, rest, *session, *limit, *raw, *jsonOut)
	case "query", "sql":
		return cmdMemoryQuery(u, probe, strings.Join(rest, " "), *jsonOut)
	case "mcp":
		return runMemoryMCP(probe)
	default:
		return fmt.Errorf("未知子命令 %q，试试 `wbmux memory help`", sub)
	}
}

func printMemoryHelp(u *ui) {
	fmt.Fprint(u.w, `用法: wbmux memory <子命令> [选项]
把本机 AI 助手的会话原始日志收进 SQLite（FTS5 全文检索），做成 Agent 的长期记忆库。

子命令:
  index [--full]           扫描并增量索引（--full 清空重建）
  stats                    查看库状态：会话数、事件数、来源、最近会话
  search <词> [选项]       全文检索（3 字以上走 FTS trigram，1-2 字退回 LIKE）
  read <事件ID...>         按 id 读原文；或用 --session <会话ID> 读整段
  query "<SQL>"            执行只读 SQL（SELECT / WITH，最多 200 行）
  mcp                      以 MCP stdio 服务运行，提供 describe/search/read/query 四个工具

search 选项:
  --source wb-cn|wb-intl|claude   限定来源
  --session <会话ID>              限定会话
  --limit <N>                     返回条数（默认 8，最多 50）

read 选项:
  --session <会话ID>              按会话读（与事件ID二选一）
  --limit <N>                     按会话读时的条数（默认 20）
  --raw                           附带原始 jsonl 行

其它: --json 输出 JSON；--color auto|always|never

索引范围:
  · WorkBuddy 国内 / 国际：<数据目录>/projects/**/*.jsonl
  · Claude Code：~/.claude/projects/**/*.jsonl
  库文件：~/.wbmux/memory/memory.db；只读扫描源文件，不改动任何会话数据。

给 Agent 接入（MCP）:
  在 MCP 客户端里把命令配成  wbmux memory mcp
  可用工具：memory_describe（看库结构与统计）、memory_search（检索）、
            memory_read（按 id/会话读原文）、memory_query（只读 SQL）
`)
}

func cmdMemoryIndex(u *ui, probe *variant.Probe, full, jsonOut bool) error {
	start := time.Now()
	res, err := memory.Index(probe, memory.IndexOptions{Full: full})
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSONTo(u, res)
	}
	u.title("记忆库索引完成")
	u.kv("扫描文件", fmt.Sprintf("%d 个（%d 个有新增）", res.ScannedFiles, res.IndexedFiles))
	u.kv("新增事件", fmt.Sprintf("%d 条", res.NewEvents))
	if res.SkippedLines > 0 {
		u.kv("跳过坏行", fmt.Sprintf("%d 条（解析不了的 JSON 行）", res.SkippedLines))
	}
	u.kv("耗时", fmt.Sprintf("%.1fs", time.Since(start).Seconds()))
	u.kv("库文件", fmt.Sprintf("%s（%s）", res.DBPath, humanBytes(res.DBSizeBytes)))
	if res.NewEvents == 0 {
		u.blank()
		u.info("没有新内容；源会话文件没变化时重复执行是空操作")
	}
	return nil
}

func cmdMemoryStats(u *ui, probe *variant.Probe, jsonOut bool) error {
	st, err := memory.GetStats(probe)
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSONTo(u, st)
	}
	if !st.Exists {
		u.info("记忆库还没建立：" + st.DBPath)
		u.info("运行 `wbmux memory index` 扫描本机会话，或打开界面「会话与数据 → 记忆库」点「立即索引」")
		return nil
	}
	u.title("记忆库")
	u.kv("库文件", fmt.Sprintf("%s（%s）", st.DBPath, humanBytes(st.DBSizeBytes)))
	u.kv("规模", fmt.Sprintf("%d 个会话 · %d 条事件 · %d 个文件", st.Sessions, st.Events, st.Files))
	if st.FirstTs > 0 {
		u.kv("时间跨度", fmt.Sprintf("%s → %s", memoryTime(st.FirstTs), memoryTime(st.LastTs)))
	}
	for _, s := range st.Sources {
		u.kv("  "+memory.SourceLabel(s.Source), fmt.Sprintf("%d 个会话 · %d 条事件", s.Sessions, s.Events))
	}
	if len(st.Recent) > 0 {
		u.blank()
		fmt.Fprintln(u.w, u.bold("最近会话"))
		for _, r := range st.Recent {
			title := r.Title
			if title == "" {
				title = "（无标题）"
			}
			u.bullet(fmt.Sprintf("%s  %s  %s  %d 条", memoryTime(r.LastTs), memory.SourceLabel(r.Source), title, r.Events))
			u.kv("  会话", r.SessionID)
			if r.Project != "" {
				u.kv("  项目", r.Project)
			}
		}
	}
	return nil
}

func cmdMemorySearch(u *ui, probe *variant.Probe, query, source, session, limitStr string, jsonOut bool) error {
	query = strings.TrimSpace(query)
	if query == "" {
		return fmt.Errorf("缺少检索词，例如 `wbmux memory search 内存泄漏`")
	}
	limit := 8
	if strings.TrimSpace(limitStr) != "" {
		n, err := strconv.Atoi(strings.TrimSpace(limitStr))
		if err != nil || n <= 0 {
			return fmt.Errorf("--limit 需要正整数")
		}
		limit = n
	}
	res, err := memory.Search(probe, memory.SearchQuery{
		Query: query, Source: source, SessionID: session, Limit: limit,
	})
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSONTo(u, res)
	}
	if len(res.Hits) == 0 {
		u.warn(fmt.Sprintf("没有命中「%s」（共 0 条；库里有 %d 条事件）", res.Query, res.Total))
		return nil
	}
	u.info(fmt.Sprintf("「%s」命中 %d 条，显示前 %d 条（%s）", res.Query, res.Total, len(res.Hits), searchModeLabel(res.Mode)))
	for _, h := range res.Hits {
		fmt.Fprintln(u.w)
		fmt.Fprintf(u.w, "%s %s  %s  %s  %s\n", u.cyan(fmt.Sprintf("#%d", h.ID)), memoryTime(h.TS),
			memory.SourceLabel(h.Source), h.Role+"/"+h.Kind, h.Project)
		fmt.Fprintf(u.w, "  %s\n", h.Snippet)
		fmt.Fprintf(u.w, "  %s\n", u.dim("会话 "+h.SessionID+" · 第 "+strconv.Itoa(h.Line)+" 行 · wbmux memory read "+strconv.FormatInt(h.ID, 10)))
	}
	return nil
}

func searchModeLabel(mode string) string {
	if mode == "like" {
		return "短词 LIKE 匹配"
	}
	return "FTS trigram"
}

func cmdMemoryRead(u *ui, probe *variant.Probe, args []string, session, limitStr string, raw, jsonOut bool) error {
	var ids []int64
	for _, a := range args {
		for _, part := range strings.Split(a, ",") {
			p := strings.TrimSpace(strings.TrimPrefix(part, "#"))
			if p == "" {
				continue
			}
			n, err := strconv.ParseInt(p, 10, 64)
			if err != nil || n <= 0 {
				return fmt.Errorf("事件 id 不合法：%q", p)
			}
			ids = append(ids, n)
		}
	}
	if len(ids) == 0 && strings.TrimSpace(session) == "" {
		return fmt.Errorf("请给出事件 id（如 `wbmux memory read 12 15`），或用 --session <会话ID>")
	}
	limit := 20
	if strings.TrimSpace(limitStr) != "" {
		n, err := strconv.Atoi(strings.TrimSpace(limitStr))
		if err != nil || n <= 0 {
			return fmt.Errorf("--limit 需要正整数")
		}
		limit = n
	}
	events, err := memory.Read(probe, memory.ReadQuery{
		IDs: ids, SessionID: session, Limit: limit, IncludeRaw: raw,
	})
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSONTo(u, events)
	}
	if len(events) == 0 {
		u.warn("没有找到对应事件")
		return nil
	}
	for i, ev := range events {
		if i > 0 {
			fmt.Fprintln(u.w)
		}
		fmt.Fprintf(u.w, "%s %s  %s  %s  %s\n", u.cyan(fmt.Sprintf("#%d", ev.ID)), memoryTime(ev.TS),
			memory.SourceLabel(ev.Source), ev.Role+"/"+ev.Kind, ev.Project)
		fmt.Fprintln(u.w, ev.Text)
		if raw && ev.Raw != "" {
			fmt.Fprintln(u.w, u.dim("raw: "+ev.Raw))
		}
	}
	return nil
}

func cmdMemoryQuery(u *ui, probe *variant.Probe, sql string, jsonOut bool) error {
	sql = strings.TrimSpace(sql)
	if sql == "" {
		return fmt.Errorf("缺少 SQL，例如 `wbmux memory query \"select count(*) from events\"`")
	}
	res, err := memory.QuerySQL(probe, sql)
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSONTo(u, res)
	}
	if len(res.Rows) == 0 {
		u.info("查询没有返回行")
		return nil
	}
	u.info(fmt.Sprintf("返回 %d 行%s", res.RowCount, map[bool]string{true: "（已截断，最多 200 行）", false: ""}[res.Truncated]))
	for _, row := range res.Rows {
		parts := make([]string, 0, len(res.Columns))
		for _, c := range res.Columns {
			parts = append(parts, fmt.Sprintf("%s=%v", c, row[c]))
		}
		u.bullet(strings.Join(parts, "  "))
	}
	return nil
}

func memoryTime(ms int64) string {
	if ms <= 0 {
		return "未知时间"
	}
	return time.UnixMilli(ms).Format("2006-01-02 15:04")
}

func humanBytes(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KB", "MB", "GB", "TB"}
	v := float64(n)
	for _, u := range units {
		v /= 1024
		if v < 1024 || u == units[len(units)-1] {
			return fmt.Sprintf("%.1f %s", v, u)
		}
	}
	return fmt.Sprintf("%d B", n)
}
