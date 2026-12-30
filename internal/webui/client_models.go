package webui

import (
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
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusInternalServerError)
		writeJSON(w, map[string]any{"ok": false, "added": added, "note": note, "error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"added": added, "note": note})
}

type modelSelectionRequest struct {
	Selected []string `json:"selected"`
	Model    *string  `json:"model"`
	Action   *string  `json:"action"`
}

// Every write has exactly one intended shape. In particular only an explicit
// selected:[] clears the whole selection, not {} or fields silently defaulted
// by the JSON decoder.
func readModelSelectionRequest(w http.ResponseWriter, r *http.Request, allowCNModes bool) (modelSelectionRequest, bool) {
	var req modelSelectionRequest
	if err := decodeAccountMutation(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "模型选择请求格式无效")
		return req, false
	}
	valid := false
	if req.Selected != nil {
		valid = req.Action == nil && req.Model == nil
		for _, model := range req.Selected {
			if strings.TrimSpace(model) == "" {
				valid = false
				break
			}
		}
	} else if req.Action != nil {
		switch *req.Action {
		case "toggle", "add", "remove":
			valid = req.Model != nil && strings.TrimSpace(*req.Model) != ""
		case "reset", "all":
			valid = allowCNModes && req.Model == nil
		}
	}
	if !valid {
		writeErr(w, http.StatusBadRequest, "请仅指定 selected 数组，或明确的模型操作；不要混用字段")
	}
	return req, valid
}

