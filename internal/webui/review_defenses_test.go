package webui

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/custommodels"
	"github.com/HMuSeaB/wbmux/internal/usage"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

func TestReviewRoutesRejectMissingSideAndUncheckedModel(t *testing.T) {
	env := newTestEnv(t, Options{})
	env.srv.domesticEndpointFn = func() string { t.Fatal("unexpected upstream lookup"); return "" }
	env.srv.upstreamBaseFn = func() string { t.Fatal("unexpected upstream lookup"); return "" }
	saveTestAccount(t, env.srv.probe(), variant.Intl, credential.Account{
		ID: "fixture", UID: "owner", Token: "fake", Domain: "www.workbuddy.ai",
		ExpiresAt: time.Now().Add(time.Hour).UnixMilli(),
	}, true)
	for _, side := range []string{"cn", "intl"} {
		rec := chatViaHandler(t, env.srv, custommodels.AccountEntryID(side, "fixture", "model"))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("unsafe route was accepted: %d %s", rec.Code, rec.Body.String())
		}
	}

	// 验证勾选模型大小写不敏感匹配正常放行
	if err := config.Save(config.Config{
		AccountModelSelections: map[string][]string{
			"intl:fixture": {"DeepSeek-V3"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"model\":\"deepseek-v3\",\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer up.Close()
	env.srv.upstreamBaseFn = func() string { return up.URL }
	recOK := chatViaHandler(t, env.srv, custommodels.AccountEntryID("intl", "fixture", "deepseek-v3"))
	if recOK.Code != http.StatusOK {
		t.Fatalf("大小写不敏感的合法勾选模型应被放行，得到 %d: %s", recOK.Code, recOK.Body.String())
	}
}

func TestReviewInvalidMutationsDoNotChooseDefaultAccount(t *testing.T) {
	env := newTestEnv(t, Options{})
	env.srv.domesticEndpointFn = func() string { t.Fatal("unexpected upstream lookup"); return "" }
	env.srv.upstreamBaseFn = func() string { t.Fatal("unexpected upstream lookup"); return "" }
	for _, tc := range []struct{ path, body string }{
		{"/api/accounts/list?side=unknown", ""},
		{"/api/accounts/list?side=../../evil", ""},
		{"/api/growth/domestic/buddy/open", "null"},
		{"/api/growth/domestic/buddy/open", "{}"},
		{"/api/growth/domestic/buddy/travel", `{"action":"auto"}{}`},
		{"/api/growth/domestic/buddy/travel", `{"action":"unknown"}`},
		{"/api/growth/domestic/accounts/sweep", "{}"},
		{"/api/growth/domestic/accounts/sweep", `{"accounts":[{"side":"intl","id":"fixture"}]}`},
		{"/api/growth/domestic/accounts/sweep", `{"id":"fixture","all":true}`},
		{"/api/growth/domestic/sweep", "null"},
		{"/api/growth/domestic/sweep", `{"accountId":"acc_2"}`},
		{"/api/growth/domestic/claim-all", "null"},
		{"/api/growth/domestic/compensation/claim", `{"badField":1}`},
		{"/api/growth/redeem", `{"tier":"7d","side":"cn"}`},
		{"/api/growth/redeem", `{"tier":"7d","account_id":"acc_2"}`},
		{"/api/checkin/accounts/claim", "null"},
		{"/api/checkin/accounts/claim", "{}"},
		{"/api/checkin/accounts/claim", `{"accounts":[{"side":"INTL","id":"acc_1"}]}`},
		{"/api/growth/intl/accounts/simulate-active", "{}"},
		{"/api/growth/intl/accounts/simulate-active", "null"},
		{"/api/growth/intl/accounts/simulate-active", `{"accounts":[{"side":"cn","id":"acc_1"}]}`},
	} {
		method := http.MethodPost
		if tc.body == "" {
			method = http.MethodGet
		}
		res := env.do(t, method, tc.path, tc.body, true)
		if res.code != http.StatusBadRequest {
			t.Fatalf("%s %s (%s): expected 400, got %d %s", method, tc.path, tc.body, res.code, res.body)
		}
	}
}

func TestReviewExplicitClearVsSourceTempUnavailable(t *testing.T) {
	env := newTestEnv(t, Options{})
	srv := env.srv
	p := srv.probe()
	cnDir := p.DataDir(variant.CN)
	if err := os.MkdirAll(cnDir, 0o755); err != nil {
		t.Fatal(err)
	}
	modelsPath := filepath.Join(cnDir, "models.json")
	if err := os.WriteFile(modelsPath, []byte(`{"models":[{"id":"user-custom-1","vendor":"Custom"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	intlOnline := true
	srv.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount {
		if !intlOnline {
			return map[string]*usage.LiveAccount{
				string(variant.Intl): {OK: false, Err: "网络瞬断"},
			}
		}
		return map[string]*usage.LiveAccount{
			string(variant.Intl): {
				OK:     true,
				Models: []usage.LiveModel{{ID: "gpt-5.6", Name: "GPT-5.6", Tools: true}},
			},
		}
	}

	// 1. 用户勾选国际模型 -> 写入 wbmux-intl-gpt-5.6
	r1 := env.do(t, http.MethodPost, "/api/custom-models/intl-selection", `{"selected":["gpt-5.6"]}`, true)
	if r1.code != http.StatusOK {
		t.Fatalf("select intl model: %d %s", r1.code, r1.body)
	}
	b1, _ := os.ReadFile(modelsPath)
	if !strings.Contains(string(b1), "wbmux-intl-gpt-5.6") {
		t.Fatalf("expected wbmux-intl-gpt-5.6 in models.json: %s", b1)
	}

	// 2. 来源暂时不可用（用户仍保留勾选）：绝不能清掉已注入的 wbmux-intl-gpt-5.6
	intlOnline = false
	if _, _, err := srv.syncInto(); err != nil {
		t.Fatal(err)
	}
	b2, _ := os.ReadFile(modelsPath)
	if !strings.Contains(string(b2), "wbmux-intl-gpt-5.6") {
		t.Fatalf("来源暂时不可用时不应清空用户已勾选的条目: %s", b2)
	}

	// 3. 用户明确清空勾选（selected: []）：必须清理旧 wbmux-intl-* 条目，同时保留用户自有条目
	r3 := env.do(t, http.MethodPost, "/api/custom-models/intl-selection", `{"selected":[]}`, true)
	if r3.code != http.StatusOK {
		t.Fatalf("clear intl models: %d %s", r3.code, r3.body)
	}
	b3, _ := os.ReadFile(modelsPath)
	if strings.Contains(string(b3), "wbmux-intl-") {
		t.Fatalf("用户明确取消全部国际勾选后旧条目仍残留: %s", b3)
	}
	if !strings.Contains(string(b3), "user-custom-1") {
		t.Fatalf("用户自有模型条目被误删: %s", b3)
	}

	// 4. 添加并删除唯一勾选模型的账号：被删账号的 wbmux-acct-* 条目必须同步清理
	saveTestAccount(t, p, variant.CN, credential.Account{
		ID: "acc_del", UID: "uid-del", Nickname: "待删号", Token: "tok-del",
		Domain: "www.codebuddy.cn", ExpiresAt: time.Now().Add(time.Hour).UnixMilli(),
	}, true)
	srv.accountLiveFn = func(side variant.ID, acc credential.Account, force bool) (*usage.LiveAccount, error) {
		return &usage.LiveAccount{OK: true, Models: []usage.LiveModel{{ID: "glm-5.4", Tools: true}}}, nil
	}
	r4 := env.do(t, http.MethodPost, "/api/accounts/model-selection",
		`{"side":"cn","id":"acc_del","selected":["glm-5.4"]}`, true)
	if r4.code != http.StatusOK {
		t.Fatalf("select account model: %d %s", r4.code, r4.body)
	}
	b4, _ := os.ReadFile(modelsPath)
	if !strings.Contains(string(b4), "wbmux-acct-cn-acc_del-glm-5.4") {
		t.Fatalf("expected account entry injected: %s", b4)
	}
	rDel := env.do(t, http.MethodPost, "/api/accounts/delete", `{"side":"cn","id":"acc_del"}`, true)
	if rDel.code != http.StatusOK {
		t.Fatalf("delete account: %d %s", rDel.code, rDel.body)
	}
	b5, _ := os.ReadFile(modelsPath)
	if strings.Contains(string(b5), "wbmux-acct-") {
		t.Fatalf("删除唯一勾选账号后残留孤儿 wbmux-acct-* 条目: %s", b5)
	}
}
