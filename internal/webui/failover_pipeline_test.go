package webui

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/usage"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

// setupFailoverPool 准备两个国际账号（acc-a 为 active、acc-b 为备用）和一个假上游：
// acc-a 的请求返回 429 限额，acc-b 的请求返回 200 SSE。
func setupFailoverPool(t *testing.T, switchActive *bool) (*Server, *variant.Probe, func() []string) {
	t.Helper()
	env := newTestEnv(t, Options{})
	srv := env.srv
	p := srv.probe()
	exp := time.Now().Add(24 * time.Hour).UnixMilli()
	saveTestAccount(t, p, variant.Intl, credential.Account{
		ID: "acc-a", UID: "uid-a", Nickname: "账号A", Token: "tok-intl-a",
		Domain: "www.workbuddy.ai", ExpiresAt: exp,
	}, true)
	saveTestAccount(t, p, variant.Intl, credential.Account{
		ID: "acc-b", UID: "uid-b", Nickname: "账号B", Token: "tok-intl-b",
		Domain: "www.workbuddy.ai", ExpiresAt: exp,
	}, false)

	if err := config.Save(config.Config{FailoverSwitchActive: switchActive}); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var auths []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		auth := r.Header.Get("Authorization")
		mu.Lock()
		auths = append(auths, auth)
		mu.Unlock()
		if auth == "Bearer tok-intl-a" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"code":14000,"msg":"quota exceeded"}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, fmt.Sprintf(testSSE, "deepseek-v4.1-flash", "备用账号接管成功"))
	}))
	t.Cleanup(up.Close)

	srv.upstreamBaseFn = func() string { return up.URL }
	srv.intlCredFn = func(*variant.Probe) (usage.ProxyCredentials, error) {
		return usage.ProxyCredentials{Token: "tok-intl-a", UID: "uid-a"}, nil
	}
	seen := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), auths...)
	}
	return srv, p, seen
}

func activeAccountID(t *testing.T, p *variant.Probe) string {
	t.Helper()
	acc, err := credential.FindActiveAccount(p, variant.Intl)
	if err != nil || acc == nil {
		t.Fatalf("读取 active 账号失败：%v", err)
	}
	return acc.ID
}

// B 模式：只对本次请求换号，不修改 active 主账号。
func TestFailoverRequestOnlyKeepsActiveAccount(t *testing.T) {
	off := false
	srv, p, seen := setupFailoverPool(t, &off)

	rec := chatViaHandler(t, srv, "deepseek-v4.1-flash")
	if rec.Code != http.StatusOK {
		t.Fatalf("应换号重发成功，得到 %d：%s", rec.Code, rec.Body.String())
	}
	got := seen()
	if len(got) != 2 || got[0] != "Bearer tok-intl-a" || got[1] != "Bearer tok-intl-b" {
		t.Fatalf("应先用账号A再用账号B重发，实际 %v", got)
	}
	if id := activeAccountID(t, p); id != "acc-a" {
		t.Fatalf("B 模式不该改 active 主账号，实际 active=%s", id)
	}
	if cool, _ := credential.GetDefaultFailoverTracker().GetCooldown("acc-a"); !cool {
		t.Fatal("触发限流的账号A应进入冷却")
	}
}

// A 模式（默认）：换号成功后把备用账号激活为 active 主账号。
func TestFailoverSwitchActiveRestoresDefault(t *testing.T) {
	srv, p, seen := setupFailoverPool(t, nil)

	rec := chatViaHandler(t, srv, "deepseek-v4.1-flash")
	if rec.Code != http.StatusOK {
		t.Fatalf("应换号重发成功，得到 %d：%s", rec.Code, rec.Body.String())
	}
	got := seen()
	if len(got) != 2 || got[0] != "Bearer tok-intl-a" || got[1] != "Bearer tok-intl-b" {
		t.Fatalf("应先用账号A再用账号B重发，实际 %v", got)
	}
	if id := activeAccountID(t, p); id != "acc-b" {
		t.Fatalf("A 模式应把主账号切到 acc-b，实际 active=%s", id)
	}
	if cool, _ := credential.GetDefaultFailoverTracker().GetCooldown("acc-a"); !cool {
		t.Fatal("触发限流的账号A应进入冷却")
	}
}

