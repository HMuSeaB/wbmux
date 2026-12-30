package webui

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/HMuSeaB/wbmux/internal/memory"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

func TestMemoryAPIAuthAndStats(t *testing.T) {
	env := newTestEnv(t, Options{})

	// 无令牌 → 403
	if resp := env.do(t, http.MethodGet, "/api/memory/stats", "", false); resp.code != http.StatusForbidden {
		t.Fatalf("无令牌应 403，得到 %d", resp.code)
	}

	env.srv.memoryStatsFn = func(*variant.Probe) (*memory.Stats, error) {
		return &memory.Stats{
			Exists: true, DBPath: "/tmp/memory.db", DBSizeBytes: 2048,
			Events: 12, Sessions: 2, Files: 2, FirstTs: 1000, LastTs: 2000,
			Sources: []memory.SourceStat{{Source: memory.SourceWBCN, Sessions: 1, Events: 10}},
			Recent:  []memory.SessionBrief{{SessionID: "s1", Source: memory.SourceWBCN, Title: "测试会话", Events: 10}},
		}, nil
	}

	resp := env.do(t, http.MethodGet, "/api/memory/stats", "", true)
	if resp.code != http.StatusOK {
		t.Fatalf("GET /api/memory/stats = %d: %s", resp.code, resp.body)
	}
	var got memoryStatsResponse
	resp.decode(t, &got)
	if !got.Exists || got.Events != 12 || got.Indexing || len(got.Sources) != 1 || len(got.Recent) != 1 {
		t.Fatalf("stats 响应异常: %+v", got)
	}

	if r := env.do(t, http.MethodPost, "/api/memory/stats", "{}", true); r.code != http.StatusMethodNotAllowed {
		t.Fatalf("POST stats 应 405，得到 %d", r.code)
	}
}

func TestMemoryAPISearchAndRead(t *testing.T) {
	env := newTestEnv(t, Options{})

	var gotQuery memory.SearchQuery
	env.srv.memorySearchFn = func(_ *variant.Probe, q memory.SearchQuery) (*memory.SearchResult, error) {
		gotQuery = q
		return &memory.SearchResult{
			Query: q.Query, Mode: "fts", Total: 1,
			Hits: []memory.Hit{{ID: 7, Source: memory.SourceWBCN, SessionID: "s1", Snippet: "片段", Line: 3}},
		}, nil
	}
	var gotRead memory.ReadQuery
	env.srv.memoryReadFn = func(_ *variant.Probe, q memory.ReadQuery) ([]memory.Event, error) {
		gotRead = q
		return []memory.Event{{ID: 7, Source: memory.SourceWBCN, Text: "原文", Line: 3}}, nil
	}

	if r := env.do(t, http.MethodGet, "/api/memory/search", "", true); r.code != http.StatusBadRequest {
		t.Fatalf("缺 q 应 400，得到 %d", r.code)
	}
	resp := env.do(t, http.MethodGet, "/api/memory/search?q=%E5%86%85%E5%AD%98%E6%B3%84%E6%BC%8F&limit=5&source=wb-cn", "", true)
	if resp.code != http.StatusOK {
		t.Fatalf("搜索失败 %d: %s", resp.code, resp.body)
	}
	var sr memory.SearchResult
	resp.decode(t, &sr)
	if sr.Total != 1 || len(sr.Hits) != 1 || sr.Hits[0].ID != 7 {
		t.Fatalf("搜索结果异常: %+v", sr)
	}
	if gotQuery.Query != "内存泄漏" || gotQuery.Limit != 5 || gotQuery.Source != memory.SourceWBCN {
		t.Fatalf("传给后端的检索参数异常: %+v", gotQuery)
	}

	if r := env.do(t, http.MethodGet, "/api/memory/read", "", true); r.code != http.StatusBadRequest {
		t.Fatalf("缺 id/session 应 400，得到 %d", r.code)
	}
	if r := env.do(t, http.MethodGet, "/api/memory/read?id=abc", "", true); r.code != http.StatusBadRequest {
		t.Fatalf("非法 id 应 400，得到 %d", r.code)
	}
	resp = env.do(t, http.MethodGet, "/api/memory/read?id=7", "", true)
	if resp.code != http.StatusOK {
		t.Fatalf("读原文失败 %d: %s", resp.code, resp.body)
	}
	var rr struct {
		Events []memory.Event `json:"events"`
	}
	resp.decode(t, &rr)
	if len(rr.Events) != 1 || rr.Events[0].Text != "原文" {
		t.Fatalf("读原文响应异常: %+v", rr)
	}
	if len(gotRead.IDs) != 1 || gotRead.IDs[0] != 7 {
		t.Fatalf("传给后端的读参数异常: %+v", gotRead)
	}
}

func TestMemoryAPIIndexAsync(t *testing.T) {
	env := newTestEnv(t, Options{})

	release := make(chan struct{})
	started := make(chan struct{}, 1)
	env.srv.memoryStatsFn = func(*variant.Probe) (*memory.Stats, error) {
		return &memory.Stats{Exists: true, DBPath: "/tmp/memory.db"}, nil
	}
	env.srv.memoryIndexFn = func(_ *variant.Probe, full bool) (*memory.IndexResult, error) {
		started <- struct{}{}
		<-release
		return &memory.IndexResult{ScannedFiles: 3, IndexedFiles: 2, NewEvents: 42, DurationMs: 1500, DBPath: "/tmp/memory.db"}, nil
	}

	if r := env.do(t, http.MethodGet, "/api/memory/index", "", true); r.code != http.StatusMethodNotAllowed {
		t.Fatalf("GET index 应 405，得到 %d", r.code)
	}

	resp := env.do(t, http.MethodPost, "/api/memory/index", `{"full":false}`, true)
	if resp.code != http.StatusOK {
		t.Fatalf("POST index 失败 %d: %s", resp.code, resp.body)
	}
	var startedResp struct {
		Started bool `json:"started"`
		Full    bool `json:"full"`
	}
	resp.decode(t, &startedResp)
	if !startedResp.Started || startedResp.Full {
		t.Fatalf("启动响应异常: %+v", startedResp)
	}

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("后台索引没有启动")
	}

	// 正在索引时：stats 报 indexing=true，再次 POST 返回 409
	resp = env.do(t, http.MethodGet, "/api/memory/stats", "", true)
	var st memoryStatsResponse
	resp.decode(t, &st)
	if !st.Indexing {
		t.Fatalf("索引进行中 stats.Indexing 应为 true: %+v", st)
	}
	if r := env.do(t, http.MethodPost, "/api/memory/index", `{}`, true); r.code != http.StatusConflict {
		t.Fatalf("并发索引应 409，得到 %d", r.code)
	}

	close(release)
	deadline := time.Now().Add(3 * time.Second)
	for {
		resp = env.do(t, http.MethodGet, "/api/memory/stats", "", true)
		st = memoryStatsResponse{}
		resp.decode(t, &st)
		if !st.Indexing {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("索引结束后 indexing 仍为 true")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st.LastIndex == nil || st.LastIndex.NewEvents != 42 {
		t.Fatalf("完成后未记录 lastIndex: %+v", st)
	}
}

func TestMemoryAPIStatsError(t *testing.T) {
	env := newTestEnv(t, Options{})
	env.srv.memoryStatsFn = func(*variant.Probe) (*memory.Stats, error) {
		return nil, json.Unmarshal([]byte("{"), new(any))
	}
	resp := env.do(t, http.MethodGet, "/api/memory/stats", "", true)
	if resp.code != http.StatusInternalServerError {
		t.Fatalf("后端错误应 500，得到 %d", resp.code)
	}
}
