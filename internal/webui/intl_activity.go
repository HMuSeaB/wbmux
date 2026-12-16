package webui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/growth"
	"github.com/HMuSeaB/wbmux/internal/usage"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

// ---------- 国际版每日活跃打卡（多账号） ----------
//
// 国际版没有静态签到接口，而是通过“每日一次有效桌面会话”核算活跃度：次日
// 官方跑批发放 +30 积分，并累计连续活跃天数（阶梯兑换 50~150 积分）。
// 这里把原先只针对“当前活跃国际账号”的查询/模拟/连续天数能力扩展到账号池里
// 的每一个国际版账号：各自读自己的凭据、各自模拟、各自记录今日是否已完成。

// intlActivityAccountView 是界面展示一个国际版账号的活跃打卡状态。
type intlActivityAccountView struct {
	Side            string               `json:"side"`
	ID              string               `json:"id"`
	UID             string               `json:"uid"`
	Nickname        string               `json:"nickname"`
	Active          bool                 `json:"active"`
	IsMain          bool                 `json:"isMain"`
	HasRefreshToken bool                 `json:"hasRefreshToken"`
	OK              bool                 `json:"ok"`
	Err             string               `json:"err,omitempty"`
	Streak          *growth.StreakStatus `json:"streak,omitempty"`
	SimulatedToday  bool                 `json:"simulatedToday"`
	LastSimDay      string               `json:"lastSimDay,omitempty"`
}

// intlActiveResult 是单个国际账号执行“模拟今日活跃”的结果。
type intlActiveResult struct {
	Side           string `json:"side"`
	ID             string `json:"id"`
	UID            string `json:"uid,omitempty"`
	Nickname       string `json:"nickname,omitempty"`
	OK             bool   `json:"ok"`
	Err            string `json:"err,omitempty"`
	Skipped        string `json:"skipped,omitempty"` // "already" 表示今日已完成
	Model          string `json:"model,omitempty"`
	DurationMs     int64  `json:"durationMs,omitempty"`
	TTFTMs         int64  `json:"ttftMs,omitempty"`
	Reply          string `json:"reply,omitempty"`
	ReportNote     string `json:"reportNote,omitempty"`
	CreditNote     string `json:"creditNote,omitempty"`
	SimulatedToday bool   `json:"simulatedToday"`
	LastSimDay     string `json:"lastSimDay,omitempty"`
}

// intlAccountCredential 取指定国际账号的凭据，快到期时先用 RefreshToken 无感刷新。
func (s *Server) intlAccountCredential(ctx context.Context, acc credential.Account) (credential.Account, error) {
	fresh, _, err := credential.EnsureFreshAccount(ctx, probeHTTPClient(), s.probe(), variant.Intl, acc.ID, 5*time.Minute)
	if err != nil {
		return acc, err
	}
	if strings.TrimSpace(fresh.Token) == "" {
		return fresh, errors.New("账号 Token 为空")
	}
	return fresh, nil
}

// fetchIntlAccountStreak 查询某个国际账号的连续活跃打卡状态。
func (s *Server) fetchIntlAccountStreak(ctx context.Context, acc credential.Account) (*growth.StreakStatus, error) {
	fresh, err := s.intlAccountCredential(ctx, acc)
	if err != nil {
		return nil, err
	}
	client := growth.NewClient(s.upstreamBase())
	return client.FetchStreak(credential.CredentialOfAccount(fresh))
}

// handleIntlActivityAccounts 返回账号池里每个国际版账号的连续活跃状态与
// 今日是否已模拟，并附带当前主账号兼容信息。
// GET /api/growth/intl/accounts
func (s *Server) handleIntlActivityAccounts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 GET")
		return
	}
	p := s.probe()
	accounts, err := credential.ListAccounts(p, variant.Intl)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取国际版账号池失败："+err.Error())
		return
	}
	today := time.Now().Format("2006-01-02")
	days := usage.IntlSimAccountDays()
	views := make([]intlActivityAccountView, len(accounts))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i, acc := range accounts {
		wg.Add(1)
		go func(i int, acc credential.Account) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			v := intlActivityAccountView{
				Side:            string(variant.Intl),
				ID:              acc.ID,
				UID:             acc.UID,
				Nickname:        nonEmpty(acc.Nickname, acc.UID, acc.ID),
				Active:          acc.Active,
				IsMain:          acc.Active,
				HasRefreshToken: strings.TrimSpace(acc.RefreshToken) != "",
				LastSimDay:      strings.TrimSpace(days[acc.ID]),
			}
			v.SimulatedToday = v.LastSimDay == today
			streak, serr := s.fetchIntlAccountStreak(r.Context(), acc)
			if serr != nil {
				v.Err = serr.Error()
			} else {
				v.OK = true
				v.Streak = streak
			}
			views[i] = v
		}(i, acc)
	}
	wg.Wait()
	// 当前主账号排最前，其余保持账号池顺序。
	sort.SliceStable(views, func(i, j int) bool { return views[i].IsMain && !views[j].IsMain })

	note := "每个国际版账号使用自己的凭据独立查询/模拟；自动任务会在每日 8:00 后为未完成的账号各模拟一次。"
	if len(views) == 0 {
		note = "账号池里还没有国际版账号，可点「＋ 添加国际账号」加入（不抢占当前主账号）。"
	}
	writeJSON(w, map[string]any{
		"accounts": views,
		"count":    len(views),
		"note":     note,
	})
}

