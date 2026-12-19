package webui

import (
	"errors"
	"fmt"
	"github.com/HMuSeaB/wbmux/internal/custommodels"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/usage"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

// handleAccountsList 返回指定档位已保存的全部脱敏账号列表。
func (s *Server) handleAccountsList(w http.ResponseWriter, r *http.Request) {
	side, sideErr := variant.Parse(r.URL.Query().Get("side"))
	if sideErr != nil {
		writeErr(w, http.StatusBadRequest, "无效的账号档位（必须是 cn 或 intl）")
		return
	}
	accounts, err := credential.ListAccounts(s.probe(), side)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "获取账号列表失败: "+err.Error())
		return
	}
	redacted := make([]credential.RedactedAccount, 0, len(accounts))
	for _, a := range accounts {
		redacted = append(redacted, a.Redact())
	}
	writeJSON(w, map[string]any{
		"side":     string(side),
		"accounts": redacted,
	})
}

func parseAccountMutation(w http.ResponseWriter, r *http.Request) (string, variant.ID, bool) {
	var req struct {
		Side string `json:"side"`
		ID   string `json:"id"`
	}
	if err := decodeAccountMutation(w, r, &req); err != nil {
		writeErr(w, 400, "请求体格式无效")
		return "", "", false
	}
	side, err := variant.Parse(req.Side)
	id := strings.TrimSpace(req.ID)
	if err != nil || (req.Side != "cn" && req.Side != "intl") || id == "" || id == "active" {
		writeErr(w, 400, "请明确指定 cn/intl 和账号 ID")
		return "", "", false
	}
	return id, side, true
}

// handleAccountSwitch 切换当前活跃账号。
func (s *Server) handleAccountSwitch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	id, side, ok := parseAccountMutation(w, r)
	if !ok {
		return
	}
	acc, err := credential.SwitchAccount(s.probe(), side, id)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	usage.InvalidateLiveCache(side)
	s.clearAccountLiveCache(side, "")
	s.note(ProxyLogEntry{
		Level: "info",
		Text:  fmt.Sprintf("已切换至账号：%s (%s)", acc.Nickname, acc.UID),
	})
	writeJSON(w, map[string]any{
		"ok":      true,
		"account": acc.Redact(),
	})
}

// handleAccountDelete 移除指定账号。
func (s *Server) handleAccountDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	id, side, ok := parseAccountMutation(w, r)
	if !ok {
		return
	}
	err := credential.DeleteAccount(s.probe(), side, id)
	deleted := err == nil || errors.Is(err, credential.ErrDeletedDesktopSync)
	if !deleted {
		code := http.StatusInternalServerError
		if errors.Is(err, credential.ErrAccountNotFound) {
			code = http.StatusNotFound
		}
		writeErr(w, code, err.Error())
		return
	}
	usage.InvalidateLiveCache(side)
	s.clearAccountLiveCache(side, "")
	key := accountCacheKey(side, id)
	s.cfgMu.Lock()
	configErr := config.RemoveAccountModelSelection(key)
	s.cfgMu.Unlock()
	// Local targeted cleanup never refreshes another account or rewrites other sources.
	accounts, listErr := credential.ListAccounts(nil, side)
	var modelErr error
	if listErr == nil {
		ids := make([]string, 0, len(accounts))
		for _, a := range accounts {
			ids = append(ids, a.ID)
		}
		_, modelErr = custommodels.RemoveForAccount(filepath.Join(s.probe().DataDir(variant.CN), "models.json"), string(side), id, ids)
	} else {
		modelErr = listErr
	}
	if problem := errors.Join(err, configErr, modelErr); problem != nil {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusInternalServerError)
		writeJSON(w, map[string]any{"ok": false, "deleted": true, "error": "账号已删除，但清理未全部完成：" + problem.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": true, "deleted": true})
}

// handleAccountRefresh 使用 RefreshToken 刷新指定账号（或当前激活账号）的 AccessToken。
func (s *Server) handleAccountRefresh(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	id, side, ok := parseAccountMutation(w, r)
	if !ok {
		return
	}
	acc, err := credential.RefreshAccount(r.Context(), probeHTTPClient(), s.probe(), side, id)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "刷新失败: "+err.Error())
		return
	}
	usage.InvalidateLiveCache(side)
	s.clearAccountLiveCache(side, id)
	s.note(ProxyLogEntry{
		Level: "info",
		Text:  fmt.Sprintf("已成功刷新并保鲜账号：%s (%s)", acc.Nickname, acc.UID),
	})
	writeJSON(w, map[string]any{
		"ok":      true,
		"account": acc.Redact(),
	})
}

