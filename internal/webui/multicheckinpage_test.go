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
			if auth != "Bearer tok-alt" {
				t.Errorf("只应给未签的备用账号发领取请求，得到 %s", auth)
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

	// 1) 查询全部账号签到状态：每账号用各自 Token 独立查询；国际版只列账号并注明。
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
	if a := byID["acc_intl"]; a.Checkin != nil || !strings.Contains(a.Note, "国际版") {
		t.Errorf("国际账号应只列信息并注明无活动: %+v", a)
	}
	mu.Lock()
	if statusHits["Bearer tok-main"] == 0 || statusHits["Bearer tok-alt"] == 0 {
		t.Errorf("两个国内账号都应按自己的 Token 查询状态，得到 %v", statusHits)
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

	// 3) 自动签到：先查、只给未签账号领取；已签主号只标 already 不发领取请求。
	resetHits()
	auto := env.do(t, http.MethodPost, "/api/checkin/accounts/auto", "{}", true)
	if auto.code != http.StatusOK {
		t.Fatalf("多账号自动签到应 200，得到 %d: %s", auto.code, auto.body)
	}
	var autoRes struct {
		Results []multicheckin.ClaimOutcome `json:"results"`
		Claimed int                         `json:"claimed"`
		Already int                         `json:"already"`
		Failed  int                         `json:"failed"`
		Credit  int                         `json:"credit"`
		Note    string                      `json:"note"`
	}
	auto.decode(t, &autoRes)
	if autoRes.Claimed != 1 || autoRes.Already != 1 || autoRes.Failed != 0 || autoRes.Credit != 100 {
		t.Errorf("自动签到统计不对: %+v", autoRes)
	}
	if len(autoRes.Results) != 2 {
		t.Fatalf("自动签到应覆盖 2 个国内账号，得到 %d: %s", len(autoRes.Results), auto.body)
	}
	for _, r := range autoRes.Results {
		switch r.ID {
		case "acc_main":
			if !r.OK || !r.AlreadyCheckedIn || r.Skipped != "already" {
				t.Errorf("已签主号应标为已签跳过: %+v", r)
			}
		case "acc_alt":
			if !r.OK || r.AlreadyCheckedIn || r.Credit != 100 {
				t.Errorf("未签备用号应被领取: %+v", r)
			}
		}
	}
	mu.Lock()
	if claimHits["Bearer tok-alt"] != 1 || len(claimHits) != 1 {
		t.Errorf("自动签到只应给未签的备用号发领取请求，得到 %v", claimHits)
	}
	if statusHits["Bearer tok-main"] == 0 || statusHits["Bearer tok-alt"] == 0 {
		t.Errorf("自动签到应先逐账号查状态，得到 %v", statusHits)
	}
	mu.Unlock()

	// 4) 自动签到关闭时直接跳过，不发任何上游请求。
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("读取配置失败: %v", err)
	}
	off := false
	cfg.AutoCheckin = &off
	if err := config.Save(cfg); err != nil {
		t.Fatalf("保存配置失败: %v", err)
	}
	resetHits()
	disabled := env.do(t, http.MethodPost, "/api/checkin/accounts/auto", "{}", true)
	if disabled.code != http.StatusOK {
		t.Fatalf("关闭自动签到时也应 200 返回说明，得到 %d: %s", disabled.code, disabled.body)
	}
	var disabledRes struct {
		Skipped string `json:"skipped"`
		Note    string `json:"note"`
	}
	disabled.decode(t, &disabledRes)
	if disabledRes.Skipped != "disabled" || disabledRes.Note == "" {
		t.Errorf("关闭自动签到应返回 skipped=disabled 与说明: %+v", disabledRes)
	}
	mu.Lock()
	if len(statusHits) != 0 || len(claimHits) != 0 {
		t.Errorf("关闭自动签到后不应访问上游: status=%v claim=%v", statusHits, claimHits)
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
