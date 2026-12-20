package webui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/usage"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

func TestIntlActivityAccountsMultiAccount(t *testing.T) {
	env := newTestEnv(t, Options{})
	srv := env.srv
	p := srv.probe()

	exp := time.Now().Add(72 * time.Hour).UnixMilli()
	saveTestAccount(t, p, variant.Intl, credential.Account{
		ID: "acc_intl_a", UID: "uid-a", Nickname: "国际A", Token: "tok-a",
		Domain: "www.workbuddy.ai", ExpiresAt: exp, RefreshToken: "ref-a",
	}, true)
	saveTestAccount(t, p, variant.Intl, credential.Account{
		ID: "acc_intl_b", UID: "uid-b", Nickname: "国际B", Token: "tok-b",
		Domain: "www.workbuddy.ai", ExpiresAt: exp,
	}, false)
	saveTestAccount(t, p, variant.Intl, credential.Account{
		ID: "acc_intl_bad", UID: "uid-bad", Nickname: "国际坏号", Token: "tok-bad",
		Domain: "www.workbuddy.ai", ExpiresAt: exp,
	}, false)

	var mu sync.Mutex
	streakTokens := map[string]bool{}
	chatTokens := map[string]int{}
	reportCount := 0
	redeemTokens := map[string]bool{}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		token := strings.TrimPrefix(auth, "Bearer ")
		switch r.URL.Path {
		case "/activity/growth/streak":
			if token == "tok-bad" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			mu.Lock()
			streakTokens[token] = true
			mu.Unlock()
			days := 5
			if token == "tok-b" {
				days = 9
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"msg":  "ok",
				"data": map[string]any{
					"streak": map[string]any{
						"days":                days,
						"month_total_days":    days + 3,
						"next_tier":           "14d",
						"next_tier_remaining": 14 - days,
					},
					"redemption_status": map[string]any{
						"tier_7d_status":  "claimable",
						"tier_14d_status": "locked",
						"tier_28d_status": "locked",
						"tiers": []map[string]any{
							{"tier": "7d", "days": 7, "credit": 10, "energy": 2, "cards": 1},
							{"tier": "14d", "days": 14, "credit": 50, "energy": 3, "cards": 1},
						},
					},
				},
			})
		case "/v2/chat/completions":
			if token == "tok-bad" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			mu.Lock()
			chatTokens[token]++
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			reply := "模拟对话成功 " + token
			_, _ = fmt.Fprintf(w, "data: {\"id\":\"cmb-test\",\"choices\":[{\"delta\":{\"content\":%q},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n", reply)
		case "/v2/report":
			mu.Lock()
			reportCount++
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"code":0,"msg":"ok"}`))
		case "/activity/growth/redeem":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			redeemTokens[token] = true
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"msg":  "ok",
				"data": map[string]any{"credit_granted": 50},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	srv.upstreamBaseFn = func() string { return ts.URL }
	srv.accountLiveFn = func(side variant.ID, acc credential.Account, force bool) (*usage.LiveAccount, error) {
		return &usage.LiveAccount{OK: true, Models: []usage.LiveModel{
			{ID: "hy4free", Name: "Hy4 Free", FreeNow: true},
			{ID: "paid-one", Name: "Paid", Rate: 2},
		}}, nil
	}

	// 1) 列出全部国际账号：逐个查询连续活跃状态，失败账号如实返回错误。
	res := env.do(t, http.MethodGet, "/api/growth/intl/accounts", "", true)
	if res.code != http.StatusOK {
		t.Fatalf("国际账号活跃列表应 200，得到 %d: %s", res.code, res.body)
	}
	var listed struct {
		Accounts []intlActivityAccountView `json:"accounts"`
		Count    int                       `json:"count"`
	}
	res.decode(t, &listed)
	if listed.Count != 3 || len(listed.Accounts) != 3 {
		t.Fatalf("应列出 3 个国际账号，得到 count=%d len=%d", listed.Count, len(listed.Accounts))
	}
	if listed.Accounts[0].ID != "acc_intl_a" || !listed.Accounts[0].IsMain {
		t.Errorf("主账号应排第一: %+v", listed.Accounts[0])
	}
	if listed.Accounts[0].Streak == nil || listed.Accounts[0].Streak.Days != 5 || listed.Accounts[0].SimulatedToday {
		t.Errorf("账号 A 活跃状态不对: %+v", listed.Accounts[0])
	}
	if listed.Accounts[1].ID != "acc_intl_b" || listed.Accounts[1].Streak == nil || listed.Accounts[1].Streak.Days != 9 {
		t.Errorf("账号 B 活跃状态不对: %+v", listed.Accounts[1])
	}
	if listed.Accounts[2].ID != "acc_intl_bad" || listed.Accounts[2].OK || listed.Accounts[2].Err == "" {
		t.Errorf("坏号应返回错误且不标 ok: %+v", listed.Accounts[2])
	}

	// 2) 手动模拟选中账号 B：成功后才标记今日完成，会话只发一次。
	simRes := env.do(t, http.MethodPost, "/api/growth/intl/accounts/simulate-active",
		`{"accounts":[{"side":"intl","id":"acc_intl_b"}]}`, true)
	if simRes.code != http.StatusOK {
		t.Fatalf("模拟选中账号应 200，得到 %d: %s", simRes.code, simRes.body)
	}
	var simOut struct {
		Success int                `json:"success"`
		Skipped int                `json:"skipped"`
		Failed  int                `json:"failed"`
		Results []intlActiveResult `json:"results"`
	}
	simRes.decode(t, &simOut)
	if simOut.Success != 1 || simOut.Failed != 0 || len(simOut.Results) != 1 || !simOut.Results[0].SimulatedToday {
		t.Errorf("账号 B 模拟结果不对: %+v", simOut)
	}
	today := time.Now().Format("2006-01-02")
	if usage.IntlSimAccountDay("acc_intl_b") != today {
		t.Errorf("成功后应标记账号 B 今日已模拟，得到 %q", usage.IntlSimAccountDay("acc_intl_b"))
	}
	mu.Lock()
	if chatTokens["tok-b"] != 1 || reportCount != 1 {
		t.Errorf("账号 B 应只发一次会话并上报一次: chat=%v report=%d", chatTokens, reportCount)
	}
	mu.Unlock()

	// 2b) 当日已完成后再手动选中同一账号：只回显跳过，不重复发会话。
	simAgain := env.do(t, http.MethodPost, "/api/growth/intl/accounts/simulate-active",
		`{"accounts":[{"side":"intl","id":"acc_intl_b"}]}`, true)
	if simAgain.code != http.StatusOK {
		t.Fatalf("重复模拟选中账号应 200 跳过，得到 %d: %s", simAgain.code, simAgain.body)
	}
	var againOut struct {
		Success int `json:"success"`
		Skipped int `json:"skipped"`
		Failed  int `json:"failed"`
	}
	simAgain.decode(t, &againOut)
	if againOut.Success != 0 || againOut.Skipped != 1 || againOut.Failed != 0 {
		t.Errorf("已完成账号再次选中应跳过: %+v", againOut)
	}
	mu.Lock()
	if chatTokens["tok-b"] != 1 || reportCount != 1 {
		t.Errorf("已完成账号再次选中不应重发会话: chat=%v report=%d", chatTokens, reportCount)
	}
	mu.Unlock()

	// 3) 全部模拟：A 成功、B 今日已完成跳过、坏号失败且不落日期。
	allRes := env.do(t, http.MethodPost, "/api/growth/intl/accounts/simulate-active", `{"all":true}`, true)
	if allRes.code != http.StatusOK {
		t.Fatalf("全部模拟应 200，得到 %d: %s", allRes.code, allRes.body)
	}
	var allOut struct {
		Success int `json:"success"`
		Skipped int `json:"skipped"`
		Failed  int `json:"failed"`
	}
	allRes.decode(t, &allOut)
	if allOut.Success != 1 || allOut.Skipped != 1 || allOut.Failed != 1 {
		t.Errorf("全部模拟汇总不对: %+v", allOut)
	}
	if usage.IntlSimAccountDay("acc_intl_bad") != "" {
		t.Error("失败账号不应标记今日完成")
	}
	mu.Lock()
	if chatTokens["tok-a"] != 1 || chatTokens["tok-b"] != 1 {
		t.Errorf("已完成账号不应重复发会话: %v", chatTokens)
	}
	mu.Unlock()

	// 并发撞车：手动与定时同时跑，今日已完成的账号不重复发会话。
	var wg2 sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg2.Add(1)
		go func() {
			defer wg2.Done()
			_, _ = srv.AutoSimulateIntlAccounts("")
			_, _ = srv.AutoSimulateIntlActive("")
		}()
	}
	wg2.Wait()
	mu.Lock()
	if chatTokens["tok-a"] != 1 || chatTokens["tok-b"] != 1 {
		t.Errorf("并发撞车不应重复发会话: %v", chatTokens)
	}
	mu.Unlock()

	// 4) 按账号兑换里程碑奖励。
	redeemRes := env.do(t, http.MethodPost, "/api/growth/redeem", `{"id":"acc_intl_b","tier":"7d"}`, true)
	if redeemRes.code != http.StatusOK {
		t.Fatalf("指定账号兑换应 200，得到 %d: %s", redeemRes.code, redeemRes.body)
	}
	mu.Lock()
	if !redeemTokens["tok-b"] || redeemTokens["tok-a"] {
		t.Errorf("兑换应使用指定账号自己的 Token: %+v", redeemTokens)
	}
	mu.Unlock()

	// 5) 指定账号读取连续活跃（?id=）。
	streakRes := env.do(t, http.MethodGet, "/api/growth/streak?id=acc_intl_b", "", true)
	if streakRes.code != http.StatusOK {
		t.Fatalf("按账号查询连续活跃应 200，得到 %d: %s", streakRes.code, streakRes.body)
	}
	var streak struct {
		Days int `json:"days"`
	}
	streakRes.decode(t, &streak)
	if streak.Days != 9 {
		t.Errorf("应返回账号 B 的连签 9 天，得到 %d", streak.Days)
	}
}

func TestAutoSimulateIntlAccountsDesktopFallback(t *testing.T) {
	env := newTestEnv(t, Options{})
	srv := env.srv

	// 明确制造“账号池文件存在但为空”，模拟用户删光国际账号后的回退场景。
	vaultPath := filepath.Join(env.root, "accounts_intl.json")
	if err := os.WriteFile(vaultPath, []byte("[]"), 0o600); err != nil {
		t.Fatalf("写空国际账号池失败: %v", err)
	}
	srv.intlCredFn = func(*variant.Probe) (usage.ProxyCredentials, error) {
		return usage.ProxyCredentials{Token: "desktop-tok", UID: "desktop-uid"}, nil
	}

	var mu sync.Mutex
	chatTokens := map[string]int{}
	var failChat atomic.Bool
	failChat.Store(true)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		switch r.URL.Path {
		case "/v2/chat/completions":
			if failChat.Load() {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			mu.Lock()
			chatTokens[token]++
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprintf(w, "data: {\"id\":\"cmb-fallback\",\"choices\":[{\"delta\":{\"content\":%q},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n", "桌面回退成功")
		case "/v2/report":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"code":0,"msg":"ok"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	srv.upstreamBaseFn = func() string { return ts.URL }

	today := time.Now().Format("2006-01-02")

	// 1) 首次失败：不落日期，留给下一轮定时重试。
	results, err := srv.AutoSimulateIntlAccounts("")
	if err != nil {
		t.Fatalf("空池回退不应返回整体错误: %v", err)
	}
	if len(results) != 1 || results[0].OK || results[0].Err == "" || results[0].ID != "desktop" {
		t.Fatalf("回退失败结果不对: %+v", results)
	}
	if got := usage.IntlSimLastDay(); got != "" {
		t.Fatalf("模拟失败不应标记今日完成，得到 %q", got)
	}

	// 2) 下一轮成功：走桌面凭据、拿预留位、成功后落日期与记录。
	failChat.Store(false)
	results, err = srv.AutoSimulateIntlAccounts("")
	if err != nil {
		t.Fatalf("空池回退重试失败: %v", err)
	}
	if len(results) != 1 || !results[0].OK || !results[0].SimulatedToday || results[0].Model == "" {
		t.Fatalf("回退成功结果不对: %+v", results)
	}
	if got := usage.IntlSimLastDay(); got != today {
		t.Fatalf("成功后应标记今日完成，得到 %q", got)
	}
	if rec := usage.ReadIntlSimRecord(); rec == nil || rec.Model == "" || rec.Reply != "桌面回退成功" {
		t.Fatalf("成功后应保存最近一次模拟记录: %+v", rec)
	}
	mu.Lock()
	if chatTokens["desktop-tok"] != 1 {
		t.Errorf("桌面凭据应只成功发起一次会话，得到 %v", chatTokens)
	}
	mu.Unlock()

	// 3) 同一轮/同一天再跑（手动与定时撞车后的复查）：直接跳过，不再发会话。
	results, err = srv.AutoSimulateIntlAccounts("")
	if err != nil {
		t.Fatalf("已完成后再跑不应报错: %v", err)
	}
	if len(results) != 1 || results[0].Skipped != "already" || !results[0].OK {
		t.Fatalf("今日已完成应跳过: %+v", results)
	}
	if _, err := srv.AutoSimulateIntlActive(""); err != nil {
		t.Fatalf("手动单账号入口撞车应安静跳过: %v", err)
	}
	mu.Lock()
	if chatTokens["desktop-tok"] != 1 {
		t.Errorf("今日已完成不应重复发会话，得到 %v", chatTokens)
	}
	mu.Unlock()
}
