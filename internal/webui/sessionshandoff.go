// 会话交接的界面接口。
//
//	POST /api/sessions/handoff  {id?, note?}  →  {id, title, fileName, filePath, prompt, stats}
//	GET  /api/embed/current                   →  {detected, id, vendor, title, ...}
//
// 与旧版只返回一长段 Markdown 不同：现在**落盘**一份交接文档
// （~/.wbmux/handoffs/handoff_<id8>_<stamp>.md），只把几行短提示词返回给
// 界面复制。完整文档由小面板（/embed 的「会话交接」）读取查看。
//
// id 为空时自动识别"当前对话"（小面板的「交接当前对话」按钮）：
// 取 WB 会话 jsonl 中最近写入的那个（见 sessions.DetectRecent；
// 不再要求 30 分钟内有写入——切回几小时前的对话时也该能一键交接）。
package webui

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/HMuSeaB/wbmux/internal/sessions"
)

// scanSessions 串行化扫描（与 /api/sessions 共用 scanMu）。
func (s *Server) scanSessions(days, keep int, refresh bool) (*sessions.Index, error) {
	scanMu.Lock()
	defer scanMu.Unlock()
	return sessions.Scan(s.probe(), sessions.Options{
		Refresh:        refresh,
		KeepDays:       days,
		KeepPerProject: keep,
	})
}

// findSession 在索引里按 id（+ 可选 vendor）找会话。
func findSession(idx *sessions.Index, id string, v sessions.Vendor) *sessions.Session {
	if idx == nil {
		return nil
	}
	for i := range idx.Sessions {
		if idx.Sessions[i].ID == id && (v == "" || idx.Sessions[i].Vendor == v) {
			return &idx.Sessions[i]
		}
	}
	return nil
}

// SetOpenConversation 记录客户端界面当前打开的会话 id。
//
// 由注入守护每轮经 CDP 从渲染进程读到后回调进来（见 cmd/wbmux 的
// inject.RunDaemon 接线）；空串表示读不到（没开对话页或客户端断了）。
func (s *Server) SetOpenConversation(id string) {
	s.openConvMu.Lock()
	s.openConv = id
	s.openConvMu.Unlock()
}

// OpenConversation 返回最近一次观测到的"界面正开着的会话"。
func (s *Server) OpenConversation() string {
	s.openConvMu.RLock()
	defer s.openConvMu.RUnlock()
	return s.openConv
}

