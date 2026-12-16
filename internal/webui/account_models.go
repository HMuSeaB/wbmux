package webui

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/custommodels"
	"github.com/HMuSeaB/wbmux/internal/usage"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

// ---------- 所有账号模型 → 国内主账号桌面端 ----------
//
// 思路：账号池里的**每一个账号**（国内主账号、国内备用账号、国际版账号）
// 各自可用的模型，经本机代理路由；用户在前端用复选框挑选后，把条目以
// wbmux-acct-<side>-<accountID>-<modelID> 注入 ~/.workbuddy/models.json，
// 代理按条目 ID 解析账号并从账号保险库取对应 Token 转发（见 openai.go）。

const accountLiveTTL = 5 * time.Minute

type accountLiveEntry struct {
	at  time.Time
	acc usage.LiveAccount
}

// accountModelView 是界面展示一个账号的模型清单与勾选状态。
type accountModelView struct {
	Side            string            `json:"side"`
	ID              string            `json:"id"`
	UID             string            `json:"uid"`
	Nickname        string            `json:"nickname"`
	Active          bool              `json:"active"`
	IsMain          bool              `json:"isMain"`
	HasRefreshToken bool              `json:"hasRefreshToken"`
	OK              bool              `json:"ok"`
	Err             string            `json:"err,omitempty"`
	Note            string            `json:"note,omitempty"`
	Models          []usage.LiveModel `json:"models,omitempty"`
	Selected        []string          `json:"selected,omitempty"`
}

// nonEmpty 返回第一个非空字符串（日志/展示名的兜底）。
func nonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func accountCacheKey(side variant.ID, id string) string {
	return string(side) + ":" + id
}

// accountLive 取指定账号的实时模型清单，带内存缓存与过期回退。
//
// force=true 忽略 TTL 主动刷新；网络失败但存在旧缓存时沿用旧缓存并在 Err
// 里说明（避免界面空白，也避免同步注入时把已有条目误删）。
func (s *Server) accountLive(side variant.ID, acc credential.Account, force bool) (*usage.LiveAccount, error) {
	key := accountCacheKey(side, acc.ID)
	s.accountLiveMu.Lock()
	if s.accountLiveCache == nil {
		s.accountLiveCache = make(map[string]accountLiveEntry)
	}
	entry, cached := s.accountLiveCache[key]
	s.accountLiveMu.Unlock()

	if cached && !force && time.Since(entry.at) < accountLiveTTL {
		cp := entry.acc
		return &cp, nil
	}

	live, err := s.fetchAccountLive(side, acc, force)
	if err != nil {
		if cached {
			cp := entry.acc
			cp.Err = "刷新失败，沿用上次缓存：" + err.Error()
			return &cp, nil
		}
		return live, err
	}
	if live != nil && live.OK {
		s.accountLiveMu.Lock()
		s.accountLiveCache[key] = accountLiveEntry{at: time.Now(), acc: *live}
		s.accountLiveMu.Unlock()
	}
	return live, nil
}

// fetchAccountLive 是 usage.FetchAccountLive 的可替换接缝（测试注入）。
func (s *Server) fetchAccountLive(side variant.ID, acc credential.Account, force bool) (*usage.LiveAccount, error) {
	if s.accountLiveFn != nil {
		return s.accountLiveFn(side, acc, force)
	}
	return usage.FetchAccountLive(side, credential.CredentialOfAccount(acc))
}

// clearAccountLiveCache 清理账号模型缓存；id 为空时清理该侧全部，side 为空时全清。
func (s *Server) clearAccountLiveCache(side variant.ID, id string) {
	s.accountLiveMu.Lock()
	defer s.accountLiveMu.Unlock()
	if s.accountLiveCache == nil {
		return
	}
	if side == "" && id == "" {
		s.accountLiveCache = make(map[string]accountLiveEntry)
		return
	}
	prefix := string(side) + ":"
	if id != "" {
		delete(s.accountLiveCache, prefix+id)
		return
	}
	for k := range s.accountLiveCache {
		if strings.HasPrefix(k, prefix) {
			delete(s.accountLiveCache, k)
		}
	}
}

