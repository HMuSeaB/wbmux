package webui

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/HMuSeaB/wbmux/internal/memory"
)

// 记忆库接口（界面「会话与数据 → 记忆库」）。
//
//	GET  /api/memory/stats    库统计 + 索引状态
//	POST /api/memory/index    启动一次索引（full=true 重建）；立即返回，后台执行
//	GET  /api/memory/search   全文检索（?q=&limit=&source=）
//	GET  /api/memory/read     读事件原文（?id=1,2 或 ?session=<id>）
//
// 索引是长任务（全量几百 MB 的 jsonl 约几十秒），所以 POST 启动后台 goroutine，
// 界面轮询 stats 里的 indexing 字段。后端操作放在 Server 的可注入函数字段上
// （与 liveAccountsFn 等同一套做法），测试可以替换成假数据，不碰真实 Electron。

// memoryStatsResponse 是 stats 接口的返回：库统计 + 当前索引状态。
type memoryStatsResponse struct {
	memory.Stats
	Indexing       bool                `json:"indexing"`
	LastIndex      *memory.IndexResult `json:"lastIndex,omitempty"`
	LastIndexError string              `json:"lastIndexError,omitempty"`
}

func (s *Server) handleMemoryStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET")
		return
	}
	if s.memoryStatsFn == nil {
		writeErr(w, http.StatusServiceUnavailable, "记忆库未启用")
		return
	}
	st, err := s.memoryStatsFn(s.probe())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	resp := memoryStatsResponse{Stats: *st}
	s.memoryIndexMu.Lock()
	resp.Indexing = s.memoryIndexing
	resp.LastIndex = s.memoryLastIndex
	resp.LastIndexError = s.memoryLastIndexErr
	s.memoryIndexMu.Unlock()
	writeJSON(w, resp)
}

type memoryIndexRequest struct {
	Full bool `json:"full"`
}

func (s *Server) handleMemoryIndex(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	if s.memoryIndexFn == nil {
		writeErr(w, http.StatusServiceUnavailable, "记忆库未启用")
		return
	}
	var req memoryIndexRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, "请求体无法解析")
		return
	}

	s.memoryIndexMu.Lock()
	if s.memoryIndexing {
		s.memoryIndexMu.Unlock()
		writeErr(w, http.StatusConflict, "已有索引任务在进行，请稍候")
		return
	}
	s.memoryIndexing = true
	s.memoryLastIndexErr = ""
	s.memoryIndexMu.Unlock()

	probe := s.probe()
	go func() {
		res, err := s.memoryIndexFn(probe, req.Full)
		s.memoryIndexMu.Lock()
		s.memoryIndexing = false
		if err != nil {
			s.memoryLastIndexErr = err.Error()
			s.memoryIndexMu.Unlock()
			s.logf("记忆库索引失败：%v", err)
			return
		}
		s.memoryLastIndex = res
		s.memoryIndexMu.Unlock()
		s.logf("记忆库索引完成：扫描 %d 个文件，新增 %d 条事件（%.1fs）",
			res.ScannedFiles, res.NewEvents, float64(res.DurationMs)/1000)
	}()

	writeJSON(w, map[string]any{"started": true, "full": req.Full})
}

func (s *Server) handleMemorySearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET")
		return
	}
	if s.memorySearchFn == nil {
		writeErr(w, http.StatusServiceUnavailable, "记忆库未启用")
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeErr(w, http.StatusBadRequest, "缺少检索词 q")
		return
	}
	limit := 20
	if v := strings.TrimSpace(r.URL.Query().Get("limit")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	res, err := s.memorySearchFn(s.probe(), memory.SearchQuery{
		Query:     q,
		Source:    strings.TrimSpace(r.URL.Query().Get("source")),
		SessionID: strings.TrimSpace(r.URL.Query().Get("session")),
		Limit:     limit,
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, res)
}

func (s *Server) handleMemoryRead(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET")
		return
	}
	if s.memoryReadFn == nil {
		writeErr(w, http.StatusServiceUnavailable, "记忆库未启用")
		return
	}
	var ids []int64
	if raw := strings.TrimSpace(r.URL.Query().Get("id")); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			n, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
			if err != nil || n <= 0 {
				writeErr(w, http.StatusBadRequest, "id 不合法")
				return
			}
			ids = append(ids, n)
		}
	}
	session := strings.TrimSpace(r.URL.Query().Get("session"))
	if len(ids) == 0 && session == "" {
		writeErr(w, http.StatusBadRequest, "缺少 id 或 session")
		return
	}
	events, err := s.memoryReadFn(s.probe(), memory.ReadQuery{IDs: ids, SessionID: session, Limit: 50})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if events == nil {
		events = []memory.Event{}
	}
	writeJSON(w, map[string]any{"events": events})
}