// simulateIntlAccount 为单个国际账号跑一次“今日活跃”模拟对话。
func (s *Server) simulateIntlAccount(ctx context.Context, acc credential.Account, model string) intlActiveResult {
	res := intlActiveResult{
		Side:     string(variant.Intl),
		ID:       acc.ID,
		UID:      acc.UID,
		Nickname: nonEmpty(acc.Nickname, acc.UID, acc.ID),
	}
	fresh, err := s.intlAccountCredential(ctx, acc)
	if err != nil {
		res.Err = err.Error()
		return res
	}

	// 候选模型：优先用户指定，其次该账号自己的限免模型（FreeNow / 0 积分），
	// 跳过图像视频和锁档位模型；剩下的兜底梯队由 growth 客户端补充。
	var candidates []string
	if m := strings.TrimSpace(model); m != "" {
		candidates = append(candidates, m)
	}
	if live, lerr := s.accountLive(variant.Intl, fresh, false); lerr == nil && live != nil && live.OK {
		for _, m := range live.Models {
			id := strings.TrimSpace(m.ID)
			if id == "" || m.Locked || !(m.FreeNow || m.Rate == 0) {
				continue
			}
			low := strings.ToLower(id)
			if strings.Contains(low, "image") || strings.Contains(low, "video") {
				continue
			}
			candidates = append(candidates, id)
		}
	}

	client := growth.NewClient(s.upstreamBase())
	sim, err := client.SimulateIntlActive(credential.CredentialOfAccount(fresh), candidates...)
	if err != nil {
		res.Err = err.Error()
		return res
	}
	today := time.Now().Format("2006-01-02")
	res.OK = true
	res.Model = sim.Model
	res.DurationMs = sim.DurationMs
	res.TTFTMs = sim.TTFTMs
	res.Reply = sim.Reply
	res.ReportNote = sim.ReportMessage
	res.CreditNote = sim.NextDayRewardNote
	res.SimulatedToday = true
	res.LastSimDay = today

	usage.MarkIntlSimAccountDay(acc.ID, today)
	usage.InvalidateLiveCache(variant.Intl)
	if acc.Active {
		// 兼容旧的单账号状态与结果回显。
		usage.MarkIntlSimDay(today)
		usage.SaveIntlSimRecord(usage.IntlSimRecord{
			At:         time.Now().Format("2006-01-02 15:04:05"),
			Model:      sim.Model,
			DurationMs: sim.DurationMs,
			TTFTMs:     sim.TTFTMs,
			Reply:      sim.Reply,
			ReportNote: sim.ReportMessage,
			CreditNote: sim.NextDayRewardNote,
		})
	}
	s.note(ProxyLogEntry{
		Level: "info",
		Model: sim.Model,
		Text: fmt.Sprintf("国际账号「%s」模拟活跃完成 (模型: %s, 耗时 %dms, 首字 %dms) · 次日跑批自动发放 +30 积分",
			res.Nickname, sim.Model, sim.DurationMs, sim.TTFTMs),
	})
	return res
}

// simulateIntlAccounts 并发为多个国际账号执行模拟活跃（并发上限 3，避免
// 同一出口瞬间打爆上游）。skipAlready=true 时，今日已完成的账号直接跳过。
func (s *Server) simulateIntlAccounts(ctx context.Context, accounts []credential.Account, model string, skipAlready bool) []intlActiveResult {
	today := time.Now().Format("2006-01-02")
	out := make([]intlActiveResult, len(accounts))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 3)
	for i, acc := range accounts {
		wg.Add(1)
		go func(i int, acc credential.Account) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			name := nonEmpty(acc.Nickname, acc.UID, acc.ID)
			if skipAlready && usage.IntlSimAccountDay(acc.ID) == today {
				out[i] = intlActiveResult{
					Side:           string(variant.Intl),
					ID:             acc.ID,
					UID:            acc.UID,
					Nickname:       name,
					OK:             true,
					Skipped:        "already",
					SimulatedToday: true,
					LastSimDay:     today,
				}
				return
			}
			out[i] = s.simulateIntlAccount(ctx, acc, model)
		}(i, acc)
	}
	wg.Wait()
	return out
}