// cleanModelList 去空白、去重并保持顺序。
func cleanModelList(list []string) []string {
	var out []string
	seen := make(map[string]bool, len(list))
	for _, raw := range list {
		clean := strings.TrimSpace(raw)
		if clean == "" {
			continue
		}
		lower := strings.ToLower(clean)
		if seen[lower] {
			continue
		}
		seen[lower] = true
		out = append(out, clean)
	}
	return out
}

// syntheticAccountModel 在拿不到账号实时模型清单时，用勾选的模型 ID 兜底
// 构造一份最小能力集（同时也避免“本轮无来源”触发整份清单不写）。
func syntheticAccountModel(id string) usage.LiveModel {
	return usage.LiveModel{
		ID:        id,
		Name:      id,
		Tools:     true,
		Images:    true,
		Ctx:       200000,
		MaxOutput: 64000,
	}
}

// accountSelectedModelCount 统计这些分组最终会被注入多少条模型条目。
func accountSelectedModelCount(groups []custommodels.AccountModelGroup) int {
	total := 0
	for _, g := range groups {
		if len(g.Selected) == 0 || len(g.Models) == 0 {
			continue
		}
		chosen := make(map[string]bool, len(g.Selected))
		for _, mid := range g.Selected {
			if clean := strings.ToLower(strings.TrimSpace(mid)); clean != "" {
				chosen[clean] = true
			}
		}
		for _, m := range g.Models {
			if chosen[strings.ToLower(strings.TrimSpace(m.ID))] {
				total++
			}
		}
	}
	return total
}

// accountGroupsFromConfig 把配置里勾选的账号模型组装成注入组。
// 所有账号（含当前主账号与另一侧账号）都可注入到国内主账号桌面端。
func (s *Server) accountGroupsFromConfig(cfg config.Config) []custommodels.AccountModelGroup {
	if len(cfg.AccountModelSelections) == 0 {
		return nil
	}
	p := s.probe()
	lists := map[variant.ID][]credential.Account{}
	for _, side := range []variant.ID{variant.CN, variant.Intl} {
		list, err := credential.ListAccounts(p, side)
		if err == nil {
			lists[side] = list
		}
	}

	var groups []custommodels.AccountModelGroup
	for _, side := range []variant.ID{variant.CN, variant.Intl} {
		for _, acc := range lists[side] {
			key := accountCacheKey(side, acc.ID)
			selected := cleanModelList(cfg.AccountModelSelections[key])
			if len(selected) == 0 {
				continue
			}
			var models []usage.LiveModel
			live, err := s.accountLive(side, acc, false)
			if err == nil && live != nil && live.OK && len(live.Models) > 0 {
				for _, m := range live.Models {
					if strings.TrimSpace(m.ID) == "" || custommodels.IsMediaModel(m.ID) {
						continue
					}
					models = append(models, m)
				}
			}
			if len(models) == 0 {
				models = make([]usage.LiveModel, 0, len(selected))
				for _, mid := range selected {
					if custommodels.IsMediaModel(mid) {
						continue
					}
					models = append(models, syntheticAccountModel(mid))
				}
			}
			name := strings.TrimSpace(acc.Nickname)
			if name == "" {
				name = strings.TrimSpace(acc.UID)
			}
			if name == "" {
				name = acc.ID
			}
			groups = append(groups, custommodels.AccountModelGroup{
				Side:        string(side),
				AccountID:   acc.ID,
				AccountName: name,
				Models:      models,
				Selected:    selected,
			})
		}
	}
	return groups
}

