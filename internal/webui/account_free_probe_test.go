package webui

import (
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/usage"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

func TestAccountsProbeFreeAllAccounts(t *testing.T) {
	env := newTestEnv(t, Options{})
	srv := env.srv
	p := srv.probe()
	srv.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount {
		return map[string]*usage.LiveAccount{}
	}
	srv.domesticEndpointFn = func() string { return "http://cn.example" }
	srv.upstreamBaseFn = func() string { return "http://intl.example" }

	exp := time.Now().Add(48 * time.Hour).UnixMilli()
	saveTestAccount(t, p, variant.CN, credential.Account{
		ID: "acc_cn_main", UID: "uid-cn-main", Nickname: "国内主号", Token: "tok-cn-main",
		Domain: "www.codebuddy.cn", ExpiresAt: exp,
	}, true)
	saveTestAccount(t, p, variant.CN, credential.Account{
		ID: "acc_cn_alt", UID: "uid-cn-alt", Nickname: "国内备用", Token: "tok-cn-alt",
		Domain: "www.codebuddy.cn", ExpiresAt: exp,
	}, false)
	saveTestAccount(t, p, variant.Intl, credential.Account{
		ID: "acc_intl_main", UID: "uid-intl-main", Nickname: "国际主号", Token: "tok-intl-main",
		Domain: "www.workbuddy.ai", ExpiresAt: exp,
	}, true)
	saveTestAccount(t, p, variant.Intl, credential.Account{
		ID: "acc_intl_alt", UID: "uid-intl-alt", Nickname: "国际备用", Token: "tok-intl-alt",
		Domain: "www.workbuddy.ai", ExpiresAt: exp,
	}, false)

	srv.accountLiveFn = func(side variant.ID, acc credential.Account, force bool) (*usage.LiveAccount, error) {
		switch string(side) + ":" + acc.ID {
		case "cn:acc_cn_main":
			return &usage.LiveAccount{OK: true, Nickname: "国内主号", UID: "uid-cn-main", Models: []usage.LiveModel{
				{ID: "cn-free-a", Name: "CN Free A", FreeNow: true},
				{ID: "cn-free-locked", Name: "CN Locked Free", FreeNow: true, Locked: true},
				{ID: "cn-paid", Name: "CN Paid", Rate: 0.5},
			}}, nil
		case "cn:acc_cn_alt":
			return &usage.LiveAccount{OK: false, Err: "凭据过期"}, nil
		case "intl:acc_intl_main":
			return &usage.LiveAccount{OK: true, Nickname: "国际主号", UID: "uid-intl-main", Models: []usage.LiveModel{
				{ID: "intl-free-a", Name: "Intl Free A", FreeNow: true},
				{ID: "intl-free-b", Name: "Intl Free B", FreeNow: true},
				{ID: "gpt-image-1", Name: "Image Free", FreeNow: true},
				{ID: "intl-paid", Name: "Intl Paid", Rate: 0.2},
			}}, nil
		case "intl:acc_intl_alt":
			return &usage.LiveAccount{OK: true, Nickname: "国际备用", UID: "uid-intl-alt", Models: []usage.LiveModel{
				{ID: "intl-paid-only", Name: "Intl Paid Only", Rate: 0.3},
			}}, nil
		}
		return &usage.LiveAccount{OK: false, Err: "未知账号"}, nil
	}

	var mu sync.Mutex
	calls := map[string]string{} // model -> endpoint
	srv.freeProbeFn = func(endpoint string, side variant.ID, cred credential.Credential, model string) usage.FreeModelProbeResult {
		mu.Lock()
		calls[model] = endpoint + "|" + cred.Token
		mu.Unlock()
		switch model {
		case "cn-free-a":
			return usage.FreeModelProbeResult{OK: true, Served: "cn-free-a-served", Reply: "收到", PromptTokens: 4, CompletionTokens: 2, LatencyMs: 12}
		case "intl-free-a":
			return usage.FreeModelProbeResult{Err: "HTTP 429 model busy", LatencyMs: 5}
		case "intl-free-b":
			return usage.FreeModelProbeResult{OK: true, Served: "intl-free-b", Reply: "收到", PromptTokens: 3, CompletionTokens: 1, LatencyMs: 33}
		default:
			t.Errorf("不该测试非限免/锁定/媒体模型: %s", model)
			return usage.FreeModelProbeResult{Err: "unexpected"}
		}
	}

	res := env.do(t, http.MethodPost, "/api/accounts/probe-free", "{}", true)
	if res.code != http.StatusOK {
		t.Fatalf("多账号免费模型连通性测试应 200，得到 %d: %s", res.code, res.body)
	}
	var out struct {
		OK       bool                    `json:"ok"`
		Accounts []accountFreeProbeView  `json:"accounts"`
		Summary  accountFreeProbeSummary `json:"summary"`
		Note     string                  `json:"note"`
	}
	res.decode(t, &out)
	if !out.OK {
		t.Fatalf("响应 ok 应为 true: %s", res.body)
	}
	if out.Summary.AccountCount != 4 || out.Summary.AccountOK != 3 || out.Summary.AccountFail != 1 {
		t.Errorf("账号汇总不对: %+v", out.Summary)
	}
	if out.Summary.FreeModels != 3 || out.Summary.OKCount != 2 || out.Summary.FailCount != 1 {
		t.Errorf("限免模型汇总不对: %+v", out.Summary)
	}
	if !strings.Contains(out.Note, "2 可用") || !strings.Contains(out.Note, "1 不可用") {
		t.Errorf("note 应包含汇总数字，得到 %q", out.Note)
	}

	wantOrder := []string{"acc_cn_main", "acc_cn_alt", "acc_intl_main", "acc_intl_alt"}
	if len(out.Accounts) != len(wantOrder) {
		t.Fatalf("账号数量不对: %d", len(out.Accounts))
	}
	for i, want := range wantOrder {
		if out.Accounts[i].ID != want {
			t.Errorf("第 %d 个账号应为 %s，得到 %s", i, want, out.Accounts[i].ID)
		}
	}

	cnMain := out.Accounts[0]
	if !cnMain.OK || !cnMain.IsMain || cnMain.FreeCount != 1 || len(cnMain.Models) != 1 {
		t.Errorf("国内主号限免模型数不对: %+v", cnMain)
	}
	if cnMain.OKCount != 1 || cnMain.FailCount != 0 || !cnMain.Models[0].OK || cnMain.Models[0].Served != "cn-free-a-served" ||
		cnMain.Models[0].PromptTokens != 4 || cnMain.Models[0].CompletionTokens != 2 || cnMain.Models[0].LatencyMs != 12 {
		t.Errorf("国内主号探测结果不对: %+v", cnMain.Models)
	}
	cnAlt := out.Accounts[1]
	if cnAlt.OK || !strings.Contains(cnAlt.Err, "凭据过期") || len(cnAlt.Models) != 0 {
		t.Errorf("国内备用应报告读取失败: %+v", cnAlt)
	}
	intlMain := out.Accounts[2]
	if !intlMain.OK || intlMain.FreeCount != 2 || len(intlMain.Models) != 2 || intlMain.OKCount != 1 || intlMain.FailCount != 1 {
		t.Errorf("国际主号测试结果不对: %+v", intlMain)
	}
	byModel := map[string]accountFreeModelProbe{}
	for _, m := range intlMain.Models {
		byModel[m.ID] = m
	}
	if m := byModel["intl-free-a"]; m.OK || !strings.Contains(m.Err, "429") {
		t.Errorf("intl-free-a 应失败并带 429: %+v", m)
	}
	if m := byModel["intl-free-b"]; !m.OK || m.Served != "intl-free-b" || m.LatencyMs != 33 {
		t.Errorf("intl-free-b 应成功: %+v", m)
	}
	intlAlt := out.Accounts[3]
	if !intlAlt.OK || intlAlt.FreeCount != 0 || len(intlAlt.Models) != 0 {
		t.Errorf("国际备用无限免模型时不该发起探测: %+v", intlAlt)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 3 {
		t.Errorf("只应探测 3 个限免模型，实际 %d: %v", len(calls), calls)
	}
	if got := calls["cn-free-a"]; got != "http://cn.example|tok-cn-main" {
		t.Errorf("国内账号应使用国内端点与自身凭据，得到 %q", got)
	}
	if got := calls["intl-free-a"]; got != "http://intl.example|tok-intl-main" {
		t.Errorf("国际账号应使用国际端点与自身凭据，得到 %q", got)
	}
}

func TestAccountsProbeFreeSideFilterAndErrors(t *testing.T) {
	env := newTestEnv(t, Options{})
	srv := env.srv
	p := srv.probe()
	srv.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount {
		return map[string]*usage.LiveAccount{}
	}
	srv.upstreamBaseFn = func() string { return "http://intl.example" }

	exp := time.Now().Add(48 * time.Hour).UnixMilli()
	saveTestAccount(t, p, variant.CN, credential.Account{
		ID: "acc_cn", UID: "uid-cn", Nickname: "国内号", Token: "tok-cn", ExpiresAt: exp,
	}, true)
	saveTestAccount(t, p, variant.Intl, credential.Account{
		ID: "acc_intl", UID: "uid-intl", Nickname: "国际号", Token: "tok-intl", ExpiresAt: exp,
	}, true)
	srv.accountLiveFn = func(side variant.ID, acc credential.Account, force bool) (*usage.LiveAccount, error) {
		if side == variant.Intl {
			return &usage.LiveAccount{OK: true, Models: []usage.LiveModel{
				{ID: "free-1", Name: "Free 1", FreeNow: true},
			}}, nil
		}
		return &usage.LiveAccount{OK: true, Models: []usage.LiveModel{
			{ID: "cn-free", Name: "CN Free", FreeNow: true},
		}}, nil
	}
	srv.freeProbeFn = func(endpoint string, side variant.ID, cred credential.Credential, model string) usage.FreeModelProbeResult {
		return usage.FreeModelProbeResult{OK: true, Served: model}
	}

	res := env.do(t, http.MethodPost, "/api/accounts/probe-free", `{"side":"intl"}`, true)
	if res.code != http.StatusOK {
		t.Fatalf("按侧过滤应 200，得到 %d: %s", res.code, res.body)
	}
	var out struct {
		Accounts []accountFreeProbeView `json:"accounts"`
	}
	res.decode(t, &out)
	if len(out.Accounts) != 1 || out.Accounts[0].ID != "acc_intl" {
		t.Fatalf("side=intl 应只返回国际账号，得到 %+v", out.Accounts)
	}

	bad := env.do(t, http.MethodPost, "/api/accounts/probe-free", `{"side":"bogus"}`, true)
	if bad.code != http.StatusBadRequest {
		t.Errorf("非法 side 应 400，得到 %d", bad.code)
	}
	get := env.do(t, http.MethodGet, "/api/accounts/probe-free", "", true)
	if get.code != http.StatusMethodNotAllowed {
		t.Errorf("GET 应 405，得到 %d", get.code)
	}
}
