package webui

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/HMuSeaB/wbmux/internal/checkin"
	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/multicheckin"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

func TestMultiCheckinEndpoints(t *testing.T) {
	env := newTestEnv(t, Options{})
	srv := env.srv
	p := srv.probe()

	exp := time.Now().Add(48 * time.Hour).UnixMilli()
	saveTestAccount(t, p, variant.CN, credential.Account{
		ID: "acc_main", UID: "uid-main", Nickname: "主号", Token: "tok-main",
		Domain: "www.codebuddy.cn", ExpiresAt: exp,
	}, true)
	saveTestAccount(t, p, variant.CN, credential.Account{
		ID: "acc_alt", UID: "uid-alt", Nickname: "备用号", Token: "tok-alt",
		Domain: "www.codebuddy.cn", ExpiresAt: exp,
	}, false)
	saveTestAccount(t, p, variant.Intl, credential.Account{
		ID: "acc_intl", UID: "uid-intl", Nickname: "国际号", Token: "tok-intl",
		Domain: "www.workbuddy.ai", ExpiresAt: exp,
	}, false)

	var mu sync.Mutex
	statusHits := map[string]int{}
	claimHits := map[string]int{}
	resetHits := func() {
		mu.Lock()
		statusHits = map[string]int{}
		claimHits = map[string]int{}
		mu.Unlock()
	}

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "checkin-activity-status"):
			statusHits[auth]++
			if auth == "Bearer tok-main" {
				_, _ = io.WriteString(w, `{"code":0,"msg":"OK","data":{"active":true,"today_checked_in":true,"streak_days":5,"daily_credit":100,"today_credit":100,"week_checkin_days":3}}`)
				return
			}
			_, _ = io.WriteString(w, `{"code":0,"msg":"OK","data":{"active":true,"today_checked_in":false,"streak_days":2,"daily_credit":100,"today_credit":0,"week_checkin_days":1}}`)
		case strings.HasSuffix(r.URL.Path, "daily-checkin"):
			claimHits[auth]++
			if auth != "Bearer tok-alt" && auth != "Bearer tok-intl" {
				t.Errorf("只应给未签的账号（备用号/国际号）发领取请求，得到 %s", auth)
			}
			if auth == "Bearer tok-intl" {
				_, _ = io.WriteString(w, `{"code":0,"msg":"OK","data":{"credit":25,"daily_credit":25,"bonus_credit":0}}`)
				return
			}
			_, _ = io.WriteString(w, `{"code":0,"msg":"OK","data":{"credit":100}}`)
		default:
			t.Errorf("未知签到接口路径: %s", r.URL.Path)
		}
	}))
	defer up.Close()

	srv.checkinDepsFn = func() checkin.Deps {
		return checkin.Deps{Endpoint: up.URL}
	}

	// 1) 查询全部账号签到状态：每账号用各自 Token 独立查询；国际版也走签到接口。
	list := env.do(t, http.MethodGet, "/api/checkin/accounts", "", true)
	if list.code != http.StatusOK {
		t.Fatalf("多账号签到状态应 200，得到 %d: %s", list.code, list.body)
	}
	var got struct {
		Accounts []multicheckin.AccountStatus `json:"accounts"`
		Count    int                          `json:"count"`
	}
	list.decode(t, &got)
	if got.Count != 3 || len(got.Accounts) != 3 {
		t.Fatalf("应列出 3 个账号，得到 count=%d accounts=%d", got.Count, len(got.Accounts))
	}
	byID := map[string]multicheckin.AccountStatus{}
	for _, a := range got.Accounts {
		byID[a.ID] = a
	}
	if a := byID["acc_main"]; a.Checkin == nil || !a.Checkin.TodayCheckedIn || a.Checkin.StreakDays != 5 || a.Err != "" {
		t.Errorf("主号状态不对: %+v", a)
	}
	if a := byID["acc_alt"]; a.Checkin == nil || a.Checkin.TodayCheckedIn || a.Checkin.StreakDays != 2 || a.Err != "" {
		t.Errorf("备用号状态不对: %+v", a)
	}
	if a := byID["acc_intl"]; a.Err != "" || a.Checkin == nil || !a.Checkin.Active || a.Checkin.TodayCheckedIn || a.Checkin.StreakDays != 2 {
		t.Errorf("国际账号也应查到签到状态: %+v", a)
	}
	mu.Lock()
	if statusHits["Bearer tok-main"] == 0 || statusHits["Bearer tok-alt"] == 0 || statusHits["Bearer tok-intl"] == 0 {
		t.Errorf("三个账号都应按自己的 Token 查询状态，得到 %v", statusHits)
	}
	mu.Unlock()

	// 2) 给指定账号（备用号）领取：用备用号 Token 调领取接口。
	resetHits()
	claim := env.do(t, http.MethodPost, "/api/checkin/accounts/claim",
		`{"accounts":[{"side":"cn","id":"acc_alt"}]}`, true)
	if claim.code != http.StatusOK {
		t.Fatalf("多账号领取应 200，得到 %d: %s", claim.code, claim.body)
	}
	var claimRes struct {
		Results []multicheckin.ClaimOutcome `json:"results"`
		Claimed int                         `json:"claimed"`
		Failed  int                         `json:"failed"`
		Credit  int                         `json:"credit"`
		Note    string                      `json:"note"`
	}
	claim.decode(t, &claimRes)
	if claimRes.Claimed != 1 || claimRes.Failed != 0 || claimRes.Credit != 100 {
		t.Errorf("指定账号领取结果不对: %+v", claimRes)
	}
	if len(claimRes.Results) != 1 || !claimRes.Results[0].OK || claimRes.Results[0].Credit != 100 || claimRes.Results[0].AlreadyCheckedIn {
		t.Errorf("领取明细不对: %+v", claimRes.Results)
	}
	mu.Lock()
	if claimHits["Bearer tok-alt"] != 1 || len(claimHits) != 1 {
		t.Errorf("领取应且只应发给备用号一次，得到 %v", claimHits)
	}
	mu.Unlock()

	// 3) 自动签到开关关闭时：auto 入口零副作用，不查不领。
	cfg, e := config.Load()
	if e != nil {
		t.Fatal(e)
	}
	off := false
	cfg.AutoCheckin = &off
	if e := config.Save(cfg); e != nil {
		t.Fatal(e)
	}
	resetHits()
	for _, path := range []string{"/api/checkin/accounts/auto", "/api/checkin/auto"} {
		r := env.do(t, http.MethodPost, path, `{}`, true)
		if r.code != http.StatusOK {
			t.Fatalf("%s 关闭时应 200 跳过，得到 %d: %s", path, r.code, r.body)
		}
	}
	mu.Lock()
	if len(statusHits) > 0 || len(claimHits) > 0 {
		t.Errorf("自动签到关闭时不应发任何请求: status=%v claim=%v", statusHits, claimHits)
	}
	mu.Unlock()

	// 4) 打开开关后：多账号 auto 先查、只领未签的备用号；主号已签不重复领。
	tog := env.do(t, http.MethodPost, "/api/checkin/auto-toggle", `{"enabled":true}`, true)
	if tog.code != http.StatusOK {
		t.Fatalf("打开自动签到开关应 200，得到 %d: %s", tog.code, tog.body)
	}
	get := env.do(t, http.MethodGet, "/api/checkin/auto-toggle", "", true)
	var togOut struct{ Enabled bool }
	get.decode(t, &togOut)
	if get.code != http.StatusOK || !togOut.Enabled {
		t.Fatalf("开关应读回开启: %d %+v", get.code, togOut)
	}
	resetHits()
	auto := env.do(t, http.MethodPost, "/api/checkin/accounts/auto", `{}`, true)
	if auto.code != http.StatusOK {
		t.Fatalf("多账号自动签到应 200，得到 %d: %s", auto.code, auto.body)
	}
	var autoRes struct {
		Claimed int `json:"claimed"`
		Already int `json:"already"`
		Failed  int `json:"failed"`
	}
	auto.decode(t, &autoRes)
	if autoRes.Claimed != 2 || autoRes.Already != 1 || autoRes.Failed != 0 {
		t.Errorf("自动签到汇总不对（国内备用号 + 国际号各领一次、主号已签）: %+v", autoRes)
	}
	mu.Lock()
	if claimHits["Bearer tok-alt"] != 1 || claimHits["Bearer tok-intl"] != 1 || len(claimHits) != 2 {
		t.Errorf("自动签到只应领未签的备用号与国际号各一次: %v", claimHits)
	}
	mu.Unlock()

	// 5) 方法约束与鉴权。
	if res := env.do(t, http.MethodPost, "/api/checkin/accounts", "{}", true); res.code != http.StatusMethodNotAllowed {
		t.Errorf("POST /api/checkin/accounts 应 405，得到 %d", res.code)
	}
	if res := env.do(t, http.MethodGet, "/api/checkin/accounts/claim", "", true); res.code != http.StatusMethodNotAllowed {
		t.Errorf("GET /api/checkin/accounts/claim 应 405，得到 %d", res.code)
	}
	if res := env.do(t, http.MethodGet, "/api/checkin/accounts", "", false); res.code != http.StatusForbidden {
		t.Errorf("无令牌访问多账号签到接口应 403，得到 %d", res.code)
	}
}
