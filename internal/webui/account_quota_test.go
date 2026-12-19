package webui

import (
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/usage"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

func TestAccountsQuotaListsAllAccounts(t *testing.T) {
	env := newTestEnv(t, Options{})
	srv := env.srv
	p := srv.probe()
	srv.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount {
		return map[string]*usage.LiveAccount{}
	}

	exp := time.Now().Add(48 * time.Hour).UnixMilli()
	saveTestAccount(t, p, variant.CN, credential.Account{
		ID: "acc_cn_main", UID: "uid-cn-main", Nickname: "国内主号", Token: "cn-main-tok",
		Domain: "www.codebuddy.cn", ExpiresAt: exp,
	}, true)
	saveTestAccount(t, p, variant.CN, credential.Account{
		ID: "acc_cn_alt", UID: "uid-cn-alt", Nickname: "国内备用", Token: "cn-alt-tok",
		RefreshToken: "cn-alt-refresh", Domain: "www.codebuddy.cn", ExpiresAt: exp,
	}, false)
	saveTestAccount(t, p, variant.Intl, credential.Account{
		ID: "acc_intl_main", UID: "uid-intl-main", Nickname: "国际主号", Token: "intl-main-tok",
		Domain: "www.workbuddy.ai", ExpiresAt: exp,
	}, true)
	saveTestAccount(t, p, variant.Intl, credential.Account{
		ID: "acc_intl_alt", UID: "uid-intl-alt", Nickname: "国际备用", Token: "intl-alt-tok",
		Domain: "www.workbuddy.ai", ExpiresAt: exp,
	}, false)

	var mu sync.Mutex
	var forces []bool
	srv.accountLiveFn = func(side variant.ID, acc credential.Account, force bool) (*usage.LiveAccount, error) {
		mu.Lock()
		forces = append(forces, force)
		mu.Unlock()
		return &usage.LiveAccount{
			OK:       true,
			Nickname: acc.Nickname,
			UID:      acc.UID,
			Packages: []usage.LivePackage{
				{Code: "pkg-abcdef123456", Name: "月度订阅包", Unit: "点", Total: 2000, Remain: 1500, Kind: "subscription"},
				{Code: "pkg-bonus-999", Name: "赠送包", Unit: "点", Total: 500, Remain: 100, Kind: "bonus"},
			},
			Models: []usage.LiveModel{
				{ID: "deepseek-v3", Name: "DeepSeek V3"},
				{ID: "free-model", Name: "Free", FreeNow: true},
			},
		}, nil
	}

	res := env.do(t, http.MethodGet, "/api/accounts/quota", "", true)
	if res.code != http.StatusOK {
		t.Fatalf("所有账号额度应 200，得到 %d: %s", res.code, res.body)
	}
	var out struct {
		Accounts []accountQuotaView `json:"accounts"`
		Count    int                `json:"count"`
	}
	res.decode(t, &out)
	if out.Count != 4 || len(out.Accounts) != 4 {
		t.Fatalf("应返回 4 个账号的额度，得到 count=%d len=%d", out.Count, len(out.Accounts))
	}
	// 排序：国内在前（主账号优先），国际在后（主账号优先）。
	wantOrder := []string{"acc_cn_main", "acc_cn_alt", "acc_intl_main", "acc_intl_alt"}
	for i, want := range wantOrder {
		if out.Accounts[i].ID != want {
			t.Errorf("第 %d 个账号应为 %s，得到 %s", i, want, out.Accounts[i].ID)
		}
	}
	main := out.Accounts[0]
	if !main.IsMain || !main.OK || main.Remain != 1600 || main.Total != 2500 {
		t.Errorf("国内主账号额度汇总不对: %+v", main)
	}
	if main.ModelCount != 2 || main.FreeModelCount != 1 || len(main.Packages) != 2 {
		t.Errorf("国内主账号模型/积分包统计不对: %+v", main)
	}
	alt := out.Accounts[1]
	if !alt.HasRefreshToken {
		t.Errorf("国内备用账号应标记有 RefreshToken: %+v", alt)
	}
	if alt.Active || alt.IsMain {
		t.Errorf("备用账号不应标记为主账号: %+v", alt)
	}
	intl := out.Accounts[2]
	if intl.Side != "intl" || !intl.OK || intl.Remain != 1600 || intl.Total != 2500 {
		t.Errorf("国际主账号额度汇总不对: %+v", intl)
	}

	// 第二次请求复用 5 分钟缓存；refresh=1 时强制刷新。
	mu.Lock()
	before := len(forces)
	mu.Unlock()
	if res2 := env.do(t, http.MethodGet, "/api/accounts/quota", "", true); res2.code != http.StatusOK {
		t.Fatalf("缓存命中的额度查询应 200，得到 %d", res2.code)
	}
	mu.Lock()
	afterCached := len(forces)
	mu.Unlock()
	if afterCached != before {
		t.Errorf("缓存期内不应再次拉取，调用次数 %d → %d", before, afterCached)
	}
	if res3 := env.do(t, http.MethodGet, "/api/accounts/quota?refresh=1", "", true); res3.code != http.StatusOK {
		t.Fatalf("强制刷新额度查询应 200，得到 %d", res3.code)
	}
	mu.Lock()
	sawForce := false
	for _, f := range forces[afterCached:] {
		if f {
			sawForce = true
		}
	}
	mu.Unlock()
	if !sawForce {
		t.Error("refresh=1 时应强制拉取账号实时额度")
	}
}
