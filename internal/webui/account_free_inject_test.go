package webui

import (
	"errors"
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

func TestAccountInjectFreeModelsAcrossIntlAccounts(t *testing.T) {
	env := newTestEnv(t, Options{})
	srv := env.srv
	p := srv.probe()
	// 这一轮没有活跃国际模型/自备提供方：验证"只有账号模型"也能注入。
	srv.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount {
		return map[string]*usage.LiveAccount{}
	}

	exp := time.Now().Add(48 * time.Hour).UnixMilli()
	saveTestAccount(t, p, variant.CN, credential.Account{
		ID: "acc_cn_main", UID: "uid-cn", Nickname: "国内主号", Token: "cn-tok",
		Domain: "www.codebuddy.cn", ExpiresAt: exp,
	}, true)
	// 多个国际号：A/B 可用，bad 读取失败（应保留原勾选）。
	saveTestAccount(t, p, variant.Intl, credential.Account{
		ID: "acc_intl_a", UID: "uid-a", Nickname: "国际A", Token: "intl-a",
		Domain: "www.workbuddy.ai", ExpiresAt: exp,
	}, true)
	saveTestAccount(t, p, variant.Intl, credential.Account{
		ID: "acc_intl_b", UID: "uid-b", Nickname: "国际B", Token: "intl-b",
		Domain: "www.workbuddy.ai", ExpiresAt: exp,
	}, false)
	saveTestAccount(t, p, variant.Intl, credential.Account{
		ID: "acc_intl_bad", UID: "uid-bad", Nickname: "国际坏号", Token: "intl-bad",
		Domain: "www.workbuddy.ai", ExpiresAt: exp,
	}, false)

	if err := config.Save(config.Config{
		AccountModelSelections: map[string][]string{"intl:acc_intl_bad": {"kept-model"}},
	}); err != nil {
		t.Fatalf("预置配置失败: %v", err)
	}

	srv.accountLiveFn = func(side variant.ID, acc credential.Account, force bool) (*usage.LiveAccount, error) {
		if side != variant.Intl {
			return &usage.LiveAccount{OK: false, Err: "不应读取非国际侧账号"}, nil
		}
		switch acc.ID {
		case "acc_intl_bad":
			return nil, errors.New("令牌已过期")
		case "acc_intl_a":
			return &usage.LiveAccount{OK: true, Models: []usage.LiveModel{
				{ID: "hy4free", Name: "Hy4 Free", FreeNow: true},
				{ID: "step-free", Name: "Step Free", FreeNow: true},
				{ID: "gpt-paid", Name: "GPT Paid", Rate: 2},
				{ID: "pro-free", Name: "Pro Free", FreeNow: true, Locked: true, TierBadge: "Pro Only"},
				{ID: "video-free", Name: "Video Free", FreeNow: true},
			}}, nil
		case "acc_intl_b":
			return &usage.LiveAccount{OK: true, Models: []usage.LiveModel{
				{ID: "glm-free", Name: "GLM Free", FreeNow: true},
			}}, nil
		}
		return &usage.LiveAccount{OK: false, Err: "未知账号"}, nil
	}

	// 空 body：默认处理国际版。
	res := env.do(t, http.MethodPost, "/api/accounts/inject-free-models", `{}`, true)
	if res.code != http.StatusOK {
		t.Fatalf("一键注入应 200，得到 %d: %s", res.code, res.body)
	}
	var out struct {
		OK        bool                    `json:"ok"`
		Side      string                  `json:"side"`
		Accounts  []accountFreeInjectView `json:"accounts"`
		FreeCount int                     `json:"freeCount"`
		Added     int                     `json:"added"`
		Note      string                  `json:"note"`
		SyncErr   string                  `json:"syncErr"`
	}
	res.decode(t, &out)
	if !out.OK || out.Side != "intl" {
		t.Fatalf("响应不对: %+v", out)
	}
	if out.FreeCount != 3 {
		t.Errorf("应勾选 3 个限免模型（排除付费/锁档/媒体），得到 %d: %+v", out.FreeCount, out.Accounts)
	}
	if out.SyncErr != "" {
		t.Fatalf("同步注入失败: %s", out.SyncErr)
	}
	if len(out.Accounts) != 3 {
		t.Fatalf("应返回 3 个国际账号结果，得到 %d", len(out.Accounts))
	}
	views := map[string]accountFreeInjectView{}
	for _, v := range out.Accounts {
		views[v.ID] = v
	}
	if v := views["acc_intl_a"]; !v.OK || strings.Join(v.Free, ",") != "hy4free,step-free" {
		t.Errorf("账号 A 结果不对: %+v", v)
	}
	if v := views["acc_intl_b"]; !v.OK || strings.Join(v.Free, ",") != "glm-free" {
		t.Errorf("账号 B 结果不对: %+v", v)
	}
	if v := views["acc_intl_bad"]; v.OK || v.Err == "" {
		t.Errorf("读取失败的账号应带错误且不标 OK: %+v", v)
	}
	if !strings.Contains(out.Note, "2 个账号") || !strings.Contains(out.Note, "3 个限免模型") {
		t.Errorf("提示语应汇总账号与模型数，得到 %q", out.Note)
	}

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("读取配置失败: %v", err)
	}
	if got := cfg.AccountModelSelections["intl:acc_intl_a"]; len(got) != 2 || got[0] != "hy4free" || got[1] != "step-free" {
		t.Errorf("账 A 勾选应替换为当前限免清单，得到 %v", got)
	}
	if got := cfg.AccountModelSelections["intl:acc_intl_b"]; len(got) != 1 || got[0] != "glm-free" {
		t.Errorf("账号 B 勾选应替换为当前限免清单，得到 %v", got)
	}
	if got := cfg.AccountModelSelections["intl:acc_intl_bad"]; len(got) != 1 || got[0] != "kept-model" {
		t.Errorf("读取失败的账号应保留原勾选，得到 %v", got)
	}
	if _, exists := cfg.AccountModelSelections["cn:acc_cn_main"]; exists {
		t.Errorf("国内账号不应被国际版一键注入改动")
	}

	raw, err := os.ReadFile(filepath.Join(p.DataDir(variant.CN), "models.json"))
	if err != nil {
		t.Fatalf("应写入 models.json: %v", err)
	}
	text := string(raw)
	for _, want := range []string{
		custommodels.AccountEntryID("intl", "acc_intl_a", "hy4free"),
		custommodels.AccountEntryID("intl", "acc_intl_a", "step-free"),
		custommodels.AccountEntryID("intl", "acc_intl_b", "glm-free"),
	} {
		if !strings.Contains(text, want) {
			t.Errorf("models.json 缺少 %s：%s", want, text)
		}
	}
	for _, unwanted := range []string{
		custommodels.AccountEntryID("intl", "acc_intl_a", "gpt-paid"),
		custommodels.AccountEntryID("intl", "acc_intl_a", "pro-free"),
		custommodels.AccountEntryID("intl", "acc_intl_a", "video-free"),
	} {
		if strings.Contains(text, unwanted) {
			t.Errorf("models.json 不应包含非限免/锁档/媒体模型 %s：%s", unwanted, text)
		}
	}

	// 非法 side 应 400。
	if bad := env.do(t, http.MethodPost, "/api/accounts/inject-free-models", `{"side":"xx"}`, true); bad.code != http.StatusBadRequest {
		t.Errorf("非法 side 应 400，得到 %d: %s", bad.code, bad.body)
	}
}

