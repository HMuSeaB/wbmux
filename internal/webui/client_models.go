package webui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/custommodels"
	"github.com/HMuSeaB/wbmux/internal/usage"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

// handleInjectCustomModels 把当前**用户手动勾选**的模型同步注入国内客户端
// 自定义模型清单：自选的国际模型 + 其他账号勾选的模型 + 自备提供方（BYOK）。
// 不再自动勾选/注入任何限免模型，避免与账号池条目重复。
func (s *Server) handleInjectCustomModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	added, note, err := s.syncInto()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]any{"added": added, "note": note})
}

// handleInjectCNIntoIntl 把国内版模型反向注入国际版客户端的自定义模型清单（~/.workbuddy-ai/models.json）。
func (s *Server) handleInjectCNIntoIntl(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	added, note, err := s.syncCNIntoIntl()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]any{"added": added, "note": note})
}

// handleIntlModelSelection 获取或更新自选的国际付费模型注入列表
func (s *Server) handleIntlModelSelection(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		cfg, err := config.Load()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, map[string]any{
			"selected": cfg.SelectedIntlModels,
		})
	case http.MethodPost:
		var req struct {
			Selected []string `json:"selected"`
			Model    string   `json:"model"`
			Action   string   `json:"action"` // "toggle", "add", "remove"
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "请求解析失败："+err.Error())
			return
		}

		cfg, err := config.Load()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}

		var updated []string
		if req.Model != "" {
			modelID := strings.TrimSpace(req.Model)
			current := make(map[string]bool)
			for _, m := range cfg.SelectedIntlModels {
				current[strings.ToLower(m)] = true
			}
			targetLower := strings.ToLower(modelID)
			switch req.Action {
			case "remove":
				delete(current, targetLower)
			case "add":
				current[targetLower] = true
			case "toggle", "":
				if current[targetLower] {
					delete(current, targetLower)
				} else {
					current[targetLower] = true
				}
			}
			// 维持已有顺序并去重
			for _, m := range cfg.SelectedIntlModels {
				if current[strings.ToLower(m)] {
					updated = append(updated, m)
					delete(current, strings.ToLower(m))
				}
			}
			if current[targetLower] {
				updated = append(updated, modelID)
			}
		} else {
			// 批量覆盖模式，清洗与去重
			seen := make(map[string]bool)
			for _, m := range req.Selected {
				clean := strings.TrimSpace(m)
				if clean != "" && !seen[strings.ToLower(clean)] {
					seen[strings.ToLower(clean)] = true
					updated = append(updated, clean)
				}
			}
		}

		cfg.SelectedIntlModels = updated
		if err := config.Save(cfg); err != nil {
			writeErr(w, http.StatusInternalServerError, "保存配置失败："+err.Error())
			return
		}

		// 每次选定或取消后，立即触发 syncInto()，实时同步到 models.json
		added, note, syncErr := s.syncInto()
		errMsg := ""
		if syncErr != nil {
			errMsg = syncErr.Error()
		}

		writeJSON(w, map[string]any{
			"ok":       true,
			"selected": cfg.SelectedIntlModels,
			"added":    added,
			"note":     note,
			"syncErr":  errMsg,
		})
	default:
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET 或 POST")
	}
}

