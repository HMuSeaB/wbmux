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
		// 自动识别当前对话：最近写入的那份 WB jsonl（不限活跃窗口——
		// 用户切回几小时前的对话点"交接"也该能用，见 sessions.DetectRecent）。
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
// 识别口径是"最近写入的会话"而不是"30 分钟内正在聊的会话"：面板要的是
// 一张能交接的卡，不是活跃度探针。active/ageSec 如实告诉前端它有多新。
func (s *Server) handleEmbedCurrent(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET")
		return
	}
	cur, err := sessions.DetectRecent(s.dataDirOf)
	if err != nil {
		writeJSON(w, map[string]any{"detected": false, "reason": err.Error()})
		return
	}
	q := r.URL.Query()
	days, keep := intParam(q.Get("days"), 30), intParam(q.Get("keep"), 1)
	idx, err := s.scanSessions(days, keep, false)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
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

// handleEmbedHandoffs 列出最近的交接文档（小面板「会话交接」用）。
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
