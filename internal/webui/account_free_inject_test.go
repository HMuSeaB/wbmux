package webui

import (
	"net/http"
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

// 钉住用户反馈：不再自动注入国际限免模型（wbmux-intl-*），也不自动勾选 hy4flash-free；
// 只注入用户手动勾选的账号模型，且旧的多余 wbmux-intl-* 条目会被清掉。
func TestSyncIntoStripsLegacyIntlFreeAndKeepsManualAccounts(t *testing.T) {
	env := newTestEnv(t, Options{})
	srv := env.srv
	p := srv.probe()
	exp := time.Now().Add(48 * time.Hour).UnixMilli()

	srv.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount {
		return map[string]*usage.LiveAccount{
			string(variant.Intl): {OK: true, Models: []usage.LiveModel{
				{ID: "hy4flash-free", Name: "Hy4 flash", FreeNow: true},
				{ID: "deepseek-v4.1-flash", Name: "DeepSeek-V4.1-Flash", FreeNow: true},
			}},
		}
	}
	saveTestAccount(t, p, variant.CN, credential.Account{
		ID: "acc_cn_main", UID: "uid-cn", Nickname: "国内主号", Token: "cn-main",
		Domain: "www.codebuddy.cn", ExpiresAt: exp,
	}, true)
	saveTestAccount(t, p, variant.CN, credential.Account{
		ID: "acc_cn_other", UID: "uid-cn2", Nickname: "国内副号", Token: "cn-other",
		Domain: "www.codebuddy.cn", ExpiresAt: exp,
	}, false)
	srv.accountLiveFn = func(side variant.ID, acc credential.Account, force bool) (*usage.LiveAccount, error) {
		return &usage.LiveAccount{OK: true, Models: []usage.LiveModel{
			{ID: "deepseek-v4.1-flash", Name: "DeepSeek-V4.1-Flash"},
			{ID: "hy4flash-free", Name: "Hy4 flash", FreeNow: true},
		}}, nil
	}
	if err := config.Save(config.Config{
		AccountModelSelections: map[string][]string{"cn:acc_cn_other": {"deepseek-v4.1-flash"}},
	}); err != nil {
		t.Fatalf("预置配置失败: %v", err)
	}
	mp := filepath.Join(p.DataDir(variant.CN), "models.json")
	seed := `{"models":[` +
		`{"id":"wbmux-intl-hy4flash-free","name":"Hy4 flash（国际免费）"},` +
		`{"id":"wbmux-intl-deepseek-v4.1-flash","name":"Deepseek-V4.1-Flash（国际免费）"},` +
		`{"id":"user-model","name":"用户自己的模型"}]}`
	if err := os.MkdirAll(filepath.Dir(mp), 0o755); err != nil {
		t.Fatalf("创建目录失败: %v", err)
	}
	if err := os.WriteFile(mp, []byte(seed), 0o644); err != nil {
		t.Fatalf("预置 models.json 失败: %v", err)
	}

	res := env.do(t, http.MethodPost, "/api/inject-custom-models", `{}`, true)
	if res.code != http.StatusOK {
		t.Fatalf("同步应 200，得到 %d: %s", res.code, res.body)
	}
	raw, err := os.ReadFile(mp)
	if err != nil {
		t.Fatalf("读取 models.json 失败: %v", err)
	}
	text := string(raw)
	for _, unwanted := range []string{
		custommodels.IDPrefix + "hy4flash-free",
		custommodels.IDPrefix + "deepseek-v4.1-flash",
		custommodels.AccountEntryID("cn", "acc_cn_other", "hy4flash-free"),
	} {
		if strings.Contains(text, unwanted) {
			t.Errorf("models.json 不应包含自动注入/未勾选条目 %s：%s", unwanted, text)
		}
	}
	for _, want := range []string{
		custommodels.AccountEntryID("cn", "acc_cn_other", "deepseek-v4.1-flash"),
		"user-model",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("models.json 缺少 %s：%s", want, text)
		}
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("读取配置失败: %v", err)
	}
	if got := cfg.AccountModelSelections["cn:acc_cn_other"]; len(got) != 1 || got[0] != "deepseek-v4.1-flash" {
		t.Errorf("手动勾选不应被改写，得到 %v", got)
	}
	if _, exists := cfg.AccountModelSelections["cn:acc_cn_main"]; exists {
		t.Errorf("不应自动为主账号勾选模型")
	}
}

