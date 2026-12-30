package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/HMuSeaB/wbmux/internal/memory"
)

type rpcOut struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func TestServeMemoryMCP(t *testing.T) {
	b := memoryBackend{
		Stats: func() (*memory.Stats, error) {
			return &memory.Stats{
				Exists: true, DBPath: "/tmp/memory.db", DBSizeBytes: 2048,
				Events: 3, Sessions: 1, Files: 1, FirstTs: 1000, LastTs: 2000,
				Sources: []memory.SourceStat{{Source: memory.SourceWBCN, Sessions: 1, Events: 3}},
				Recent:  []memory.SessionBrief{{SessionID: "s1", Source: memory.SourceWBCN, Title: "排查内存泄漏", Events: 3}},
			}, nil
		},
		Search: func(q memory.SearchQuery) (*memory.SearchResult, error) {
			return &memory.SearchResult{
				Query: q.Query, Mode: "fts", Total: 1,
				Hits: []memory.Hit{{ID: 9, Source: memory.SourceWBCN, SessionID: "s1", Role: "user", Kind: "message:user", Snippet: "内存泄漏排查"}},
			}, nil
		},
		Read: func(q memory.ReadQuery) ([]memory.Event, error) {
			return []memory.Event{{ID: 9, Source: memory.SourceWBCN, SessionID: "s1", Role: "user", Kind: "message:user", Text: "帮我看看内存泄漏"}}, nil
		},
		Query: func(sql string) (*memory.SQLResult, error) {
			return &memory.SQLResult{Columns: []string{"n"}, Rows: []map[string]any{{"n": float64(3)}}, RowCount: 1}, nil
		},
	}

	reqs := []map[string]any{
		{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": "2025-06-18"}},
		{"jsonrpc": "2.0", "method": "notifications/initialized"},
		{"jsonrpc": "2.0", "id": 2, "method": "tools/list"},
		{"jsonrpc": "2.0", "id": 3, "method": "tools/call", "params": map[string]any{"name": "memory_describe", "arguments": map[string]any{}}},
		{"jsonrpc": "2.0", "id": 4, "method": "tools/call", "params": map[string]any{"name": "memory_search", "arguments": map[string]any{"query": "内存泄漏"}}},
		{"jsonrpc": "2.0", "id": 5, "method": "tools/call", "params": map[string]any{"name": "memory_read", "arguments": map[string]any{"event_ids": []int{9}}}},
		{"jsonrpc": "2.0", "id": 6, "method": "tools/call", "params": map[string]any{"name": "memory_query", "arguments": map[string]any{"sql": "select count(*) n from events"}}},
		{"jsonrpc": "2.0", "id": 7, "method": "tools/call", "params": map[string]any{"name": "memory_nope", "arguments": map[string]any{}}},
		{"jsonrpc": "2.0", "id": 8, "method": "ping"},
		{"jsonrpc": "2.0", "id": 9, "method": "bogus/method"},
	}
	var in strings.Builder
	for _, r := range reqs {
		raw, _ := json.Marshal(r)
		in.Write(raw)
		in.WriteByte('\n')
	}

	var out bytes.Buffer
	if err := serveMemoryMCP(strings.NewReader(in.String()), &out, b); err != nil {
		t.Fatalf("serveMemoryMCP: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	// 10 个请求里有 1 个通知，应得到 9 行响应
	if len(lines) != 9 {
		t.Fatalf("应输出 9 行响应（通知不回），得到 %d: %s", len(lines), out.String())
	}
	byID := map[string]rpcOut{}
	for _, ln := range lines {
		var o rpcOut
		if err := json.Unmarshal([]byte(ln), &o); err != nil {
			t.Fatalf("响应不是合法 JSON: %v: %s", err, ln)
		}
		byID[string(o.ID)] = o
	}

	// initialize
	var initRes struct {
		ProtocolVersion string `json:"protocolVersion"`
		Capabilities    struct {
			Tools map[string]any `json:"tools"`
		} `json:"capabilities"`
		ServerInfo struct {
			Name string `json:"name"`
		} `json:"serverInfo"`
	}
	if err := json.Unmarshal(byID["1"].Result, &initRes); err != nil {
		t.Fatalf("initialize result 异常: %v", err)
	}
	if initRes.ProtocolVersion != "2025-06-18" || initRes.ServerInfo.Name != "wbmux-memory" || initRes.Capabilities.Tools == nil {
		t.Fatalf("initialize 响应异常: %+v", initRes)
	}

	// tools/list
	var listRes struct {
		Tools []struct {
			Name        string         `json:"name"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(byID["2"].Result, &listRes); err != nil {
		t.Fatalf("tools/list 异常: %v", err)
	}
	if len(listRes.Tools) != 4 {
		t.Fatalf("应有 4 个工具，得到 %d", len(listRes.Tools))
	}
	names := map[string]bool{}
	for _, tl := range listRes.Tools {
		names[tl.Name] = true
		if tl.InputSchema == nil {
			t.Errorf("工具 %s 缺 inputSchema", tl.Name)
		}
	}
	for _, want := range []string{"memory_describe", "memory_search", "memory_read", "memory_query"} {
		if !names[want] {
			t.Errorf("缺工具 %s", want)
		}
	}

	toolText := func(id string) (string, bool) {
		var res struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		}
		if err := json.Unmarshal(byID[id].Result, &res); err != nil {
			t.Fatalf("id=%s result 异常: %v", id, err)
		}
		if len(res.Content) != 1 || res.Content[0].Type != "text" {
			t.Fatalf("id=%s content 结构异常: %+v", id, res)
		}
		return res.Content[0].Text, res.IsError
	}

	if txt, isErr := toolText("3"); isErr || !strings.Contains(txt, "3 条事件") || !strings.Contains(txt, "排查内存泄漏") {
		t.Errorf("memory_describe 输出异常: isErr=%v %q", isErr, txt)
	}
	if txt, isErr := toolText("4"); isErr || !strings.Contains(txt, "#9") || !strings.Contains(txt, "内存泄漏排查") {
		t.Errorf("memory_search 输出异常: isErr=%v %q", isErr, txt)
	}
	if txt, isErr := toolText("5"); isErr || !strings.Contains(txt, "帮我看看内存泄漏") {
		t.Errorf("memory_read 输出异常: isErr=%v %q", isErr, txt)
	}
	if txt, isErr := toolText("6"); isErr || !strings.Contains(txt, `"n": 3`) {
		t.Errorf("memory_query 输出异常: isErr=%v %q", isErr, txt)
	}
	if txt, isErr := toolText("7"); !isErr || !strings.Contains(txt, "未知工具") {
		t.Errorf("未知工具应 isError=true，得到 isErr=%v %q", isErr, txt)
	}
	if byID["8"].Error != nil {
		t.Errorf("ping 不应报错: %+v", byID["8"].Error)
	}
	if byID["9"].Error == nil || byID["9"].Error.Code != -32601 {
		t.Errorf("未知方法应 -32601，得到 %+v", byID["9"].Error)
	}
}

func TestMemoryMCPDescribeWithoutDB(t *testing.T) {
	b := memoryBackend{
		Stats: func() (*memory.Stats, error) {
			return &memory.Stats{Exists: false, DBPath: "/tmp/none/memory.db"}, nil
		},
	}
	in := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"memory_describe","arguments":{}}}` + "\n"
	var out bytes.Buffer
	if err := serveMemoryMCP(strings.NewReader(in), &out, b); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "记忆库还没建立") || !strings.Contains(out.String(), "wbmux memory index") {
		t.Fatalf("未建库提示异常: %s", out.String())
	}
}