// handleAccountModels 返回账号池每个账号的可用模型与勾选状态。
// GET /api/accounts/models?refresh=1 强制刷新实时清单（否则 5 分钟缓存）。
func (s *Server) handleAccountModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET")
		return
	}
	force := r.URL.Query().Get("refresh") == "1"
	cfg, err := config.Load()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	p := s.probe()
	views := make([]accountModelView, 0, 8)
	for _, side := range []variant.ID{variant.CN, variant.Intl} {
		accounts, err := credential.ListAccounts(p, side)
		if err != nil {
			continue
		}
		for _, acc := range accounts {
			key := accountCacheKey(side, acc.ID)
			v := accountModelView{
				Side:            string(side),
				ID:              acc.ID,
				UID:             acc.UID,
				Nickname:        acc.Nickname,
				Active:          acc.Active,
				IsMain:          acc.Active,
				HasRefreshToken: strings.TrimSpace(acc.RefreshToken) != "",
				Selected:        cleanModelList(cfg.AccountModelSelections[key]),
			}
			live, lerr := s.accountLive(side, acc, force)
			// 主账号若通过账号库拉取失败，回退到 usage 的实时快照（同一账号已拿到过）。
			if (lerr != nil || live == nil || !live.OK) && acc.Active {
				if cached := usage.LiveAccountsCached()[string(side)]; cached != nil && cached.OK {
					cp := *cached
					live = &cp
					lerr = nil
				}
			}
			if lerr != nil {
				v.Err = lerr.Error()
				views = append(views, v)
				continue
			}
			if acc.Active {
				v.Note = "当前主账号（也可勾选注入，模型会以带账号昵称的条目写入桌面端）"
			}
			if live != nil {
				v.OK = live.OK
				v.Err = live.Err
				for _, m := range live.Models {
					if custommodels.IsMediaModel(m.ID) {
						continue
					}
					v.Models = append(v.Models, m)
				}
				if live.Nickname != "" {
					v.Nickname = live.Nickname
				}
				if live.UID != "" {
					v.UID = live.UID
				}
			}
			views = append(views, v)
		}
	}
	writeJSON(w, map[string]any{
		"accounts": views,
		"note":     "勾选任意账号的模型后点击「保存勾选并注入」，即可在当前主账号桌面端模型选择器中使用（重启客户端生效）。",
	})
}

// applyModelSelection 按 toggle/add/remove 或批量覆盖规则算出新的勾选列表。
func applyModelSelection(cur []string, model, action string, batch []string) []string {
	modelID := strings.TrimSpace(model)
	if modelID == "" {
		return cleanModelList(batch)
	}
	set := make(map[string]bool, len(cur)+1)
	for _, m := range cur {
		if clean := strings.TrimSpace(m); clean != "" {
			set[strings.ToLower(clean)] = true
		}
	}
	targetLower := strings.ToLower(modelID)
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "remove":
		delete(set, targetLower)
	case "add":
		set[targetLower] = true
	case "toggle", "":
		if set[targetLower] {
			delete(set, targetLower)
		} else {
			set[targetLower] = true
		}
	}
	var out []string
	seen := make(map[string]bool)
	for _, m := range cur {
		lower := strings.ToLower(strings.TrimSpace(m))
		if lower != "" && set[lower] && !seen[lower] {
			seen[lower] = true
			out = append(out, m)
		}
	}
	if set[targetLower] && !seen[targetLower] {
		out = append(out, modelID)
	}
	return out
}

