package multicheckin

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/HMuSeaB/wbmux/internal/checkin"
	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/variant"
	"github.com/HMuSeaB/wbmux/internal/variant/varianttest"
)

func seedAccount(t *testing.T, side variant.ID, id, uid, nickname, token string, active bool) {
	t.Helper()
	// probe 传 nil：只写账号保险库文件，不触发官方凭据文件写入。
	if _, err := credential.SaveAccount(nil, side, credential.Account{
		ID:       id,
		UID:      uid,
		Nickname: nickname,
		Token:    token,
		Domain:   "www.codebuddy.cn",
	}, active); err != nil {
		t.Fatalf("seedAccount(%s): %v", id, err)
	}
}

func newProbe(t *testing.T) *variant.Probe {
	t.Helper()
	t.Cleanup(config.SetRoot(t.TempDir()))
	return varianttest.Probe(t.TempDir())
}

func TestListStatusesAndClaimPerAccount(t *testing.T) {
	probe := newProbe(t)
	seedAccount(t, variant.CN, "acc_main", "uid-main", "主账号", "tok-main-1234567890", true)
	seedAccount(t, variant.CN, "acc_spare", "uid-spare", "备用号", "tok-spare-1234567890", false)
	seedAccount(t, variant.Intl, "acc_intl", "uid-intl", "国际号", "tok-intl-1234567890", true)

	var mu sync.Mutex
	claims := map[string]int{}
	statusByToken := map[string]string{
		"Bearer tok-main-1234567890":  `{"code":0,"msg":"OK","data":{"active":true,"today_checked_in":false,"streak_days":3,"daily_credit":100,"today_credit":0}}`,
		"Bearer tok-spare-1234567890": `{"code":0,"msg":"OK","data":{"active":true,"today_checked_in":true,"streak_days":7,"daily_credit":100,"today_credit":100}}`,
		"Bearer tok-intl-1234567890":  `{"code":0,"msg":"OK","data":{"active":true,"today_checked_in":false,"streak_days":0,"daily_credit":25,"today_credit":25,"cumulative_days":0,"total_credits":0}}`,
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "checkin-activity-status"):
			body, ok := statusByToken[auth]
			if !ok {
				_, _ = io.WriteString(w, `{"code":0,"data":null}`)
				return
			}
			_, _ = io.WriteString(w, body)
		case strings.HasSuffix(r.URL.Path, "daily-checkin"):
			mu.Lock()
			claims[auth]++
			mu.Unlock()
			switch auth {
			case "Bearer tok-spare-1234567890":
				// 已签过：HTTP 200 + data:null 是实测形态之一
				_, _ = io.WriteString(w, `{"code":0,"msg":"OK","data":null}`)
			case "Bearer tok-intl-1234567890":
				// 国际侧领取回包（实测形态：credit = daily_credit + bonus_credit）
				_, _ = io.WriteString(w, `{"code":0,"msg":"OK","data":{"credit":25,"daily_credit":25,"bonus_credit":0,"streak_days":1,"cumulative_days":1}}`)
			default:
				_, _ = io.WriteString(w, `{"code":0,"msg":"OK","data":{"credit":100}}`)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer up.Close()

	deps := checkin.Deps{
		Endpoint: up.URL,
		Cred: func(*variant.Probe, variant.ID) (credential.Credential, error) {
			t.Error("多账号签到不应回退读取当前活跃凭据")
			return credential.Credential{}, nil
		},
	}

	statuses := ListStatuses(probe, deps)
	if len(statuses) != 3 {
		t.Fatalf("应有 3 个账号，得到 %d: %+v", len(statuses), statuses)
	}
	byID := map[string]AccountStatus{}
	for _, st := range statuses {
		byID[st.Side+":"+st.ID] = st
	}
	main := byID["cn:acc_main"]
	if main.Err != "" || main.Checkin == nil || main.Checkin.TodayCheckedIn || main.Checkin.StreakDays != 3 {
		t.Errorf("主账号状态不对: %+v", main)
	}
	spare := byID["cn:acc_spare"]
	if spare.Err != "" || spare.Checkin == nil || !spare.Checkin.TodayCheckedIn || spare.Checkin.StreakDays != 7 {
		t.Errorf("备用账号状态不对: %+v", spare)
	}
	intl := byID["intl:acc_intl"]
	if intl.Err != "" || intl.Checkin == nil || !intl.Checkin.Active || intl.Checkin.DailyCredit != 25 || intl.Checkin.TodayCheckedIn {
		t.Errorf("国际账号也应走签到接口查到状态: %+v", intl)
	}

	outcomes := Claim(probe, deps, []Ref{
		{Side: "cn", ID: "acc_main"},
		{Side: "cn", ID: "acc_spare"},
		{Side: "intl", ID: "acc_intl"},
	})
	if len(outcomes) != 3 {
		t.Fatalf("应有 3 条领取结果，得到 %d", len(outcomes))
	}
	byOut := map[string]ClaimOutcome{}
	for _, o := range outcomes {
		byOut[o.Side+":"+o.ID] = o
	}
	if o := byOut["cn:acc_main"]; !o.OK || o.Error != "" || o.AlreadyCheckedIn || o.Credit != 100 {
		t.Errorf("主账号应领取 100 积分: %+v", o)
	}
	if o := byOut["cn:acc_spare"]; !o.OK || o.Error != "" || !o.AlreadyCheckedIn {
		t.Errorf("备用账号已签过，应幂等返回: %+v", o)
	}
	if o := byOut["intl:acc_intl"]; !o.OK || o.Error != "" || o.AlreadyCheckedIn || o.Credit != 25 {
		t.Errorf("国际账号应实际领取 25 积分（不再跳过）: %+v", o)
	}
	mu.Lock()
	defer mu.Unlock()
	if claims["Bearer tok-main-1234567890"] != 1 || claims["Bearer tok-spare-1234567890"] != 1 || claims["Bearer tok-intl-1234567890"] != 1 {
		t.Errorf("领取请求应各自发往对应账号一次: %+v", claims)
	}
}

func TestAutoClaimAllOnlyClaimsUnsigned(t *testing.T) {
	probe := newProbe(t)
	seedAccount(t, variant.CN, "acc_done", "uid-done", "已签号", "tok-done-1234567890", true)
	seedAccount(t, variant.CN, "acc_todo", "uid-todo", "待签号", "tok-todo-1234567890", false)
	seedAccount(t, variant.Intl, "acc_intl_todo", "uid-intl-todo", "国际待签号", "tok-intl-todo-1234567890", false)

	var mu sync.Mutex
	claimTokens := []string{}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "checkin-activity-status"):
			switch auth {
			case "Bearer tok-done-1234567890":
				_, _ = io.WriteString(w, `{"code":0,"data":{"active":true,"today_checked_in":true,"streak_days":9,"daily_credit":100,"today_credit":100}}`)
			case "Bearer tok-intl-todo-1234567890":
				_, _ = io.WriteString(w, `{"code":0,"data":{"active":true,"today_checked_in":false,"streak_days":0,"daily_credit":25,"today_credit":25,"cumulative_days":0}}`)
			default:
				_, _ = io.WriteString(w, `{"code":0,"data":{"active":true,"today_checked_in":false,"streak_days":2,"daily_credit":100,"today_credit":0}}`)
			}
		case strings.HasSuffix(r.URL.Path, "daily-checkin"):
			mu.Lock()
			claimTokens = append(claimTokens, auth)
			mu.Unlock()
			if auth == "Bearer tok-intl-todo-1234567890" {
				_, _ = io.WriteString(w, `{"code":0,"data":{"credit":25,"daily_credit":25,"bonus_credit":0}}`)
				return
			}
			_, _ = io.WriteString(w, `{"code":0,"data":{"credit":100}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer up.Close()

	deps := checkin.Deps{Endpoint: up.URL}
	outcomes := AutoClaimAll(probe, deps)
	if len(outcomes) != 3 {
		t.Fatalf("应有 3 个结果（国内 2 + 国际 1），得到 %d: %+v", len(outcomes), outcomes)
	}
	byID := map[string]ClaimOutcome{}
	for _, o := range outcomes {
		byID[o.ID] = o
	}
	if o := byID["acc_done"]; o.Error != "" || !o.AlreadyCheckedIn || o.Skipped != "already" {
		t.Errorf("已签账号应标记 already 且不领取: %+v", o)
	}
	if o := byID["acc_todo"]; o.Error != "" || !o.OK || o.AlreadyCheckedIn || o.Credit != 100 {
		t.Errorf("未签账号应自动领取 100 积分: %+v", o)
	}
	if o := byID["acc_intl_todo"]; o.Side != "intl" || o.Error != "" || !o.OK || o.AlreadyCheckedIn || o.Credit != 25 {
		t.Errorf("国际未签账号也应自动领取 25 积分: %+v", o)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(claimTokens) != 2 {
		t.Fatalf("只应对未签账号（国内待签 + 国际待签）发领取请求，实际: %v", claimTokens)
	}
	seen := map[string]bool{}
	for _, tok := range claimTokens {
		seen[tok] = true
	}
	if !seen["Bearer tok-todo-1234567890"] || !seen["Bearer tok-intl-todo-1234567890"] {
		t.Errorf("领取请求应分别发给两个未签账号，实际: %v", claimTokens)
	}
}

func TestClaimSkipsUnknownAccount(t *testing.T) {
	probe := newProbe(t)
	deps := checkin.Deps{Endpoint: "http://127.0.0.1:1"}
	out := Claim(probe, deps, []Ref{{Side: "cn", ID: "not-exist"}})
	if len(out) != 1 || out[0].Error == "" {
		t.Fatalf("未知账号应如实报错: %+v", out)
	}
	var _ = json.Marshal // keep encoding/json referenced for future assertions
}