// handleAuthStart 发起官方原生拟真登录授权流程。
// 请求体 {"side":"cn"|"intl","activate":true|false}：必须指定档位，默认激活；
// activate=false 只把新账号纳管到多账号池，不抢占当前主账号。
func (s *Server) handleAuthStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	var req struct {
		Side     string `json:"side"`
		Activate *bool  `json:"activate"`
	}
	if err := decodeAccountMutation(w, r, &req); err != nil {
		writeErr(w, 400, "请求体格式无效")
		return
	}
	side, err := variant.Parse(req.Side)
	if err != nil || (req.Side != "cn" && req.Side != "intl") {
		writeErr(w, 400, "请明确指定 cn 或 intl")
		return
	}
	activate := true
	if req.Activate != nil {
		activate = *req.Activate
	}
	mgr := credential.GetDefaultFlowManager(s.probe())
	flow, err := mgr.StartLoginFlowFor(r.Context(), side, activate)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]any{
		"ok":       true,
		"state":    flow.State,
		"authUrl":  flow.AuthURL,
		"side":     string(side),
		"activate": activate,
	})
}

// handleAuthPoll 轮询官方登录授权状态。
func (s *Server) handleAuthPoll(w http.ResponseWriter, r *http.Request) {
	state := strings.TrimSpace(r.URL.Query().Get("state"))
	if state == "" {
		writeErr(w, http.StatusBadRequest, "state 不能为空")
		return
	}
	mgr := credential.GetDefaultFlowManager(s.probe())
	res, err := mgr.PollLoginStatus(r.Context(), state)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if res.Status == "success" {
		side := variant.Intl
		activated := true
		if res.Account != nil {
			if parsed, perr := variant.Parse(res.Account.Side); perr == nil {
				side = parsed
			}
			activated = res.Account.Active
		}
		usage.InvalidateLiveCache(side)
		s.clearAccountLiveCache(side, "")
		if activated {
			s.note(ProxyLogEntry{
				Level: "info",
				Text:  fmt.Sprintf("官方拟真授权成功，已纳管并激活账号：%s (%s)", res.Nickname, res.UID),
			})
		} else {
			s.note(ProxyLogEntry{
				Level: "info",
				Text:  fmt.Sprintf("官方拟真授权成功，已纳管到多账号池（当前主账号不变）：%s (%s)", res.Nickname, res.UID),
			})
		}
	}
	writeJSON(w, res)
}

// handleAuthWebLogin 生成或重定向至带有官方单点登录（SSO）桥接的官网控制台/账单页面。
func (s *Server) handleAuthWebLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET")
		return
	}
	sideParam := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("side")))
	targetParam := strings.TrimSpace(r.URL.Query().Get("target"))
	side, parseErr := variant.Parse(sideParam)
	if parseErr != nil {
		writeErr(w, http.StatusBadRequest, "无效的账号档位（必须是 cn 或 intl）")
		return
	}

	loginURL := credential.GetWebClientLoginURL(s.probe(), side, targetParam)

	// 若请求显式要求 JSON，则返回 JSON 结构
	if r.URL.Query().Get("json") == "1" || strings.Contains(r.Header.Get("Accept"), "application/json") {
		writeJSON(w, map[string]any{
			"ok":  true,
			"url": loginURL,
		})
		return
	}

	// 否则作为普通超链接或 window.open，执行 HTTP 302 临时重定向直达
	http.Redirect(w, r, loginURL, http.StatusFound)
}