// handleAccountModelSelection 保存某账号的勾选模型并立即同步注入主账号桌面端。
// POST /api/accounts/model-selection {side,id,selected} 或 {side,id,model,action}
func (s *Server) handleAccountModelSelection(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	var req struct {
		Side     string   `json:"side"`
		ID       string   `json:"id"`
		Selected []string `json:"selected"`
		Model    string   `json:"model"`
		Action   string   `json:"action"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体无法解析")
		return
	}
	side := variant.ID(strings.ToLower(strings.TrimSpace(req.Side)))
	if side != variant.CN && side != variant.Intl {
		writeErr(w, http.StatusBadRequest, "side 必须是 cn 或 intl")
		return
	}
	id := strings.TrimSpace(req.ID)
	if id == "" {
		writeErr(w, http.StatusBadRequest, "账号 ID 不能为空")
		return
	}
	acc, err := credential.FindAccount(s.probe(), side, id)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	key := accountCacheKey(side, acc.ID)
	var updated []string
	if err := s.updateConfig(func(cfg *config.Config) error {
		cur := cleanModelList(cfg.AccountModelSelections[key])
		updated = applyModelSelection(cur, req.Model, req.Action, req.Selected)
		if len(updated) == 0 {
			delete(cfg.AccountModelSelections, key)
		} else {
			if cfg.AccountModelSelections == nil {
				cfg.AccountModelSelections = make(map[string][]string)
			}
			cfg.AccountModelSelections[key] = updated
		}
		return nil
	}); err != nil {
		writeErr(w, http.StatusInternalServerError, "保存配置失败："+err.Error())
		return
	}

	added, note, syncErr := s.syncInto()
	// 取消最后一个账号的全部勾选时，若本轮已无其他来源，syncInto 按“无来源不写盘”会跳过；
	// 这里定向清理旧 wbmux-acct- 条目，避免客户端残留已取消的模型。
	if len(updated) == 0 && syncErr == nil {
		s.cleanupAccountEntriesIfNoSelection()
	}
	errMsg := ""
	if syncErr != nil {
		errMsg = syncErr.Error()
	}
	writeJSON(w, map[string]any{
		"ok":       true,
		"key":      key,
		"selected": updated,
		"added":    added,
		"note":     note,
		"syncErr":  errMsg,
	})
}

// cleanupAccountEntriesIfNoSelection 在配置里已经没有任何账号勾选时，定向清理
// models.json 里旧的 wbmux-acct- 条目（syncInto 在“本轮无来源不写盘”时会跳过，
// 不清理就会残留已取消的模型）。必须确认配置里已无任何账号勾选，否则会误删
// 其他账号已注入的条目。
func (s *Server) cleanupAccountEntriesIfNoSelection() {
	cfgNow, err := config.Load()
	if err != nil || len(cfgNow.AccountModelSelections) != 0 {
		return
	}
	path := filepath.Join(s.probe().DataDir(variant.CN), "models.json")
	_, _ = custommodels.RemoveAccountEntries(path)
}

// sideDisplayName 返回界面/日志用的侧别名称。
func sideDisplayName(side variant.ID) string {
	if side == variant.CN {
		return "国内版"
	}
	return "国际版"
}

// accountFreeInjectView 是一键注入免费模型时单个账号的处理结果。
type accountFreeInjectView struct {
	Side     string   `json:"side"`
	ID       string   `json:"id"`
	Nickname string   `json:"nickname,omitempty"`
	OK       bool     `json:"ok"`
	Err      string   `json:"err,omitempty"`
	Free     []string `json:"free,omitempty"`
	Selected []string `json:"selected,omitempty"`
}

// freeTextModelIDs 从实时模型清单里挑出当前限免、非媒体、未锁档位的文本模型。
func freeTextModelIDs(models []usage.LiveModel) []string {
	var out []string
	for _, m := range models {
		id := strings.TrimSpace(m.ID)
		if id == "" || !m.FreeNow || m.Locked || custommodels.IsMediaModel(id) {
			continue
		}
		out = append(out, id)
	}
	return cleanModelList(out)
}

// selectFreeModelsForSide 读取指定侧所有账号的实时模型，把各自当前限免的
// 文本模型写进配置勾选：读取成功的账号以“当前限免清单”整体替换原有勾选
// （避免活动下线后旧的免费模型残留成计费模型）；读取失败的账号保留原勾选。
// 返回每个账号的处理结果以及本轮是否有账号勾选被更新。
func (s *Server) selectFreeModelsForSide(side variant.ID, refresh bool) ([]accountFreeInjectView, bool, error) {
	accounts, err := credential.ListAccounts(s.probe(), side)
	if err != nil {
		return nil, false, err
	}
	views := make([]accountFreeInjectView, 0, len(accounts))
	updates := make(map[string][]string, len(accounts))
	for _, acc := range accounts {
		v := accountFreeInjectView{
			Side:     string(side),
			ID:       acc.ID,
			Nickname: nonEmpty(acc.Nickname, acc.UID, acc.ID),
		}
		live, lerr := s.accountLive(side, acc, refresh)
		if lerr != nil || live == nil || !live.OK {
			msg := "凭据不可用或网络异常"
			if lerr != nil {
				msg = lerr.Error()
			} else if live != nil && strings.TrimSpace(live.Err) != "" {
				msg = live.Err
			}
			v.Err = msg
			views = append(views, v)
			continue
		}
		free := freeTextModelIDs(live.Models)
		v.OK = true
		v.Free = free
		v.Selected = free
		updates[accountCacheKey(side, acc.ID)] = free
		views = append(views, v)
	}
	if len(updates) == 0 {
		return views, false, nil
	}
	if err := s.updateConfig(func(cfg *config.Config) error {
		for key, sel := range updates {
			if len(sel) == 0 {
				delete(cfg.AccountModelSelections, key)
				continue
			}
			if cfg.AccountModelSelections == nil {
				cfg.AccountModelSelections = make(map[string][]string)
			}
			cfg.AccountModelSelections[key] = sel
		}
		return nil
	}); err != nil {
		return views, false, err
	}
	return views, true, nil
}

// handleAccountModelInjectFree 一键把某一侧（默认国际版）所有账号当前限免的
// 文本模型勾选并注入国内主账号桌面端。
// POST /api/accounts/inject-free-models，body 可空或 {"side":"intl","refresh":true}。
func (s *Server) handleAccountModelInjectFree(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	var req struct {
		Side    string `json:"side"`
		Refresh bool   `json:"refresh"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil && err != io.EOF {
		writeErr(w, http.StatusBadRequest, "请求体无法解析")
		return
	}
	side := variant.ID(strings.ToLower(strings.TrimSpace(req.Side)))
	if side == "" {
		side = variant.Intl
	}
	if side != variant.CN && side != variant.Intl {
		writeErr(w, http.StatusBadRequest, "side 必须是 cn 或 intl")
		return
	}
	views, changed, err := s.selectFreeModelsForSide(side, req.Refresh)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	okCount, failed, freeCount := 0, 0, 0
	for _, v := range views {
		if v.OK {
			okCount++
			freeCount += len(v.Free)
		} else {
			failed++
		}
	}
	added := 0
	syncNote := ""
	syncErrMsg := ""
	if changed {
		var syncErr error
		added, syncNote, syncErr = s.syncInto()
		if syncErr != nil {
			syncErrMsg = syncErr.Error()
		} else {
			s.cleanupAccountEntriesIfNoSelection()
		}
	}
	var summary string
	switch {
	case len(views) == 0:
		summary = fmt.Sprintf("账号池里还没有%s账号，请先添加账号", sideDisplayName(side))
	default:
		summary = fmt.Sprintf("已为%s %d 个账号勾选 %d 个限免模型并注入国内主账号桌面端（重启客户端生效）",
			sideDisplayName(side), okCount, freeCount)
	}
	if failed > 0 {
		summary += fmt.Sprintf("；%d 个账号读取失败，保留原勾选", failed)
	}
	if syncErrMsg != "" {
		summary += "；同步失败：" + syncErrMsg
	}
	s.logf("一键注入免费模型（%s）：%s", sideDisplayName(side), summary)
	writeJSON(w, map[string]any{
		"ok":        true,
		"side":      string(side),
		"accounts":  views,
		"freeCount": freeCount,
		"added":     added,
		"note":      summary,
		"syncNote":  syncNote,
		"syncErr":   syncErrMsg,
	})
}