func (r modelSelectionRequest) action() string {
	if r.Action == nil {
		return ""
	}
	return *r.Action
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
		req, ok := readModelSelectionRequest(w, r, false)
		if !ok {
			return
		}

		var updated []string
		if err := s.updateConfig(func(cfg *config.Config) error {
			updated = nil
			if req.Model != nil {
				modelID := strings.TrimSpace(*req.Model)
				current := make(map[string]bool)
				for _, m := range cfg.SelectedIntlModels {
					current[strings.ToLower(m)] = true
				}
				targetLower := strings.ToLower(modelID)
				switch req.action() {
				case "remove":
					delete(current, targetLower)
				case "add":
					current[targetLower] = true
				case "toggle":
					if current[targetLower] {
						delete(current, targetLower)
					} else {
						current[targetLower] = true
					}
				}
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
			return nil
		}); err != nil {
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
			"selected": updated,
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
		req, ok := readModelSelectionRequest(w, r, true)
		if !ok {
			return
		}

		var allModelsPreloaded []string
		if req.action() == "all" {
			var accounts map[string]*usage.LiveAccount
			if s.liveAccountsFn != nil {
				accounts = s.liveAccountsFn(s.probe())
			} else {
				accounts = usage.LiveAccounts(s.probe())
			}
			if live := accounts[string(variant.CN)]; live != nil && live.OK && !live.Stale {
				for _, m := range live.Models {
					if strings.TrimSpace(m.ID) != "" && !custommodels.IsMediaModel(m.ID) {
						allModelsPreloaded = append(allModelsPreloaded, m.ID)
					}
				}
			}
		}

		if req.action() == "all" && len(allModelsPreloaded) == 0 {
			writeErr(w, http.StatusServiceUnavailable, "国内模型清单暂不可用，未改变原勾选")
			return
		}

		var updated []string
		if err := s.updateConfig(func(cfg *config.Config) error {
			updated = nil
			if req.action() == "reset" {
				updated = nil
			} else if req.action() == "all" {
				updated = append([]string(nil), allModelsPreloaded...)
			} else if req.Model != nil {
				updated = []string{}
				modelID := strings.TrimSpace(*req.Model)
				current := make(map[string]bool)
				baseList := cfg.SelectedCNModels
				if baseList == nil {
					baseList = append([]string(nil), config.DefaultCuratedCNModels...)
				}
				for _, m := range baseList {
					current[strings.ToLower(m)] = true
				}
				targetLower := strings.ToLower(modelID)
				switch req.action() {
				case "remove":
					delete(current, targetLower)
				case "add":
					current[targetLower] = true
				case "toggle":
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
				updated = []string{}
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
			return nil
		}); err != nil {
			writeErr(w, http.StatusInternalServerError, "保存配置失败："+err.Error())
			return
		}

		added, note, syncErr := s.syncCNIntoIntl()
		if syncErr != nil {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusInternalServerError)
			writeJSON(w, map[string]any{"ok": false, "saved": true, "selected": updated, "added": added, "note": note, "error": "国内模型勾选已保存，但未同步到国际端：" + syncErr.Error()})
			return
		}
		writeJSON(w, map[string]any{
			"ok": true, "saved": true,
			"selected": updated,
			"curated":  config.DefaultCuratedCNModels,
			"added":    added,
			"note":     note,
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
	cfg, cfgErr := config.Load()
	if cfgErr != nil {
		return 0, "", fmt.Errorf("读取设置失败，未更改模型清单: %w", cfgErr)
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
	if live := accounts[string(variant.Intl)]; live != nil && live.OK && !live.Stale {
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
	var rateLimitedWarn []string
	for _, m := range intl {
		if q := s.quotaFor(m.ID); q != nil && (q.State == "rate_limited" || q.State == "exhausted") {
			rateLimitedWarn = append(rateLimitedWarn, m.ID)
		}
	}

	accountGroups, keepAccount := s.accountGroupsFromConfig(cfg)
	requestedIntl := cfg.SelectedIntlModels
	if intlErr != "" {
		requestedIntl = nil
	}
	keepStale := func(id string) bool {
		if model, ok := strings.CutPrefix(id, custommodels.IDPrefix); ok && intlErr != "" {
			model = strings.ToLower(model)
			return selectedSet[model] || (model == "auto" && selectedSet["auto-free"])
		}
		return keepAccount != nil && keepAccount(id)
	}
	added, err := custommodels.ReconcileSelected(path, base, s.token, intl, cfg.Providers, requestedIntl, accountGroups, keepStale)
	if err != nil {
		return 0, "", err
	}

	own := 0
	for _, p := range cfg.Providers {
		for _, m := range p.Models {
			if strings.TrimSpace(m) != "" {
				own++
			}
		}
	}
	acctCount := accountSelectedModelCount(accountGroups)

	free := 0
	paid := 0
	for _, m := range intl {
		if m.FreeNow {
			free++
		} else if selectedSet[strings.ToLower(m.ID)] {
			paid++
		}
	}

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

	parts := fmt.Sprintf("已同步 %d 个可用模型（%s）", added, detailStr)
	if intlErr != "" && len(selectedSet) > 0 {
		parts += "；国际侧来源暂时不可用，只保留仍勾选的旧条目：" + intlErr
	}
	if len(rateLimitedWarn) > 0 {
		switchNote := "系统会在 429/402 时仅对本次请求自动换号，不改主账号"
		if config.FailoverSwitchActiveOn(cfg) {
			switchNote = "系统会在 429/402 时自动换号并切换主账号（可在设置里关闭自动切换主账号，改为仅本次请求换号）"
		}
		parts += "；注：" + strings.Join(rateLimitedWarn, "、") + " 刚才曾有上游频控；" + switchNote
	}
	if added == 0 && own == 0 && acctCount == 0 && len(selectedSet) == 0 {
		// 用户确实清空了全部勾选：明确提示。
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
		return 0, "", fmt.Errorf("读取设置失败，未同步模型: %w", err)
	}

	var cnErr string
	var cnModels []usage.LiveModel
	var accounts map[string]*usage.LiveAccount
	if s.liveAccountsFn != nil {
		accounts = s.liveAccountsFn(s.probe())
	} else {
		accounts = usage.LiveAccounts(s.probe())
	}
	if live := accounts[string(variant.CN)]; live != nil && live.OK && !live.Stale {
		cnModels = live.Models
	} else if live != nil && live.Err != "" {
		cnErr = live.Err
	} else {
		cnErr = "国内侧凭据不可用"
	}

	base := "http://" + s.Addr() + "/v1/chat/completions"
	path := filepath.Join(s.probe().DataDir(variant.Intl), "models.json")

	added, err := custommodels.ReconcileCNAndProviders(path, base, s.token, cnModels, cfg.Providers, cfg.SelectedCNModels, cnErr != "")
	if err != nil {
		return 0, "", err
	}

	selectedSet := make(map[string]bool)
	if cfg.SelectedCNModels == nil {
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
	if cfg.SelectedCNModels == nil {
		modeStr = "精选"
	}
	parts := fmt.Sprintf("已向国际版注入 %d 个模型（国内%s %d + 自备提供方 %d）", added, modeStr, validCount, own)
	if cnErr != "" && len(selectedSet) > 0 {
		parts = fmt.Sprintf("已独立处理自备提供方（当前 %d 个模型），国内元数据暂不可用，仅保留仍勾选的旧国内条目", own)
		return added, parts, fmt.Errorf("%s：%s", parts, cnErr)
	}
	parts += "。重启国际版客户端后在模型选择器里可见"
	return added, parts, nil
}
