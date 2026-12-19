package webui

import (
	"context"
	"errors"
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
// 仅保留状态查询；模拟会话与遥测上报已停用。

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

	note := "按账号查询状态；模拟活跃已停用。"
	if len(views) == 0 {
		note = "账号池里还没有国际版账号，可点「＋ 添加国际账号」加入（不抢占当前主账号）。"
	}
	writeJSON(w, map[string]any{
		"accounts": views,
		"count":    len(views),
		"note":     note,
	})
}

// Compatibility entry for older scheduled jobs: no account lookup, requests or state writes.
func (s *Server) AutoSimulateIntlAccounts(model string) ([]intlActiveResult, error) {
	return nil, errSimulationDisabled
}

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
	if err := decodeMutationBody(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体格式无效")
		return
	}

	selectorCount := 0
	if req.All {
		selectorCount++
	}
	if len(req.Accounts) > 0 {
		selectorCount++
	}
	if strings.TrimSpace(req.ID) != "" {
		selectorCount++
	}
	if selectorCount != 1 {
		writeErr(w, http.StatusBadRequest, "必须且只能指定 all、accounts 或 id 其中之一")
		return
	}
	for _, ref := range req.Accounts {
		if strings.TrimSpace(ref.ID) == "" {
			writeErr(w, http.StatusBadRequest, "缺少国际账号 ID")
			return
		}
		if ref.Side != string(variant.Intl) {
			writeErr(w, http.StatusBadRequest, "国际版模拟活跃仅支持 side=intl")
			return
		}
	}

	writeErr(w, http.StatusForbidden, errSimulationDisabled.Error())
}