// handleCNModelSelection 获取或更新自选的国内专属模型注入列表（反向注入国际版客户端）。
func (s *Server) handleCNModelSelection(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		cfg, err := config.Load()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, map[string]any{
			"selected": cfg.SelectedCNModels,
			"curated":  config.DefaultCuratedCNModels,
		})
	case http.MethodPost:
		var req struct {
			Selected []string `json:"selected"`
			Model    string   `json:"model"`
			Action   string   `json:"action"` // "toggle", "add", "remove", "reset", "all"
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "请求解析失败："+err.Error())
			return
		}

		cfg, err := config.Load()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}

		var updated []string
		if req.Action == "reset" {
			// 重置为默认精选
			updated = nil
		} else if req.Action == "all" {
			// 一键全选全部可用国内模型
			var allModels []string
			var accounts map[string]*usage.LiveAccount
			if s.liveAccountsFn != nil {
				accounts = s.liveAccountsFn(s.probe())
			} else {
				accounts = usage.LiveAccounts(s.probe())
			}
			if live := accounts[string(variant.CN)]; live != nil && live.OK {
				for _, m := range live.Models {
					if strings.TrimSpace(m.ID) != "" && !custommodels.IsMediaModel(m.ID) {
						allModels = append(allModels, m.ID)
					}
				}
			}
			updated = allModels
		} else if req.Model != "" {
			modelID := strings.TrimSpace(req.Model)
			current := make(map[string]bool)
			// 如果当前尚未特别定制，以默认精选白名单为初始基准
			baseList := cfg.SelectedCNModels
			if len(baseList) == 0 {
				baseList = append([]string(nil), config.DefaultCuratedCNModels...)
			}
			for _, m := range baseList {
				current[strings.ToLower(m)] = true
			}
			targetLower := strings.ToLower(modelID)
			switch req.Action {
			case "remove":
				delete(current, targetLower)
			case "add":
				current[targetLower] = true
			case "toggle", "":
				if current[targetLower] {
					delete(current, targetLower)
				} else {
					current[targetLower] = true
				}
			}
			for _, m := range baseList {
				if current[strings.ToLower(m)] {
					updated = append(updated, m)
					delete(current, strings.ToLower(m))
				}
			}
			if current[targetLower] {
				updated = append(updated, modelID)
			}
		} else {
			// 批量覆盖模式
			seen := make(map[string]bool)
			for _, m := range req.Selected {
				clean := strings.TrimSpace(m)
				if clean != "" && !seen[strings.ToLower(clean)] {
					seen[strings.ToLower(clean)] = true
					updated = append(updated, clean)
				}
			}
		}

		cfg.SelectedCNModels = updated
		if err := config.Save(cfg); err != nil {
			writeErr(w, http.StatusInternalServerError, "保存配置失败："+err.Error())
			return
		}

		added, note, syncErr := s.syncCNIntoIntl()
		errMsg := ""
		if syncErr != nil {
			errMsg = syncErr.Error()
		}

		writeJSON(w, map[string]any{
			"ok":       true,
			"selected": cfg.SelectedCNModels,
			"curated":  config.DefaultCuratedCNModels,
			"added":    added,
			"note":     note,
			"syncErr":  errMsg,
		})
	default:
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET 或 POST")
	}
}

// syncInto 把当前能提供的模型写进国内客户端的清单，返回注入条数与一句
// 给用户看的话。
//
// 来源：用户手动勾选的国际模型 + 其他账号手动勾选的模型 + 自备提供方（BYOK）。
// 不再自动注入国际限免模型：账号池的模型统一走"手动勾选 → 保存注入"，
// 避免国际免费条目与多国际账号条目重复。互相独立，国际侧凭据不可用时
// 仍然要注入账号模型与自备提供方的模型。
func (s *Server) syncInto() (int, string, error) {
	cfg, err := config.Load()
	if err != nil {
		// 设置读不动只影响 BYOK 那部分，不该挡住国际侧的注入。
		s.note(ProxyLogEntry{Level: "bad", Text: "读取设置失败（自备提供方将不注入）：" + compactError(err.Error())})
		cfg = config.Config{}
	}

	selectedSet := make(map[string]bool, len(cfg.SelectedIntlModels))
	for _, id := range cfg.SelectedIntlModels {
		if clean := strings.ToLower(strings.TrimSpace(id)); clean != "" {
			selectedSet[clean] = true
		}
	}

	var intlErr string
	var intl []usage.LiveModel
	var accounts map[string]*usage.LiveAccount
	if s.liveAccountsFn != nil {
		accounts = s.liveAccountsFn(s.probe())
	} else {
		accounts = usage.LiveAccounts(s.probe())
	}
	if live := accounts[string(variant.Intl)]; live != nil && live.OK {
		// 只保留用户明确勾选的国际模型（selectedSet），限免模型不再自动注入。
		for _, m := range live.Models {
			if selectedSet[strings.ToLower(strings.TrimSpace(m.ID))] {
				intl = append(intl, m)
			}
		}
	} else if live != nil && live.Err != "" {
		intlErr = live.Err
	} else {
		intlErr = "国际侧凭据不可用"
	}

	base := "http://" + s.Addr() + "/v1/chat/completions"
	path := filepath.Join(s.probe().DataDir(variant.CN), "models.json")

	// 遵循"限流也不能不注入"原则：全量注入所有可用模型。
	// 即使某个模型刚才偶发频控，也不能剥夺客户端的模型入口；
	// 网关底层已配备 Auto-Failover 多账号故障转移与重试兜底。
	var rateLimitedWarn []string
	for _, m := range intl {
		if q := s.quotaFor(m.ID); q != nil && (q.State == "rate_limited" || q.State == "exhausted") {
			rateLimitedWarn = append(rateLimitedWarn, m.ID)
		}
	}

	accountGroups := s.accountGroupsFromConfig(cfg)
	added, err := custommodels.SyncWithAccounts(path, base, s.token, intl, cfg.Providers, cfg.SelectedIntlModels, accountGroups)
	if err != nil {
		return 0, "", err
	}

	free := 0
	paid := 0
	for _, m := range intl {
		if m.FreeNow {
			free++
		} else if selectedSet[strings.ToLower(m.ID)] {
			paid++
		}
	}
	own := 0
	for _, p := range cfg.Providers {
		own += len(p.Models)
	}
	acctCount := accountSelectedModelCount(accountGroups)

	var detailParts []string
	if free > 0 {
		detailParts = append(detailParts, fmt.Sprintf("国际免费 %d", free))
	}
	if paid > 0 {
		detailParts = append(detailParts, fmt.Sprintf("国际付费 %d", paid))
	}
	if own > 0 {
		detailParts = append(detailParts, fmt.Sprintf("自备提供方 %d", own))
	}
	if acctCount > 0 {
		detailParts = append(detailParts, fmt.Sprintf("账号模型 %d", acctCount))
	}
	detailStr := strings.Join(detailParts, " + ")
	if detailStr == "" {
		detailStr = "0"
	}

	parts := fmt.Sprintf("已注入 %d 个模型（%s）", added, detailStr)
	if intlErr != "" {
		parts += "；国际侧这一轮没注入：" + intlErr
	}
	if len(rateLimitedWarn) > 0 {
		parts += "；注：" + strings.Join(rateLimitedWarn, "、") + " 刚才曾有上游频控，网关已配备自动故障转移守护"
	}
	if added == 0 && own == 0 && acctCount == 0 {
		// 一个模型都没注入：提示去手动勾选或建卡片。
		parts += "。请在「所有账号模型 → 主账号桌面端」手动勾选模型后保存注入；想接自己的 key：侧边栏「提供方」页"
	}
	parts += "。重启国内客户端后在模型选择器里可见"
	return added, parts, nil
}