// 14003 算力繁忙不是账号额度问题，不触发换号。
func TestFailoverSkipsModelBusy(t *testing.T) {
	env := newTestEnv(t, Options{})
	srv := env.srv
	p := srv.probe()
	exp := time.Now().Add(24 * time.Hour).UnixMilli()
	saveTestAccount(t, p, variant.Intl, credential.Account{
		ID: "acc-a", UID: "uid-a", Nickname: "账号A", Token: "tok-intl-a",
		Domain: "www.workbuddy.ai", ExpiresAt: exp,
	}, true)
	saveTestAccount(t, p, variant.Intl, credential.Account{
		ID: "acc-b", UID: "uid-b", Nickname: "账号B", Token: "tok-intl-b",
		Domain: "www.workbuddy.ai", ExpiresAt: exp,
	}, false)
	var n int
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"code":14003,"msg":"model busy"}`)
	}))
	defer up.Close()
	srv.upstreamBaseFn = func() string { return up.URL }
	srv.intlCredFn = func(*variant.Probe) (usage.ProxyCredentials, error) {
		return usage.ProxyCredentials{Token: "tok-intl-a", UID: "uid-a"}, nil
	}
	rec := chatViaHandler(t, srv, "deepseek-v4.1-flash")
	if rec.Code != http.StatusTooManyRequests || n != 1 {
		t.Fatalf("算力繁忙应原样回传且不换号，status=%d sends=%d", rec.Code, n)
	}
	if id := activeAccountID(t, p); id != "acc-a" {
		t.Fatalf("active 不应变化，实际 %s", id)
	}
}

// 单账号时不触发换号。
func TestFailoverSingleAccountStaysDirect(t *testing.T) {
	env := newTestEnv(t, Options{})
	srv := env.srv
	p := srv.probe()
	exp := time.Now().Add(24 * time.Hour).UnixMilli()
	saveTestAccount(t, p, variant.Intl, credential.Account{
		ID: "acc-a", UID: "uid-a", Nickname: "账号A", Token: "tok-intl-a",
		Domain: "www.workbuddy.ai", ExpiresAt: exp,
	}, true)
	var n int
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"code":14000,"msg":"quota exceeded"}`)
	}))
	defer up.Close()
	srv.upstreamBaseFn = func() string { return up.URL }
	srv.intlCredFn = func(*variant.Probe) (usage.ProxyCredentials, error) {
		return usage.ProxyCredentials{Token: "tok-intl-a", UID: "uid-a"}, nil
	}
	rec := chatViaHandler(t, srv, "deepseek-v4.1-flash")
	if rec.Code != http.StatusTooManyRequests || n != 1 {
		t.Fatalf("单账号应直接回传 429，status=%d sends=%d", rec.Code, n)
	}
}

// 设置接口：默认开启 A 模式，可切换为 B 模式（仅本次请求换号）。
func TestFailoverSwitchToggleAPI(t *testing.T) {
	env := newTestEnv(t, Options{})

	if cfg, err := config.Load(); err != nil || !config.FailoverSwitchActiveOn(cfg) {
		t.Fatalf("默认应开启自动切换主账号：cfg=%+v err=%v", cfg, err)
	}
	res := env.do(t, http.MethodPost, "/api/failover-switch-toggle", `{"enabled":false}`, true)
	if res.code != http.StatusOK {
		t.Fatalf("关闭开关应 200，得到 %d: %s", res.code, res.body)
	}
	cfg, err := config.Load()
	if err != nil || cfg.FailoverSwitchActive == nil || *cfg.FailoverSwitchActive {
		t.Fatalf("关闭后配置应为 false：%+v err=%v", cfg.FailoverSwitchActive, err)
	}
	res = env.do(t, http.MethodPost, "/api/failover-switch-toggle", `{"enabled":true}`, true)
	if res.code != http.StatusOK {
		t.Fatalf("开启开关应 200，得到 %d: %s", res.code, res.body)
	}
	cfg, err = config.Load()
	if err != nil || cfg.FailoverSwitchActive == nil || !*cfg.FailoverSwitchActive {
		t.Fatalf("开启后配置应为 true：%+v err=%v", cfg.FailoverSwitchActive, err)
	}
	if res := env.do(t, http.MethodPost, "/api/failover-switch-toggle", `{}`, true); res.code != http.StatusBadRequest {
		t.Fatalf("缺少 enabled 应 400，得到 %d", res.code)
	}
}