// AutoSimulateIntlAccounts 为账号池里所有国际版账号执行一次“今日模拟活跃”，
// 今日已完成的账号跳过。定时任务与界面“全部模拟”共用这份逻辑。
func (s *Server) AutoSimulateIntlAccounts(model string) ([]intlActiveResult, error) {
	accounts, err := credential.ListAccounts(s.probe(), variant.Intl)
	if err != nil {
		return nil, err
	}
	if len(accounts) == 0 {
		return nil, ErrNoIntlCred
	}
	return s.simulateIntlAccounts(context.Background(), accounts, model, true), nil
}

// summarizeIntlActiveResults 汇总逐账号模拟结果，供界面与日志使用。
func summarizeIntlActiveResults(results []intlActiveResult) (ok, skipped, failed int, note string) {
	for _, r := range results {
		switch {
		case r.Skipped != "":
			skipped++
		case r.OK:
			ok++
		default:
			failed++
		}
	}
	note = fmt.Sprintf("国际版模拟活跃：成功 %d 个，跳过（今日已完成）%d 个，失败 %d 个", ok, skipped, failed)
	if failed > 0 {
		var errs []string
		for _, r := range results {
			if !r.OK && r.Skipped == "" {
				errs = append(errs, fmt.Sprintf("%s：%s", r.Nickname, r.Err))
				if len(errs) >= 3 {
					break
				}
			}
		}
		if len(errs) > 0 {
			note += "（" + strings.Join(errs, "；") + "）"
		}
	}
	if ok == 0 && skipped > 0 && failed == 0 {
		note = fmt.Sprintf("所有国际账号（%d 个）今日均已完成模拟活跃，无需重复执行", skipped)
	}
	return ok, skipped, failed, note
}

// handleIntlActivitySimulate 为选中的国际账号或全部国际账号模拟今日活跃。
// POST /api/growth/intl/accounts/simulate-active
// body: {"accounts":[{"side":"intl","id":"..."}]} 或 {"all":true} 或 {"id":"..."}
func (s *Server) handleIntlActivitySimulate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	var req struct {
		All      bool   `json:"all"`
		ID       string `json:"id"`
		Model    string `json:"model"`
		Accounts []struct {
			Side string `json:"side"`
			ID   string `json:"id"`
		} `json:"accounts"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&req); err != nil && err != io.EOF {
			writeErr(w, http.StatusBadRequest, "请求体无法解析")
			return
		}
	}

	p := s.probe()
	allAccounts, err := credential.ListAccounts(p, variant.Intl)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取国际版账号池失败："+err.Error())
		return
	}
	if len(allAccounts) == 0 {
		writeErr(w, http.StatusNotFound, "账号池里还没有国际版账号，请先添加国际账号")
		return
	}
	byID := make(map[string]credential.Account, len(allAccounts))
	for _, acc := range allAccounts {
		byID[acc.ID] = acc
		byID[acc.UID] = acc
	}

	var jobs []credential.Account
	skipAlready := false
	switch {
	case req.All:
		jobs = allAccounts
		skipAlready = true
	case len(req.Accounts) > 0:
		seen := make(map[string]bool)
		for _, ref := range req.Accounts {
			id := strings.TrimSpace(ref.ID)
			if id == "" || seen[id] {
				continue
			}
			if side := strings.ToLower(strings.TrimSpace(ref.Side)); side != "" && side != string(variant.Intl) {
				continue
			}
			acc, ok := byID[id]
			if !ok {
				writeErr(w, http.StatusBadRequest, "找不到国际账号："+id)
				return
			}
			seen[acc.ID] = true
			jobs = append(jobs, acc)
		}
	case strings.TrimSpace(req.ID) != "":
		acc, ok := byID[strings.TrimSpace(req.ID)]
		if !ok {
			writeErr(w, http.StatusBadRequest, "找不到国际账号："+strings.TrimSpace(req.ID))
			return
		}
		jobs = []credential.Account{acc}
	default:
		// 兼容旧调用：不带账号参数时只处理当前主账号（优先 Active，否则第一个）。
		for _, acc := range allAccounts {
			if acc.Active {
				jobs = []credential.Account{acc}
				break
			}
		}
		if len(jobs) == 0 {
			jobs = allAccounts[:1]
		}
	}
	if len(jobs) == 0 {
		writeErr(w, http.StatusBadRequest, "没有可模拟的国际账号")
		return
	}

	results := s.simulateIntlAccounts(r.Context(), jobs, req.Model, skipAlready)
	ok, skipped, failed, note := summarizeIntlActiveResults(results)
	if ok > 0 {
		s.logf("国际版多账号模拟活跃：%s", note)
	}
	writeJSON(w, map[string]any{
		"ok":      true,
		"results": results,
		"success": ok,
		"skipped": skipped,
		"failed":  failed,
		"note":    note,
	})
}