func TestInjectCustomModelsDoesNotAutoSelectFree(t *testing.T) {
	env := newTestEnv(t, Options{})
	srv := env.srv
	p := srv.probe()
	exp := time.Now().Add(48 * time.Hour).UnixMilli()

	srv.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount {
		return map[string]*usage.LiveAccount{
			string(variant.Intl): {OK: true, Models: []usage.LiveModel{
				{ID: "hy4flash-free", Name: "Hy4 flash", FreeNow: true},
			}},
		}
	}
	saveTestAccount(t, p, variant.CN, credential.Account{
		ID: "acc_cn_main", UID: "uid-cn", Nickname: "国内主号", Token: "cn-main",
		Domain: "www.codebuddy.cn", ExpiresAt: exp,
	}, true)
	saveTestAccount(t, p, variant.Intl, credential.Account{
		ID: "acc_intl_a", UID: "uid-intl", Nickname: "国际A", Token: "intl-a",
		Domain: "www.workbuddy.ai", ExpiresAt: exp,
	}, true)
	srv.accountLiveFn = func(side variant.ID, acc credential.Account, force bool) (*usage.LiveAccount, error) {
		return &usage.LiveAccount{OK: true, Models: []usage.LiveModel{
			{ID: "hy4flash-free", Name: "Hy4 flash", FreeNow: true},
		}}, nil
	}

	res := env.do(t, http.MethodPost, "/api/inject-custom-models", `{}`, true)
	if res.code != http.StatusOK {
		t.Fatalf("同步应 200，得到 %d: %s", res.code, res.body)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("读取配置失败: %v", err)
	}
	if len(cfg.AccountModelSelections) != 0 {
		t.Errorf("不应自动勾选任何账号模型，得到 %v", cfg.AccountModelSelections)
	}
	mp := filepath.Join(p.DataDir(variant.CN), "models.json")
	if raw, err := os.ReadFile(mp); err == nil && strings.Contains(string(raw), "wbmux-") {
		t.Errorf("无手动勾选时不应注入任何 wbmux 条目：%s", string(raw))
	}
}

func TestManualAccountSelectionInjectsOnlyChosenModel(t *testing.T) {
	env := newTestEnv(t, Options{})
	srv := env.srv
	p := srv.probe()
	exp := time.Now().Add(48 * time.Hour).UnixMilli()
	srv.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount {
		return map[string]*usage.LiveAccount{}
	}
	saveTestAccount(t, p, variant.CN, credential.Account{
		ID: "acc_cn_main", UID: "uid-cn", Nickname: "国内主号", Token: "cn-main",
		Domain: "www.codebuddy.cn", ExpiresAt: exp,
	}, true)
	saveTestAccount(t, p, variant.CN, credential.Account{
		ID: "acc_cn_other", UID: "uid-cn2", Nickname: "国内副号", Token: "cn-other",
		Domain: "www.codebuddy.cn", ExpiresAt: exp,
	}, false)
	srv.accountLiveFn = func(side variant.ID, acc credential.Account, force bool) (*usage.LiveAccount, error) {
		return &usage.LiveAccount{OK: true, Models: []usage.LiveModel{
			{ID: "deepseek-v4.1-flash", Name: "DeepSeek-V4.1-Flash"},
			{ID: "hy4flash-free", Name: "Hy4 flash", FreeNow: true},
		}}, nil
	}

	res := env.do(t, http.MethodPost, "/api/accounts/model-selection",
		`{"side":"cn","id":"acc_cn_other","selected":["deepseek-v4.1-flash"]}`, true)
	if res.code != http.StatusOK {
		t.Fatalf("保存勾选应 200，得到 %d: %s", res.code, res.body)
	}
	raw, err := os.ReadFile(filepath.Join(p.DataDir(variant.CN), "models.json"))
	if err != nil {
		t.Fatalf("应写入 models.json: %v", err)
	}
	text := string(raw)
	if !strings.Contains(text, custommodels.AccountEntryID("cn", "acc_cn_other", "deepseek-v4.1-flash")) {
		t.Errorf("models.json 缺少手动勾选的条目：%s", text)
	}
	for _, unwanted := range []string{
		"hy4flash-free",
		custommodels.IDPrefix + "deepseek-v4.1-flash",
	} {
		if strings.Contains(text, unwanted) {
			t.Errorf("models.json 不应包含未勾选/自动注入条目 %s：%s", unwanted, text)
		}
	}
}

func TestAccountInjectFreeRouteRemoved(t *testing.T) {
	env := newTestEnv(t, Options{})
	res := env.do(t, http.MethodPost, "/api/accounts/inject-free-models", `{"side":"all"}`, true)
	if res.code != http.StatusNotFound {
		t.Errorf("一键注入限免接口应已移除（404），得到 %d: %s", res.code, res.body)
	}
}
