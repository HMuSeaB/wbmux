package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

func TestDefaultDBPath(t *testing.T) {
	root := t.TempDir()
	restore := config.SetRoot(root)
	defer restore()
	p, err := DefaultDBPath()
	if err != nil {
		t.Fatalf("DefaultDBPath: %v", err)
	}
	want := filepath.Join(root, "memory", "memory.db")
	if p != want {
		t.Fatalf("DefaultDBPath = %q，期望 %q", p, want)
	}
}

func TestDiscoverFindsSourcesUnderHome(t *testing.T) {
	home := t.TempDir()
	probe := &variant.Probe{GOOS: "windows", Home: home}

	write := func(rel string) string {
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write(filepath.Join(".workbuddy", "projects", "p1", "a.jsonl"))
	write(filepath.Join(".workbuddy-ai", "projects", "p2", "b.jsonl"))
	write(filepath.Join(".claude", "projects", "p3", "c.jsonl"))
	// 非 jsonl 与更深层目录
	write(filepath.Join(".workbuddy", "projects", "p1", "note.txt"))
	write(filepath.Join(".claude", "projects", "p3", "sub", "d.jsonl"))

	srcs := Discover(probe)
	got := map[string]int{}
	for _, s := range srcs {
		got[s.Name] = len(s.Files)
	}
	if got[SourceWBCN] != 1 || got[SourceWBIntl] != 1 || got[SourceClaude] != 2 {
		t.Fatalf("Discover 结果异常: %+v（sources=%+v）", got, srcs)
	}
	// 不存在的目录不应出现空来源
	if len(srcs) != 3 {
		t.Fatalf("应有 3 个来源，得到 %d", len(srcs))
	}
}

func TestDiscoverEmptyHome(t *testing.T) {
	probe := &variant.Probe{GOOS: "windows", Home: t.TempDir()}
	if srcs := Discover(probe); len(srcs) != 0 {
		t.Fatalf("空主目录不该有来源: %+v", srcs)
	}
}

// TestIndexSearchReadLive 端到端跑真实脚本（需要本机有客户端 Node 运行时）。
// 没有运行时的环境（CI 等）跳过。
func TestIndexSearchReadLive(t *testing.T) {
	probe := variant.DefaultProbe()
	if _, err := findNodeExe(probe); err != nil {
		t.Skipf("本机没有可用的 Node 运行时: %v", err)
	}

	home := t.TempDir()
	wbDir := filepath.Join(home, ".workbuddy", "projects", "demo")
	if err := os.MkdirAll(wbDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wbFile := filepath.Join(wbDir, "sess-wb.jsonl")
	wbLines := []string{
		`{"type":"ai-title","aiTitle":"排查内存泄漏","sessionId":"sess-wb","cwd":"D:\\demo","timestamp":1790306140000}`,
		`{"type":"message","role":"user","timestamp":1790306141000,"sessionId":"sess-wb","cwd":"D:\\demo","content":[{"type":"input_text","text":"帮我看看内存泄漏的原因"}]}`,
		`{"type":"function_call","timestamp":1790306142000,"sessionId":"sess-wb","cwd":"D:\\demo","name":"Bash","arguments":"{\"command\":\"tmp_leak_repro --iter 1000\"}"}`,
		`{"type":"function_call_result","timestamp":1790306143000,"sessionId":"sess-wb","cwd":"D:\\demo","name":"Bash","output":{"type":"text","text":"leak detected at 0xdeadbeef"}}`,
	}
	if err := os.WriteFile(wbFile, []byte(strings.Join(wbLines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	clDir := filepath.Join(home, ".claude", "projects", "demo-claude")
	if err := os.MkdirAll(clDir, 0o755); err != nil {
		t.Fatal(err)
	}
	clFile := filepath.Join(clDir, "sess-cl.jsonl")
	clLines := []string{
		`{"type":"summary","summary":"重构 SQLite 桥接层","sessionId":"sess-cl"}`,
		`{"type":"user","timestamp":"2026-11-11T10:00:00.000Z","sessionId":"sess-cl","cwd":"D:\\claude","message":{"role":"user","content":"请重构数据库桥接层"}}`,
		`{"type":"assistant","timestamp":"2026-11-11T10:01:00.000Z","sessionId":"sess-cl","cwd":"D:\\claude","message":{"role":"assistant","content":[{"type":"text","text":"先看 internal/migrate/sqlite.go"},{"type":"tool_use","name":"Read","input":{"file_path":"internal/migrate/sqlite.go"}}]}}`,
	}
	if err := os.WriteFile(clFile, []byte(strings.Join(clLines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(t.TempDir(), "memory.db")
	srcs := []Source{
		{Name: SourceWBCN, Root: wbDir, Files: []string{wbFile}},
		{Name: SourceClaude, Root: clDir, Files: []string{clFile}},
	}

	res, err := indexTo(probe, dbPath, srcs, IndexOptions{})
	if err != nil {
		t.Fatalf("indexTo: %v", err)
	}
	if res.ScannedFiles != 2 || res.IndexedFiles != 2 || res.NewEvents != 7 {
		t.Fatalf("索引结果异常: %+v", res)
	}

	// 重复索引：没有新增
	res2, err := indexTo(probe, dbPath, srcs, IndexOptions{})
	if err != nil {
		t.Fatalf("indexTo 第二次: %v", err)
	}
	if res2.NewEvents != 0 || res2.IndexedFiles != 0 {
		t.Fatalf("重复索引不该新增: %+v", res2)
	}

	// 追加一行 → 增量只收新行
	f, err := os.OpenFile(wbFile, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"message","role":"user","timestamp":1790306200000,"sessionId":"sess-wb","cwd":"D:\\demo","content":[{"type":"input_text","text":"第二个问题：如何减少内存占用"}]}` + "\n")
	_ = f.Close()
	res3, err := indexTo(probe, dbPath, srcs, IndexOptions{})
	if err != nil {
		t.Fatalf("indexTo 第三次: %v", err)
	}
	if res3.NewEvents != 1 || res3.IndexedFiles != 1 {
		t.Fatalf("增量索引结果异常: %+v", res3)
	}

	// 统计
	st, err := statsAt(probe, dbPath)
	if err != nil {
		t.Fatalf("statsAt: %v", err)
	}
	if !st.Exists || st.Events != 8 || st.Sessions != 2 {
		t.Fatalf("统计异常: %+v", st)
	}
	if len(st.Sources) != 2 || len(st.Recent) != 2 {
		t.Fatalf("来源/最近会话异常: %+v", st)
	}

	// 3 字以上：FTS trigram
	sr, err := searchAt(probe, dbPath, SearchQuery{Query: "内存泄漏", Limit: 10})
	if err != nil {
		t.Fatalf("searchAt: %v", err)
	}
	if sr.Mode != "fts" || len(sr.Hits) == 0 {
		t.Fatalf("FTS 检索异常: %+v", sr)
	}
	// 2 字：退回 LIKE
	sr2, err := searchAt(probe, dbPath, SearchQuery{Query: "内存", Limit: 10})
	if err != nil {
		t.Fatalf("searchAt 短词: %v", err)
	}
	if sr2.Mode != "like" || sr2.Total != 3 {
		t.Fatalf("短词检索异常: %+v", sr2)
	}
	// 来源过滤
	sr3, err := searchAt(probe, dbPath, SearchQuery{Query: "sqlite", Source: SourceClaude, Limit: 10})
	if err != nil {
		t.Fatalf("searchAt 来源过滤: %v", err)
	}
	if len(sr3.Hits) == 0 || sr3.Hits[0].Source != SourceClaude {
		t.Fatalf("来源过滤异常: %+v", sr3)
	}

	// 读原文
	events, err := readAt(probe, dbPath, ReadQuery{IDs: []int64{sr.Hits[0].ID}, IncludeRaw: true})
	if err != nil {
		t.Fatalf("readAt: %v", err)
	}
	if len(events) != 1 || events[0].Raw == "" || !strings.Contains(events[0].Text, "内存泄漏") {
		t.Fatalf("readAt 异常: %+v", events)
	}
	// 按会话读
	bySession, err := readAt(probe, dbPath, ReadQuery{SessionID: "sess-cl", Limit: 50})
	if err != nil {
		t.Fatalf("readAt by session: %v", err)
	}
	if len(bySession) != 3 {
		t.Fatalf("按会话读应得 3 条，得到 %d", len(bySession))
	}

	// 只读 SQL：SELECT 可用，写被拒
	qr, err := QuerySQLAt(probe, dbPath, "SELECT source, COUNT(*) AS n FROM events GROUP BY source ORDER BY n DESC")
	if err != nil {
		t.Fatalf("QuerySQLAt: %v", err)
	}
	if qr.RowCount != 2 {
		t.Fatalf("查询结果异常: %+v", qr)
	}
	if _, err := QuerySQLAt(probe, dbPath, "DELETE FROM events"); err == nil {
		t.Fatalf("DELETE 应被拒绝")
	}
	if _, err := QuerySQLAt(probe, dbPath, "SELECT 1; DROP TABLE events"); err == nil {
		t.Fatalf("多语句应被拒绝")
	}

	// 重建（Full）：库被清空后重新索引，结果与第一次相同
	if _, err := indexTo(probe, dbPath, srcs, IndexOptions{Full: true}); err != nil {
		t.Fatalf("Full 重建: %v", err)
	}
	st2, err := statsAt(probe, dbPath)
	if err != nil {
		t.Fatalf("重建后 statsAt: %v", err)
	}
	if st2.Events != 8 {
		t.Fatalf("重建后应有 8 条事件，得到 %d", st2.Events)
	}
}
