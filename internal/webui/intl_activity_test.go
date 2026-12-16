package webui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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

	// 2) 选中两个账号批量模拟活跃：各自用自己的 Token 调用对话并上报。
	simRes := env.do(t, http.MethodPost, "/api/growth/intl/accounts/simulate-active",
		`{"accounts":[{"side":"intl","id":"acc_intl_b"},{"side":"intl","id":"acc_intl_a"}]}`, true)
	if simRes.code != http.StatusOK {
		t.Fatalf("批量模拟应 200，得到 %d: %s", simRes.code, simRes.body)
	}
	var simOut struct {
		OK      bool               `json:"ok"`
		Results []intlActiveResult `json:"results"`
		Success int                `json:"success"`
		Skipped int                `json:"skipped"`
		Failed  int                `json:"failed"`
		Note    string             `json:"note"`
	}
	simRes.decode(t, &simOut)
	if simOut.Success != 2 || simOut.Failed != 0 || simOut.Skipped != 0 {
		t.Fatalf("应成功 2 个账号: %+v", simOut)
	}
	if len(simOut.Results) != 2 {
		t.Fatalf("应返回 2 条结果，得到 %d", len(simOut.Results))
	}
	today := time.Now().Format("2006-01-02")
	if got := usage.IntlSimAccountDay("acc_intl_a"); got != today {
		t.Errorf("账号 A 今日模拟应记录为 %s，得到 %q", today, got)
	}
	if got := usage.IntlSimAccountDay("acc_intl_b"); got != today {
		t.Errorf("账号 B 今日模拟应记录为 %s，得到 %q", today, got)
	}
	mu.Lock()
	if chatTokens["tok-a"] != 1 || chatTokens["tok-b"] != 1 {
		t.Errorf("每个账号应各自用自己 Token 调用一次对话: %+v", chatTokens)
	}
	if reportCount != 2 {
		t.Errorf("两个账号应各上报一次遥测，得到 %d", reportCount)
	}
	mu.Unlock()
	for _, r := range simOut.Results {
		if !r.OK || r.Model == "" || r.Reply == "" || !r.SimulatedToday {
			t.Errorf("模拟结果字段不完整: %+v", r)
		}
	}

	// 3) 全部模拟：今日已完成的 A/B 跳过，坏号尝试并失败。
	allRes := env.do(t, http.MethodPost, "/api/growth/intl/accounts/simulate-active", `{"all":true}`, true)
	if allRes.code != http.StatusOK {
		t.Fatalf("全部模拟应 200，得到 %d: %s", allRes.code, allRes.body)
	}
	var allOut struct {
		Results []intlActiveResult `json:"results"`
		Success int                `json:"success"`
		Skipped int                `json:"skipped"`
		Failed  int                `json:"failed"`
		Note    string             `json:"note"`
	}
	allRes.decode(t, &allOut)
	// 注意 simulateIntlAccounts 对坏号即使被标记为 skip? 不会：坏号没记录，会尝试并失败。
	if allOut.Skipped != 2 || allOut.Failed != 1 || allOut.Success != 0 {
		t.Fatalf("全部模拟应跳过 2 个、失败 1 个，得到 success=%d skipped=%d failed=%d results=%+v",
			allOut.Success, allOut.Skipped, allOut.Failed, allOut.Results)
	}
	mu.Lock()
	if chatTokens["tok-a"] != 1 || chatTokens["tok-b"] != 1 {
		t.Errorf("已完成的账号不应重复调用对话: %+v", chatTokens)
	}
	mu.Unlock()

	// 4) 按账号兑换里程碑奖励。
	redeemRes := env.do(t, http.MethodPost, "/api/growth/redeem", `{"id":"acc_intl_b","tier":"7d"}`, true)
	if redeemRes.code != http.StatusOK {
		t.Fatalf("指定账号兑换应 200，得到 %d: %s", redeemRes.code, redeemRes.body)
	}
	var redeemOut struct {
		OK      bool   `json:"ok"`
		Granted int    `json:"granted"`
		ID      string `json:"id"`
	}
	redeemRes.decode(t, &redeemOut)
	if !redeemOut.OK || redeemOut.Granted != 50 || redeemOut.ID != "acc_intl_b" {
		t.Errorf("兑换响应不对: %+v", redeemOut)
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

func TestAutoSimulateIntlAccountsSkipsDone(t *testing.T) {
	env := newTestEnv(t, Options{})
	srv := env.srv
	p := srv.probe()
	exp := time.Now().Add(72 * time.Hour).UnixMilli()
	saveTestAccount(t, p, variant.Intl, credential.Account{
		ID: "acc_a", UID: "uid-a", Nickname: "A", Token: "tok-a",
		Domain: "www.workbuddy.ai", ExpiresAt: exp,
	}, true)
	saveTestAccount(t, p, variant.Intl, credential.Account{
		ID: "acc_b", UID: "uid-b", Nickname: "B", Token: "tok-b",
		Domain: "www.workbuddy.ai", ExpiresAt: exp,
	}, false)
	srv.accountLiveFn = func(side variant.ID, acc credential.Account, force bool) (*usage.LiveAccount, error) {
		return &usage.LiveAccount{OK: true, Models: []usage.LiveModel{{ID: "hy4free", FreeNow: true}}}, nil
	}
	var mu sync.Mutex
	var tokens []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/chat/completions":
			mu.Lock()
			tokens = append(tokens, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
		case "/v2/report":
			_, _ = w.Write([]byte(`{"code":0,"msg":"ok"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	srv.upstreamBaseFn = func() string { return ts.URL }

	// A 今天已完成，自动任务只应补跑 B。
	usage.MarkIntlSimAccountDay("acc_a", time.Now().Format("2006-01-02"))
	results, err := srv.AutoSimulateIntlAccounts("")
	if err != nil {
		t.Fatalf("AutoSimulateIntlAccounts 失败: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("应返回 2 个账号结果，得到 %d", len(results))
	}
	byID := map[string]intlActiveResult{}
	for _, r := range results {
		byID[r.ID] = r
	}
	if r := byID["acc_a"]; !r.OK || r.Skipped != "already" {
		t.Errorf("A 今日已完成应被跳过: %+v", r)
	}
	if r := byID["acc_b"]; !r.OK || r.Skipped != "" {
		t.Errorf("B 应被补跑成功: %+v", r)
	}
	mu.Lock()
	if len(tokens) != 1 || tokens[0] != "tok-b" {
		t.Errorf("自动任务只应调用未完成的 B 的 Token，得到 %v", tokens)
	}
	mu.Unlock()
	if got := usage.IntlSimAccountDay("acc_b"); got != time.Now().Format("2006-01-02") {
		t.Errorf("B 完成后应记录今日日期，得到 %q", got)
	}

	// 再跑一次：两个都已完成，全部跳过，不再调用上游。
	results2, err := srv.AutoSimulateIntlAccounts("")
	if err != nil {
		t.Fatalf("第二次 AutoSimulateIntlAccounts 失败: %v", err)
	}
	for _, r := range results2 {
		if r.Skipped != "already" || !r.OK {
			t.Errorf("全部已完成时应全部跳过: %+v", r)
		}
	}
	mu.Lock()
	if len(tokens) != 1 {
		t.Errorf("全部完成后不应再调用上游，得到 %v", tokens)
	}
	mu.Unlock()
}
