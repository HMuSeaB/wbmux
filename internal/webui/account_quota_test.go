package webui

import (
	"errors"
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
	// 不写全局 liveCache：本包其他用例可能读默认快照。
	srv.storeLiveAccountFn = func(variant.ID, *usage.LiveAccount) {}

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

	// 这个用例只验额度汇总；逐张赠送卡到期明细走单独用例，这里打桩为空，
	// 避免拿假 token 真打官方接口。
	srv.freeCardsForAccountFn = func(variant.ID, credential.Account, []string) ([]usage.FreeCard, error) {
		return nil, nil
	}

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

func TestAccountsQuotaIncludesBonusCardExpiry(t *testing.T) {
	env := newTestEnv(t, Options{})
	srv := env.srv
	p := srv.probe()
	srv.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount {
		return map[string]*usage.LiveAccount{}
	}
	// 不写全局 liveCache：本包其他用例可能读默认快照。
	srv.storeLiveAccountFn = func(variant.ID, *usage.LiveAccount) {}

	exp := time.Now().Add(48 * time.Hour).UnixMilli()
	saveTestAccount(t, p, variant.Intl, credential.Account{
		ID: "acc_bonus", UID: "uid-bonus", Nickname: "赠送包账号", Token: "tok-bonus",
		Domain: "www.workbuddy.ai", ExpiresAt: exp,
	}, true)

	srv.accountLiveFn = func(side variant.ID, acc credential.Account, force bool) (*usage.LiveAccount, error) {
		return &usage.LiveAccount{
			OK: true,
			Packages: []usage.LivePackage{
				{Code: "sub-code", Kind: "subscription", Total: 100, Remain: 0, CycleEndTime: "2026-12-31 23:59:59"},
				{Code: "bonus-code-a", Kind: "bonus", Total: 50, Remain: 25, Unit: "credits"},
			},
		}, nil
	}

	endMs := time.Date(2026, 12, 31, 23, 59, 59, 0, time.Local).UnixMilli()
	var calls int
	var gotCodes []string
	srv.freeCardsForAccountFn = func(side variant.ID, acc credential.Account, codes []string) ([]usage.FreeCard, error) {
		calls++
		gotCodes = append([]string(nil), codes...)
		if side != variant.Intl || acc.ID != "acc_bonus" {
			t.Errorf("应按账号凭据拉取，得到 side=%s acc=%s", side, acc.ID)
		}
		return []usage.FreeCard{
			{Code: "bonus-code-a", Total: 25, Remain: 25, CycleEnd: "2026-12-31 23:59:59", EndMs: endMs},
			{Code: "bonus-code-a", Total: 25, Remain: 0, CycleEnd: "2026-12-31 23:59:59", EndMs: endMs},
		}, nil
	}

	res := env.do(t, http.MethodGet, "/api/accounts/quota", "", true)
	if res.code != http.StatusOK {
		t.Fatalf("查询失败 %d: %s", res.code, res.body)
	}
	var out struct {
		Accounts []accountQuotaView `json:"accounts"`
	}
	res.decode(t, &out)
	if len(out.Accounts) != 1 {
		t.Fatalf("应返回 1 个账号，得到 %d", len(out.Accounts))
	}
	v := out.Accounts[0]
	if len(gotCodes) != 1 || gotCodes[0] != "bonus-code-a" {
		t.Errorf("只应为 bonus 包拉明细，得到 codes=%v", gotCodes)
	}
	if v.CardsErr != "" || len(v.Cards) != 2 || v.Cards[0].EndMs != endMs || v.Cards[0].CycleEnd != "2026-12-31 23:59:59" {
		t.Errorf("赠送包逐张到期明细未正确返回: %+v cardsErr=%q", v.Cards, v.CardsErr)
	}

	// 5 分钟缓存内不重复打上游。
	if r2 := env.do(t, http.MethodGet, "/api/accounts/quota", "", true); r2.code != http.StatusOK {
		t.Fatalf("缓存命中请求失败 %d", r2.code)
	}
	if calls != 1 {
		t.Errorf("缓存期内不应再次拉取明细，实际调用 %d 次", calls)
	}
	// refresh=1 绕过缓存；刷新失败时沿用旧缓存（不把到期时间抹掉）。
	srv.freeCardsForAccountFn = func(variant.ID, credential.Account, []string) ([]usage.FreeCard, error) {
		calls++
		return nil, errors.New("upstream down")
	}
	res3 := env.do(t, http.MethodGet, "/api/accounts/quota?refresh=1", "", true)
	if res3.code != http.StatusOK {
		t.Fatalf("强制刷新失败 %d: %s", res3.code, res3.body)
	}
	res3.decode(t, &out)
	if calls != 2 {
		t.Errorf("refresh=1 应绕过缓存重拉，实际调用 %d 次", calls)
	}
	if len(out.Accounts[0].Cards) != 2 || out.Accounts[0].CardsErr != "" {
		t.Errorf("刷新失败应沿用旧缓存: %+v err=%q", out.Accounts[0].Cards, out.Accounts[0].CardsErr)
	}
}

// TestAccountsQuotaForceRefreshSyncsPanel 守住主面板与小面板的一致性：
// refresh=1 强制刷新后，主账号的最新实时数据要写回共享快照（面板额度段
// 读 LiveAccountsCached），刚拉到的逐张卡明细也要直接写回面板卡缓存——
// 面板下一轮轮询直接命中，不再为同一份数据重拉一次 77KB 的明细接口
// （2026-12-31 用户：主面板 3,113.44/3,898、小面板 684/3,798）。
func TestAccountsQuotaForceRefreshSyncsPanel(t *testing.T) {
	env := newTestEnv(t, Options{})
	srv := env.srv
	p := srv.probe()
	srv.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount {
		return map[string]*usage.LiveAccount{}
	}
	// 不写全局 liveCache：本包其他用例可能读默认快照。
	srv.storeLiveAccountFn = func(variant.ID, *usage.LiveAccount) {}

	exp := time.Now().Add(48 * time.Hour).UnixMilli()
	saveTestAccount(t, p, variant.CN, credential.Account{
		ID: "acc_cn_main", UID: "uid-cn-main", Nickname: "国内主号", Token: "cn-main-tok",
		Domain: "www.codebuddy.cn", ExpiresAt: exp,
	}, true)
	saveTestAccount(t, p, variant.CN, credential.Account{
		ID: "acc_cn_alt", UID: "uid-cn-alt", Nickname: "国内备用", Token: "cn-alt-tok",
		Domain: "www.codebuddy.cn", ExpiresAt: exp,
	}, false)
	saveTestAccount(t, p, variant.Intl, credential.Account{
		ID: "acc_intl_main", UID: "uid-intl-main", Nickname: "国际主号", Token: "intl-main-tok",
		Domain: "www.workbuddy.ai", ExpiresAt: exp,
	}, true)

	srv.freeCardsForAccountFn = func(side variant.ID, acc credential.Account, codes []string) ([]usage.FreeCard, error) {
		return []usage.FreeCard{
			{Code: "bonus-a", Total: 3798, Remain: 3113.44, Used: 684.56, CycleEnd: "2027-01-02 14:55:18"},
		}, nil
	}
	srv.accountLiveFn = func(side variant.ID, acc credential.Account, force bool) (*usage.LiveAccount, error) {
		return &usage.LiveAccount{
			OK:  true,
			UID: acc.UID,
			Packages: []usage.LivePackage{
				{Code: "bonus-a", Kind: "bonus", Total: 3798, Remain: 3113.44, Unit: "credits"},
			},
		}, nil
	}

	var mu sync.Mutex
	var stored []string // side:uid
	srv.storeLiveAccountFn = func(id variant.ID, acc *usage.LiveAccount) {
		mu.Lock()
		stored = append(stored, string(id)+":"+acc.UID)
		mu.Unlock()
	}

	// 旧的包级卡缓存：非强制请求不应动它；强制刷新应把它替换成刚拉到的新卡。
	freeCardsCache.mu.Lock()
	savedByKey := freeCardsCache.byKey
	freeCardsCache.byKey = map[string]freeCardsEntry{
		"cn|uid-cn-main|bonus-a": {at: time.Now(), cards: []usage.FreeCard{{Code: "bonus-a", Total: 1, Remain: 1}}},
	}
	freeCardsCache.mu.Unlock()
	t.Cleanup(func() {
		freeCardsCache.mu.Lock()
		freeCardsCache.byKey = savedByKey
		freeCardsCache.mu.Unlock()
	})

	// 非强制请求不写回快照、也不改面板卡缓存。
	if res := env.do(t, http.MethodGet, "/api/accounts/quota", "", true); res.code != http.StatusOK {
		t.Fatalf("额度查询应 200，得到 %d: %s", res.code, res.body)
	}
	mu.Lock()
	nBefore := len(stored)
	mu.Unlock()
	if nBefore != 0 {
		t.Errorf("非强制查询不应写回面板快照，得到 %v", stored)
	}
	freeCardsCache.mu.Lock()
	oldEntry, stillCached := freeCardsCache.byKey["cn|uid-cn-main|bonus-a"]
	freeCardsCache.mu.Unlock()
	if !stillCached || len(oldEntry.cards) != 1 || oldEntry.cards[0].Remain != 1 {
		t.Errorf("非强制查询不应改动面板卡缓存，得到 %+v", oldEntry)
	}

	// refresh=1：只把两侧主账号写回快照，备用账号不写；主账号卡缓存写回新卡。
	if res := env.do(t, http.MethodGet, "/api/accounts/quota?refresh=1", "", true); res.code != http.StatusOK {
		t.Fatalf("强制刷新应 200，得到 %d: %s", res.code, res.body)
	}
	mu.Lock()
	got := append([]string(nil), stored...)
	mu.Unlock()
	wantStored := map[string]bool{"cn:uid-cn-main": true, "intl:uid-intl-main": true}
	if len(got) != 2 {
		t.Errorf("应只写回两侧主账号快照（不含备用账号），得到 %v", got)
	}
	for _, k := range got {
		if !wantStored[k] {
			t.Errorf("不应写回非主账号或多余数据：%v", got)
		}
	}
	freeCardsCache.mu.Lock()
	cnEntry, hasCN := freeCardsCache.byKey["cn|uid-cn-main|bonus-a"]
	_, hasIntl := freeCardsCache.byKey["intl|uid-intl-main|bonus-a"]
	freeCardsCache.mu.Unlock()
	if !hasCN || len(cnEntry.cards) != 1 || cnEntry.cards[0].Remain != 3113.44 {
		t.Errorf("强制刷新应把主账号新卡写回面板缓存，得到 %+v", cnEntry)
	}
	if !hasIntl {
		t.Error("强制刷新应同时写回国际主账号的卡缓存")
	}
}