func TestInjectCustomModelsCoversAllIntlAccounts(t *testing.T) {
	env := newTestEnv(t, Options{})
	srv := env.srv
	p := srv.probe()
	srv.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount {
		return map[string]*usage.LiveAccount{}
	}
	exp := time.Now().Add(48 * time.Hour).UnixMilli()
	saveTestAccount(t, p, variant.CN, credential.Account{
		ID: "acc_cn_main", UID: "uid-cn", Nickname: "国内主号", Token: "cn-tok",
		Domain: "www.codebuddy.cn", ExpiresAt: exp,
	}, true)
	for _, id := range []string{"acc_intl_a", "acc_intl_b"} {
		saveTestAccount(t, p, variant.Intl, credential.Account{
			ID: id, UID: "uid-" + id, Nickname: id, Token: "tok-" + id,
			Domain: "www.workbuddy.ai", ExpiresAt: exp,
		}, id == "acc_intl_a")
	}
	srv.accountLiveFn = func(side variant.ID, acc credential.Account, force bool) (*usage.LiveAccount, error) {
		if acc.ID == "acc_intl_a" {
			return &usage.LiveAccount{OK: true, Models: []usage.LiveModel{
				{ID: "hy4free", Name: "Hy4 Free", FreeNow: true},
				{ID: "paid-one", Name: "Paid", Rate: 2},
			}}, nil
		}
		return &usage.LiveAccount{OK: true, Models: []usage.LiveModel{
			{ID: "glm-free", Name: "GLM Free", FreeNow: true},
			{ID: "video-free", Name: "Video Free", FreeNow: true},
		}}, nil
	}

	res := env.do(t, http.MethodPost, "/api/inject-custom-models", `{}`, true)
	if res.code != http.StatusOK {
		t.Fatalf("一键注入应 200，得到 %d: %s", res.code, res.body)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("读取配置失败: %v", err)
	}
	if got := cfg.AccountModelSelections["intl:acc_intl_a"]; len(got) != 1 || got[0] != "hy4free" {
		t.Errorf("国际账号 A 应勾选其限免模型，得到 %v", got)
	}
	if got := cfg.AccountModelSelections["intl:acc_intl_b"]; len(got) != 1 || got[0] != "glm-free" {
		t.Errorf("国际账号 B 应勾选其限免模型，得到 %v", got)
	}
	raw, err := os.ReadFile(filepath.Join(p.DataDir(variant.CN), "models.json"))
	if err != nil {
		t.Fatalf("应写入 models.json: %v", err)
	}
	text := string(raw)
	for _, want := range []string{
		custommodels.AccountEntryID("intl", "acc_intl_a", "hy4free"),
		custommodels.AccountEntryID("intl", "acc_intl_b", "glm-free"),
	} {
		if !strings.Contains(text, want) {
			t.Errorf("models.json 缺少 %s：%s", want, text)
		}
	}
	for _, unwanted := range []string{
		custommodels.AccountEntryID("intl", "acc_intl_a", "paid-one"),
		custommodels.AccountEntryID("intl", "acc_intl_b", "video-free"),
	} {
		if strings.Contains(text, unwanted) {
			t.Errorf("models.json 不应包含非限免/媒体模型 %s：%s", unwanted, text)
		}
	}
}