// SyncCustomModels 是 GUI 启动时的自动同步入口（模型清单会变，每次对齐
// 一遍）。失败只记日志，不该挡住界面。
func (s *Server) SyncCustomModels() (int, error) {
	added, note, err := s.syncInto()
	if err != nil {
		return 0, err
	}
	if note != "" {
		s.note(ProxyLogEntry{Level: "info", Text: note})
	}
	return added, nil
}

// syncCNIntoIntl 把国内版提供的可用模型反向注入国际版客户端的自定义模型清单。
func (s *Server) syncCNIntoIntl() (int, string, error) {
	cfg, err := config.Load()
	if err != nil {
		s.note(ProxyLogEntry{Level: "bad", Text: "读取设置失败（自备提供方将不注入）：" + compactError(err.Error())})
		cfg = config.Config{}
	}

	var cnErr string
	var cnModels []usage.LiveModel
	var accounts map[string]*usage.LiveAccount
	if s.liveAccountsFn != nil {
		accounts = s.liveAccountsFn(s.probe())
	} else {
		accounts = usage.LiveAccounts(s.probe())
	}
	if live := accounts[string(variant.CN)]; live != nil && live.OK {
		cnModels = live.Models
	} else if live != nil && live.Err != "" {
		cnErr = live.Err
	} else {
		cnErr = "国内侧凭据不可用"
	}

	base := "http://" + s.Addr() + "/v1/chat/completions"
	path := filepath.Join(s.probe().DataDir(variant.Intl), "models.json")

	added, err := custommodels.SyncCNIntoIntl(path, base, s.token, cnModels, cfg.Providers, cfg.SelectedCNModels)
	if err != nil {
		return 0, "", err
	}

	selectedSet := make(map[string]bool)
	if len(cfg.SelectedCNModels) == 0 {
		for _, id := range config.DefaultCuratedCNModels {
			selectedSet[strings.ToLower(id)] = true
		}
	} else {
		for _, id := range cfg.SelectedCNModels {
			if clean := strings.ToLower(strings.TrimSpace(id)); clean != "" {
				selectedSet[clean] = true
			}
		}
	}

	validCount := 0
	for _, m := range cnModels {
		if strings.TrimSpace(m.ID) != "" && !custommodels.IsMediaModel(m.ID) && selectedSet[strings.ToLower(m.ID)] {
			validCount++
		}
	}
	own := 0
	for _, p := range cfg.Providers {
		own += len(p.Models)
	}

	modeStr := "自选"
	if len(cfg.SelectedCNModels) == 0 {
		modeStr = "精选"
	}
	parts := fmt.Sprintf("已向国际版注入 %d 个模型（国内%s %d + 自备提供方 %d）", added, modeStr, validCount, own)
	if cnErr != "" {
		parts += "；国内侧这一轮没注入：" + cnErr
	}
	parts += "。重启国际版客户端后在模型选择器里可见"
	return added, parts, nil
}
