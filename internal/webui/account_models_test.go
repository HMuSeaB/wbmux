package webui

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/custommodels"
	"github.com/HMuSeaB/wbmux/internal/usage"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

// ---------- 其他账号模型清单 / 勾选注入 / 代理路由 ----------

const testSSE = "data: {\"model\":\"%s\",\"choices\":[{\"delta\":{\"content\":\"%s\"}}]}\n\n" +
	"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
	"data: [DONE]\n\n"

func saveTestAccount(t *testing.T, p *variant.Probe, side variant.ID, acc credential.Account, active bool) {
	t.Helper()
	if _, err := credential.SaveAccount(p, side, acc, active); err != nil {
		t.Fatalf("保存测试账号 %s 失败: %v", acc.ID, err)
	}
}

func chatViaHandler(t *testing.T, srv *Server, modelID string) *httptest.ResponseRecorder {
	t.Helper()
	body := fmt.Sprintf(`{"model":%q,"stream":false,"messages":[{"role":"user","content":"你好"}]}`, modelID)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.handleOpenAIChat(rec, req)
	return rec
}

func TestAccountModelsListInjectAndRoute(t *testing.T) {
	env := newTestEnv(t, Options{})
	srv := env.srv
	p := srv.probe()
	// 这一轮没有国际模型/自备提供方：验证"只有其他账号模型"也能注入。
	srv.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount {
		return map[string]*usage.LiveAccount{}
	}

	saveTestAccount(t, p, variant.CN, credential.Account{
		ID: "acc_main", UID: "uid-main", Nickname: "主账号", Token: "main-tok",
		Domain: "www.codebuddy.cn", ExpiresAt: time.Now().Add(48 * time.Hour).UnixMilli(),
	}, true)
	// 账号 ID 故意带连字符：验证代理侧按账号池做最长前缀匹配而不是按 "-" 盲切。
	saveTestAccount(t, p, variant.CN, credential.Account{
		ID: "acc-alt_1", UID: "uid-alt", Nickname: "备用账号", Token: "alt-tok",
		Domain: "www.codebuddy.cn", ExpiresAt: time.Now().Add(48 * time.Hour).UnixMilli(),
	}, false)

	srv.accountLiveFn = func(side variant.ID, acc credential.Account, force bool) (*usage.LiveAccount, error) {
		return &usage.LiveAccount{
			OK:       true,
			Nickname: acc.Nickname,
			UID:      acc.UID,
			Models: []usage.LiveModel{
				{ID: "deepseek-v3", Name: "DeepSeek V3", Tools: true, Images: true, Ctx: 131072, MaxOutput: 8192},
				{ID: "glm-4.5", Name: "GLM-4.5", Tools: true},
				// 媒体类模型不参与文本注入。
				{ID: "video-gen", Name: "视频生成"},
			},
		}, nil
	}

	// 1) 列出账号与模型：所有账号（含当前主账号）都列出可勾选的文本模型。
	list := env.do(t, http.MethodGet, "/api/accounts/models", "", true)
	if list.code != http.StatusOK {
		t.Fatalf("账号模型清单应 200，得到 %d: %s", list.code, list.body)
	}
	var listed struct {
		Accounts []accountModelView `json:"accounts"`
		Note     string             `json:"note"`
	}
	list.decode(t, &listed)
	if len(listed.Accounts) != 2 {
		t.Fatalf("应列出 2 个账号，得到 %d", len(listed.Accounts))
	}
	for _, v := range listed.Accounts {
		switch v.ID {
		case "acc_main":
			if !v.IsMain || !v.OK || v.Err != "" {
				t.Errorf("主账号视图不对: %+v", v)
			}
			if len(v.Models) != 2 {
				t.Errorf("主账号也应列出非媒体模型，得到 %+v", v.Models)
			}
		case "acc-alt_1":
			if v.IsMain || !v.OK || v.Err != "" {
				t.Errorf("备用账号视图不对: %+v", v)
			}
			if len(v.Models) != 2 {
				t.Errorf("应过滤掉媒体模型只留 2 个文本模型，得到 %+v", v.Models)
			}
			if v.Nickname != "备用账号" {
				t.Errorf("昵称应来自账号库/实时数据，得到 %q", v.Nickname)
			}
		default:
			t.Errorf("出现意外账号: %+v", v)
		}
	}

	// 2) 主账号也可以勾选模型并注入（用主账号自己的 Token 路由）。
	mainEntryID := custommodels.AccountEntryID("cn", "acc_main", "deepseek-v3")
	mainSel := env.do(t, http.MethodPost, "/api/accounts/model-selection",
		`{"side":"cn","id":"acc_main","selected":["deepseek-v3"]}`, true)
	if mainSel.code != http.StatusOK {
		t.Fatalf("主账号勾选应 200，得到 %d: %s", mainSel.code, mainSel.body)
	}

	// 3) 勾选备用账号的一个模型 → 立即写入 models.json。
	selBody := `{"side":"cn","id":"acc-alt_1","selected":["deepseek-v3"]}`
	selRes := env.do(t, http.MethodPost, "/api/accounts/model-selection", selBody, true)
	if selRes.code != http.StatusOK {
		t.Fatalf("保存勾选应 200，得到 %d: %s", selRes.code, selRes.body)
	}
	var saved struct {
		OK       bool     `json:"ok"`
		Key      string   `json:"key"`
		Selected []string `json:"selected"`
		Added    int      `json:"added"`
		SyncErr  string   `json:"syncErr"`
	}
	selRes.decode(t, &saved)
	if !saved.OK || saved.Key != "cn:acc-alt_1" || len(saved.Selected) != 1 || saved.Selected[0] != "deepseek-v3" {
		t.Fatalf("勾选保存响应不对: %+v", saved)
	}
	if saved.SyncErr != "" {
		t.Fatalf("同步注入失败: %s", saved.SyncErr)
	}
	if saved.Added != 2 {
		t.Errorf("本轮应注入主账号与备用账号共 2 条模型，得到 %d", saved.Added)
	}

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("读取配置失败: %v", err)
	}
	if got := cfg.AccountModelSelections["cn:acc-alt_1"]; len(got) != 1 || got[0] != "deepseek-v3" {
		t.Errorf("配置里应记录勾选，得到 %v", got)
	}

	entryID := custommodels.AccountEntryID("cn", "acc-alt_1", "deepseek-v3")
	modelsPath := filepath.Join(p.DataDir(variant.CN), "models.json")
	raw, err := os.ReadFile(modelsPath)
	if err != nil {
		t.Fatalf("应写入 models.json: %v", err)
	}
	var doc struct {
		Models []map[string]any `json:"models"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("models.json 解析失败: %v（%s）", err, raw)
	}
	var entry map[string]any
	for _, m := range doc.Models {
		if m["id"] == entryID {
			entry = m
			break
		}
	}
	if entry == nil {
		t.Fatalf("models.json 里找不到账号路由条目 %s：%s", entryID, raw)
	}
	if name, _ := entry["name"].(string); !strings.Contains(name, "备用账号") {
		t.Errorf("条目名称应带账号昵称，得到 %q", name)
	}
	// 主账号勾选的条目同样写入 models.json。
	var mainEntry map[string]any
	for _, m := range doc.Models {
		if m["id"] == mainEntryID {
			mainEntry = m
			break
		}
	}
	if mainEntry == nil {
		t.Fatalf("models.json 里找不到主账号路由条目 %s：%s", mainEntryID, raw)
	}
	if name, _ := mainEntry["name"].(string); !strings.Contains(name, "主账号") {
		t.Errorf("主账号条目名称应带账号昵称，得到 %q", name)
	}
	wantURL := "http://" + srv.Addr() + "/v1/chat/completions"
	if entry["url"] != wantURL || entry["apiKey"] != srv.token || entry["useCustomProtocol"] != true {
		t.Errorf("注入条目应指向本机代理: %v", entry)
	}
	if name, _ := entry["name"].(string); !strings.Contains(name, "备用账号") {
		t.Errorf("条目名称应带账号昵称，得到 %q", name)
	}

	// 4) 客户端用这个条目 ID 发请求 → 代理用备用账号自己的 Token/UID 转发到国内后端。
	var mu sync.Mutex
	var gotPath, gotAuth, gotUID, gotProduct, gotModel string
	upCN := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawBody, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(rawBody, &body)
		mu.Lock()
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotUID = r.Header.Get("X-User-Id")
		gotProduct = r.Header.Get("X-Product")
		gotModel, _ = body["model"].(string)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, fmt.Sprintf(testSSE, "deepseek-v3", "路由成功"))
	}))
	defer upCN.Close()
	srv.domesticEndpointFn = func() string { return upCN.URL }
	// 内置国内凭据若被误用会明显暴露。
	srv.domesticCredFn = func(*variant.Probe) (credential.Credential, error) {
		return credential.Credential{Token: "WRONG-builtin-token", UID: "uid-wrong"}, nil
	}

	rec := chatViaHandler(t, srv, entryID)
	if rec.Code != http.StatusOK {
		t.Fatalf("账号路由请求应 200，得到 %d：%s", rec.Code, rec.Body.String())
	}
	if gotPath != "/v2/chat/completions" {
		t.Errorf("应路由到国内补全端点，得到 %q", gotPath)
	}
	if gotAuth != "Bearer alt-tok" {
		t.Errorf("应使用备用账号自己的 Token，得到 %q", gotAuth)
	}
	if gotUID != "uid-alt" {
		t.Errorf("应使用备用账号的 UID，得到 %q", gotUID)
	}
	if gotProduct == "" {
		t.Error("账号路由也应补齐产品身份头 X-Product")
	}
	if gotModel != "deepseek-v3" {
		t.Errorf("上游模型名应剥掉账号前缀，得到 %q", gotModel)
	}
	var chatResp struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &chatResp); err != nil {
		t.Fatalf("响应解析失败: %v（%s）", err, rec.Body.String())
	}
	if len(chatResp.Choices) != 1 || chatResp.Choices[0].Message.Content != "路由成功" {
		t.Errorf("应回传上游内容，得到 %s", rec.Body.String())
	}

	// 5) 取消备用账号全部勾选：只清掉备用账号的旧条目，主账号勾选保留。
	cleared := env.do(t, http.MethodPost, "/api/accounts/model-selection",
		`{"side":"cn","id":"acc-alt_1","selected":[]}`, true)
	if cleared.code != http.StatusOK {
		t.Fatalf("清空勾选应 200，得到 %d: %s", cleared.code, cleared.body)
	}
	rawAfter, err := os.ReadFile(modelsPath)
	if err != nil {
		t.Fatalf("读取清理后的 models.json 失败: %v", err)
	}
	if strings.Contains(string(rawAfter), entryID) {
		t.Errorf("取消全部勾选后不应残留该账号的模型条目：%s", rawAfter)
	}
	if !strings.Contains(string(rawAfter), mainEntryID) {
		t.Errorf("其他账号的清理不应影响已勾选的主账号条目：%s", rawAfter)
	}
	cfg, _ = config.Load()
	if _, exists := cfg.AccountModelSelections["cn:acc-alt_1"]; exists {
		t.Errorf("取消全部勾选后配置里不应保留空列表")
	}

	// 6) 取消主账号全部勾选且无其他来源：清理全部账号路由条目。
	clearMain := env.do(t, http.MethodPost, "/api/accounts/model-selection",
		`{"side":"cn","id":"acc_main","selected":[]}`, true)
	if clearMain.code != http.StatusOK {
		t.Fatalf("清空主账号勾选应 200，得到 %d: %s", clearMain.code, clearMain.body)
	}
	rawFinal, err := os.ReadFile(modelsPath)
	if err != nil {
		t.Fatalf("读取最终 models.json 失败: %v", err)
	}
	if strings.Contains(string(rawFinal), custommodels.IDPrefixAccount) {
		t.Errorf("取消全部勾选后不应残留账号路由条目：%s", rawFinal)
	}
}

func TestAccountRouteIntlUsesIntlEndpoint(t *testing.T) {
	env := newTestEnv(t, Options{})
	srv := env.srv
	p := srv.probe()
	srv.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount {
		return map[string]*usage.LiveAccount{}
	}

	saveTestAccount(t, p, variant.CN, credential.Account{
		ID: "acc_cn_main", UID: "uid-cn", Nickname: "国内主号", Token: "cn-tok",
		Domain: "www.codebuddy.cn", ExpiresAt: time.Now().Add(48 * time.Hour).UnixMilli(),
	}, true)
	saveTestAccount(t, p, variant.Intl, credential.Account{
		ID: "acc_intl_main", UID: "uid-intl-main", Nickname: "国际主号", Token: "intl-main-tok",
		Domain: "www.workbuddy.ai", ExpiresAt: time.Now().Add(48 * time.Hour).UnixMilli(),
	}, true)
	saveTestAccount(t, p, variant.Intl, credential.Account{
		ID: "acc-intl-alt", UID: "uid-intl-alt", Nickname: "国际备用号", Token: "intl-alt-tok",
		Domain: "www.workbuddy.ai", ExpiresAt: time.Now().Add(48 * time.Hour).UnixMilli(),
	}, false)

	srv.accountLiveFn = func(side variant.ID, acc credential.Account, force bool) (*usage.LiveAccount, error) {
		if side != variant.Intl {
			return &usage.LiveAccount{OK: true}, nil
		}
		return &usage.LiveAccount{
			OK: true,
			Models: []usage.LiveModel{
				{ID: "gpt-5.1", Name: "GPT-5.1", Tools: true, Images: true, Ctx: 400000, MaxOutput: 128000},
			},
		}, nil
	}

	sel := env.do(t, http.MethodPost, "/api/accounts/model-selection",
		`{"side":"intl","id":"acc-intl-alt","selected":["gpt-5.1"]}`, true)
	if sel.code != http.StatusOK {
		t.Fatalf("保存国际账号勾选应 200，得到 %d: %s", sel.code, sel.body)
	}

	var gotAuth, gotUID, gotModel, gotPath string
	var mu sync.Mutex
	upIntl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawBody, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(rawBody, &body)
		mu.Lock()
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotUID = r.Header.Get("X-User-Id")
		gotModel, _ = body["model"].(string)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, fmt.Sprintf(testSSE, "gpt-5.1", "国际路由成功"))
	}))
	defer upIntl.Close()
	srv.upstreamBaseFn = func() string { return upIntl.URL }
	srv.intlCredFn = func(*variant.Probe) (usage.ProxyCredentials, error) {
		return usage.ProxyCredentials{Token: "WRONG-intl-builtin", UID: "uid-wrong"}, nil
	}

	entryID := custommodels.AccountEntryID("intl", "acc-intl-alt", "gpt-5.1")
	rec := chatViaHandler(t, srv, entryID)
	if rec.Code != http.StatusOK {
		t.Fatalf("国际账号路由应 200，得到 %d：%s", rec.Code, rec.Body.String())
	}
	if gotPath != "/v2/chat/completions" {
		t.Errorf("应打到国际补全端点，得到 %q", gotPath)
	}
	if gotAuth != "Bearer intl-alt-tok" || gotUID != "uid-intl-alt" {
		t.Errorf("应使用国际备用账号的凭据，得到 auth=%q uid=%q", gotAuth, gotUID)
	}
	if gotModel != "gpt-5.1" {
		t.Errorf("上游模型名应为 gpt-5.1，得到 %q", gotModel)
	}
}

func TestAccountRoute401RefreshesWithAccountToken(t *testing.T) {
	env := newTestEnv(t, Options{})
	srv := env.srv
	p := srv.probe()
	srv.liveAccountsFn = func(*variant.Probe) map[string]*usage.LiveAccount {
		return map[string]*usage.LiveAccount{}
	}

	saveTestAccount(t, p, variant.CN, credential.Account{
		ID: "acc_main", UID: "uid-main", Nickname: "主账号", Token: "main-tok",
		Domain: "www.codebuddy.cn", ExpiresAt: time.Now().Add(48 * time.Hour).UnixMilli(),
	}, true)
	saveTestAccount(t, p, variant.CN, credential.Account{
		ID: "acc_alt", UID: "uid-alt", Nickname: "备用账号", Token: "alt-old-token", RefreshToken: "alt-refresh",
		Domain: "www.codebuddy.cn", ExpiresAt: time.Now().Add(48 * time.Hour).UnixMilli(),
	}, false)

	srv.accountLiveFn = func(side variant.ID, acc credential.Account, force bool) (*usage.LiveAccount, error) {
		return &usage.LiveAccount{
			OK:     true,
			Models: []usage.LiveModel{{ID: "deepseek-v3", Name: "DeepSeek V3", Tools: true}},
		}, nil
	}

	sel := env.do(t, http.MethodPost, "/api/accounts/model-selection",
		`{"side":"cn","id":"acc_alt","selected":["deepseek-v3"]}`, true)
	if sel.code != http.StatusOK {
		t.Fatalf("保存勾选应 200，得到 %d: %s", sel.code, sel.body)
	}

	// 假授权中心：只接刷新接口，校验带的就是该账号的 RefreshToken。
	authUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/plugin/auth/token/refresh" {
			t.Errorf("刷新路径不对: %s", r.URL.Path)
		}
		if got := r.Header.Get("X-Refresh-Token"); got != "alt-refresh" {
			t.Errorf("应使用备用账号自己的 RefreshToken，得到 %q", got)
		}
		_, _ = io.WriteString(w, `{"code":0,"msg":"OK","data":{"accessToken":"alt-new-token","refreshToken":"alt-refresh-2","expiresIn":7200,"refreshExpiresIn":86400,"domain":"www.codebuddy.cn"}}`)
	}))
	defer authUp.Close()
	t.Cleanup(credential.SetAuthRefreshBaseURLForTest(authUp.URL))

	// 假上游：旧 Token 回 401，新 Token 回 200。
	var mu sync.Mutex
	var tokens []string
	upCN := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		mu.Lock()
		tokens = append(tokens, auth)
		mu.Unlock()
		if auth != "Bearer alt-new-token" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"message":"token expired"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, fmt.Sprintf(testSSE, "deepseek-v3", "刷新后成功"))
	}))
	defer upCN.Close()
	srv.domesticEndpointFn = func() string { return upCN.URL }

	entryID := custommodels.AccountEntryID("cn", "acc_alt", "deepseek-v3")
	rec := chatViaHandler(t, srv, entryID)
	if rec.Code != http.StatusOK {
		t.Fatalf("401 后应刷新并重试成功，得到 %d：%s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	gotTokens := append([]string(nil), tokens...)
	mu.Unlock()
	if len(gotTokens) != 2 || gotTokens[0] != "Bearer alt-old-token" || gotTokens[1] != "Bearer alt-new-token" {
		t.Fatalf("上游应收到旧 Token 401 后用新 Token 重试，得到 %v", gotTokens)
	}
	acc, err := credential.FindAccount(p, variant.CN, "acc_alt")
	if err != nil {
		t.Fatalf("刷新后应仍能读取账号: %v", err)
	}
	if acc.Token != "alt-new-token" {
		t.Errorf("刷新后的新 Token 应持久化回账号库，得到 %q", acc.Token)
	}
}