// handleSessionsHandoff 生成一份交接文档并返回短提示词。
//
// id 为空时自动识别当前对话（小面板一键交接）；显式给 id 时按该会话生成。
func (s *Server) handleSessionsHandoff(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	var req struct {
		ID   string `json:"id"`
		Note string `json:"note"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体无法解析")
		return
	}
	id := strings.TrimSpace(req.ID)
	note := strings.TrimSpace(req.Note)
	if len(note) > 4000 {
		note = note[:4000]
	}

	q := r.URL.Query()
	days, keep := intParam(q.Get("days"), 30), intParam(q.Get("keep"), 1)
	idx, err := s.scanSessions(days, keep, false)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if id == "" {
		// 自动识别当前对话：优先用界面正开着的那个会话（注入守护经 CDP
		// 读到的，见 OpenConversation）；读不到再退回最近写入的那份 WB
		// jsonl（不限活跃窗口——用户切回几小时前的对话点"交接"也该能用，
		// 见 sessions.DetectRecent）。
		id = s.OpenConversation()
		if id != "" && findSession(idx, id, "") == nil {
			// 缓存里可能还没有这个会话（刚新建的）→ 强制重扫一次。
			if idx2, err2 := s.scanSessions(days, keep, true); err2 == nil {
				idx = idx2
			}
			if findSession(idx, id, "") == nil {
				// 界面开的会话还没进索引（刚建、尚未落库）：退回最近写入的那个。
				id = ""
			}
		}
		if id == "" {
			cur, derr := sessions.DetectRecent(s.dataDirOf)
			if derr != nil {
				writeErr(w, http.StatusBadRequest, derr.Error())
				return
			}
			id = cur.ID
			// 缓存里可能还没有这个会话（刚新建的）→ 强制重扫一次。
			if findSession(idx, cur.ID, cur.Vendor) == nil {
				if idx2, err2 := s.scanSessions(days, keep, true); err2 == nil {
					idx = idx2
				}
			}
		}
	}

	saved, err := sessions.SaveHandoff(idx, id, s.dataDirOf, note, "")
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.logf("会话交接：%s → %s（诉求 %d / 文件 %d / 命令 %d）",
		shortID(id), saved.FileName, saved.Stats.UserTurns, saved.Stats.Files, saved.Stats.Commands)
	writeJSON(w, saved)
}

// handleEmbedCurrent 返回自动识别到的"当前对话"（小面板显示与一键交接用）。
//
// 来源两层：
//  1. 界面当前打开的会话（OpenConversation，注入守护经 CDP 读到的
//     routeConversationId）。只看 jsonl mtime 时，另一个项目里正在跑的
//     会话会把「当前对话」抢走（2026-12-30 用户报），所以它优先。
//  2. 读不到（没注入 / 客户端关了 / 刚建的会话还没进索引）时退回最近写入
//     的会话，不限 30 分钟活跃窗口：面板要的是一张能交接的卡，不是活跃度
//     探针，active/ageSec 如实告诉前端它有多新。
func (s *Server) handleEmbedCurrent(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET")
		return
	}
	q := r.URL.Query()
	days, keep := intParam(q.Get("days"), 30), intParam(q.Get("keep"), 1)
	idx, err := s.scanSessions(days, keep, false)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	// 1) 界面正开着的会话。
	if openID := s.OpenConversation(); openID != "" {
		sess := findSession(idx, openID, "")
		if sess == nil {
			if idx2, err2 := s.scanSessions(days, keep, true); err2 == nil {
				idx = idx2
				sess = findSession(idx, openID, "")
			}
		}
		if sess != nil {
			writeJSON(w, map[string]any{
				"detected":  true,
				"source":    "open",
				"id":        sess.ID,
				"vendor":    sess.Vendor,
				"mtimeMs":   sess.UpdatedMs,
				"active":    true,
				"ageSec":    0,
				"title":     sess.Title,
				"project":   sess.ProjectRaw,
				"sizeBytes": sess.SizeBytes,
				"updatedMs": sess.UpdatedMs,
				"health":    sess.Health,
			})
			return
		}
	}

	// 2) 回退：最近写入的会话。
	cur, err := sessions.DetectRecent(s.dataDirOf)
	if err != nil {
		writeJSON(w, map[string]any{"detected": false, "reason": err.Error()})
		return
	}
	sess := findSession(idx, cur.ID, cur.Vendor)
	if sess == nil {
		if idx2, err2 := s.scanSessions(days, keep, true); err2 == nil {
			idx = idx2
			sess = findSession(idx, cur.ID, cur.Vendor)
		}
	}
	if sess == nil {
		writeJSON(w, map[string]any{"detected": false, "reason": "当前对话不在会话索引里"})
		return
	}
	writeJSON(w, map[string]any{
		"detected":  true,
		"source":    "recent",
		"id":        cur.ID,
		"vendor":    cur.Vendor,
		"mtimeMs":   cur.MTimeMs,
		"active":    cur.Active,
		"ageSec":    cur.AgeSec,
		"title":     sess.Title,
		"project":   sess.ProjectRaw,
		"sizeBytes": sess.SizeBytes,
		"updatedMs": sess.UpdatedMs,
		"health":    sess.Health,
	})
}

// handleEmbedHandoffDelete 删除一份交接文档（小面板「交接」里每行的 ×）。
//
// 只删 ~/.wbmux/handoffs 下的 handoff_*.md，文件名过与读取同一套校验。
func (s *Server) handleEmbedHandoffDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	var req struct {
		File string `json:"file"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<13)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体无法解析")
		return
	}
	file := strings.TrimSpace(req.File)
	if err := sessions.DeleteHandoff("", file); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.logf("删除交接文档：%s", file)
	writeJSON(w, map[string]any{"ok": true, "file": file})
}

// handleEmbedHandoffClean 清理旧交接文档：只保留最近 keep 份（按修改时间）。
//
// keep <= 0 清空全部。按文件全局排序清理，同一会话的历史旧版一并带走。
func (s *Server) handleEmbedHandoffClean(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	var req struct {
		Keep int `json:"keep"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<13)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体无法解析")
		return
	}
	if req.Keep < 0 {
		req.Keep = 0
	}
	removed, freed, err := sessions.CleanHandoffs("", req.Keep)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if removed > 0 {
		s.logf("清理旧交接文档：删除 %d 份（保留最近 %d 份，释放 %d 字节）", removed, req.Keep, freed)
	}
	writeJSON(w, map[string]any{"removed": removed, "freedBytes": freed, "keep": req.Keep})
}

// handleEmbedHandoffs 列出最近的交接文档（小面板「交接」用）。
func (s *Server) handleEmbedHandoffs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET")
		return
	}
	items, err := sessions.ListHandoffs("")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]any{"items": items})
}

// handleEmbedHandoff 读取一份交接文档的完整内容（小面板点开某条时用）。
func (s *Server) handleEmbedHandoff(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET")
		return
	}
	file := strings.TrimSpace(r.URL.Query().Get("file"))
	md, err := sessions.ReadHandoff("", file)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, map[string]any{"file": file, "markdown": md})
}

// shortID 取 id 前 8 位（日志用）。
func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}
