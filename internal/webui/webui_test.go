package webui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/HMuSeaB/wbmux/internal/clientproc"
	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/credential"
	"github.com/HMuSeaB/wbmux/internal/variant"
	"github.com/HMuSeaB/wbmux/internal/variant/varianttest"
)

// ---------- 脚手架 ----------
//
// 测试不碰真实机器：安装探测走注入的 Probe（临时目录里的假安装），
// 设置目录走 config.SetRoot（临时目录）。否则在装了两套客户端的开发机上
// 断言会随机器状态漂移，而 CI 上又会因为什么都没装而失败。

type testEnv struct {
	srv  *Server
	root string // 假的 ~/.wbmux
	home string
}

func newTestEnv(t *testing.T, opts Options) *testEnv {
	t.Helper()

	root := t.TempDir()
	t.Cleanup(config.SetRoot(root))
	// 故障转移冷却表是进程级单例，跨用例共享会互相污染。
	credential.GetDefaultFailoverTracker().ClearCooldownsForTest()
	t.Cleanup(credential.GetDefaultFailoverTracker().ClearCooldownsForTest)
	// 禁止客户端更新的物理锁会落在 os.TempDir() 下；测试必须把临时目录
	// 换到用例自己的目录，否则跑一次 go test 就会清掉本机真的更新缓存。
	tmp := t.TempDir()
	t.Setenv("TEMP", tmp)
	t.Setenv("TMP", tmp)

	env := varianttest.New(t)
	if opts.Probe == nil {
		opts.Probe = env.Probe
	}
	// 测试不该占真实默认端口 35907：本机正跑着 wbmux 时绑定会失败并回退，
	// 而连续两个用例复用同一端口会在 macOS 上偶发 "connection reset by peer"
	// （2026-11-22 PR CI 实测）。随机端口才是 hermetic。
	if opts.Addr == "" {
		opts.Addr = "127.0.0.1:0"
	}

	srv, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// 测试绝不能真去关客户端：宿主就是 wbmux.exe，整包跑一次会把本机
	// 正在用的实例一起杀掉（2026-11-22 实测）。
	srv.terminateClientFn = func(string) (int, error) { return 0, nil }
	// 默认当作"没有任何客户端在跑"：本机真有一份在跑时，双开/状态类
	// 断言会随机器漂移。需要模拟运行中的用例自己再设一层 hook。
	t.Cleanup(clientproc.SetInspectHookForTest(func(string) (clientproc.Status, bool) {
		return clientproc.Status{Running: false}, true
	}))
	if err := srv.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(srv.Shutdown)

	return &testEnv{srv: srv, root: root, home: env.Home}
}

// ---------- 请求辅助 ----------

type response struct {
	code int
	body []byte
}

func (r response) decode(t *testing.T, v any) {
	t.Helper()
	if err := json.Unmarshal(r.body, v); err != nil {
		t.Fatalf("解析响应失败: %v（原文 %s）", err, r.body)
	}
}

func (e *testEnv) do(t *testing.T, method, path, body string, withToken bool) response {
	t.Helper()

	var rdr *bytes.Reader
	if body == "" {
		rdr = bytes.NewReader(nil)
	} else {
		rdr = bytes.NewReader([]byte(body))
	}
	req, err := http.NewRequest(method, "http://"+e.srv.Addr()+path, rdr)
	if err != nil {
		t.Fatalf("构造请求失败: %v", err)
	}
	if withToken {
		req.Header.Set("X-Wbmux-Token", e.srv.token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s 失败: %v", method, path, err)
	}
	defer resp.Body.Close()

	var buf bytes.Buffer
	if _, err := buf.ReadFrom(resp.Body); err != nil {
		t.Fatalf("读取响应失败: %v", err)
	}
	return response{code: resp.StatusCode, body: buf.Bytes()}
}

// ---------- 令牌与访问控制 ----------

func TestNormalizeAddr(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{in: "", want: ""},
		{in: "127.0.0.1:8080", want: "127.0.0.1:8080"},
		{in: "localhost:8080", want: "localhost:8080"},
		{in: "[::1]:8080", want: "[::1]:8080"},
		{in: "127.0.0.1", want: "127.0.0.1"},

		// 这个服务能启动本机进程，非回环地址必须直接拒绝而不是警告放行。
		{in: "0.0.0.0:8080", wantErr: true},
		{in: "192.168.1.5:8080", wantErr: true},
		{in: ":8080", wantErr: true},
		{in: "example.com:80", wantErr: true},
		{in: "8.8.8.8:53", wantErr: true},
	}

	for _, c := range cases {
		got, err := NormalizeAddr(c.in)
		if c.wantErr {
			if err == nil {
				t.Errorf("NormalizeAddr(%q) 应当报错，却返回 %q", c.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("NormalizeAddr(%q) 意外报错: %v", c.in, err)
			continue
		}
		if got != c.want {
			t.Errorf("NormalizeAddr(%q) = %q，期望 %q", c.in, got, c.want)
		}
	}
}

func TestGuardRejectsMissingAndWrongToken(t *testing.T) {
	e := newTestEnv(t, Options{})

	if got := e.do(t, http.MethodGet, "/api/ping", "", false).code; got != http.StatusForbidden {
		t.Errorf("无令牌访问 /api/ping = %d，期望 403", got)
	}
	if got := e.do(t, http.MethodGet, "/api/state", "", false).code; got != http.StatusForbidden {
		t.Errorf("无令牌访问 /api/state = %d，期望 403", got)
	}
	if got := e.do(t, http.MethodGet, "/api/ping", "", true).code; got != http.StatusOK {
		t.Errorf("带令牌访问 /api/ping = %d，期望 200", got)
	}
}

func TestGuardAcceptsTokenInQuery(t *testing.T) {
	e := newTestEnv(t, Options{})

	// 令牌写在查询串里是给"首次打开页面"用的——浏览器没法给地址栏
	// 里的请求加自定义头。后续 API 调用才走 X-Wbmux-Token。
	got := e.do(t, http.MethodGet, "/api/ping?t="+e.srv.token, "", false)
	if got.code != http.StatusOK {
		t.Errorf("查询串令牌 = %d，期望 200", got.code)
	}
}

func TestIndexRequiresTokenAndServesPage(t *testing.T) {
	e := newTestEnv(t, Options{Version: "1.2.3"})

	if got := e.do(t, http.MethodGet, "/", "", false).code; got != http.StatusForbidden {
		t.Errorf("无令牌访问首页 = %d，期望 403（否则任何网页都能把它嵌进 iframe）", got)
	}

	got := e.do(t, http.MethodGet, "/?t="+e.srv.token, "", false)
	if got.code != http.StatusOK {
		t.Fatalf("带令牌访问首页 = %d，期望 200", got.code)
	}
	if len(got.body) == 0 {
		t.Fatal("首页内容为空，embed 可能没生效")
	}
	page := string(got.body)
	// 界面靠这几个 id 挂载，缺一个就会白屏。
	for _, want := range []string{`id="backends"`, `id="installs"`, `id="doctor-body"`} {
		if !strings.Contains(page, want) {
			t.Errorf("首页缺少 %s", want)
		}
	}
}

func TestUnknownPathIsNotFound(t *testing.T) {
	e := newTestEnv(t, Options{})

	got := e.do(t, http.MethodGet, "/nope?t="+e.srv.token, "", false)
	if got.code != http.StatusNotFound {
		t.Errorf("未知路径 = %d，期望 404", got.code)
	}
}

// ---------- 状态与预览 ----------

func TestStateReportsBothInstalls(t *testing.T) {
	e := newTestEnv(t, Options{Version: "9.9.9"})

	var st State
	e.do(t, http.MethodGet, "/api/state", "", true).decode(t, &st)

	if st.Version != "9.9.9" {
		t.Errorf("version = %q", st.Version)
	}
	if len(st.Installs) != 2 {
		t.Fatalf("installs 数量 = %d，期望 2", len(st.Installs))
	}
	for _, inst := range st.Installs {
		if !inst.Found {
			t.Errorf("%s 未被探测到：%v", inst.ID, inst.Problems)
		}
		if inst.Executable == "" {
			t.Errorf("%s 缺少主程序路径", inst.ID)
		}
	}
	if len(st.Backends) != 2 {
		t.Fatalf("backends 数量 = %d，期望 2", len(st.Backends))
	}
	// 宿主默认解析到国内版，两套后端都应当可以启动
	// （覆盖模式不要求目标档位自己有安装）。
	if st.HostID != variant.CN {
		t.Errorf("hostId = %q，期望 %q", st.HostID, variant.CN)
	}
	for _, b := range st.Backends {
		if !st.CanRun[string(b.ID)] {
			t.Errorf("%s 应当可以启动", b.ID)
		}
	}
	if st.Settings.Path == "" {
		t.Error("settings.path 为空，设置目录接缝可能没生效")
	}
	// 设置目录必须落在临时目录里，否则测试写进了用户的 ~/.wbmux。
	if !strings.HasPrefix(st.Settings.Path, e.root) {
		t.Errorf("settings.path = %q，不在临时目录 %q 内", st.Settings.Path, e.root)
	}
}

func TestPreviewRejectsBadRequest(t *testing.T) {
	e := newTestEnv(t, Options{})

	if got := e.do(t, http.MethodGet, "/api/preview", "", true).code; got != http.StatusMethodNotAllowed {
		t.Errorf("GET /api/preview = %d，期望 405", got)
	}
	if got := e.do(t, http.MethodPost, "/api/preview", "not json", true).code; got != http.StatusBadRequest {
		t.Errorf("非法 JSON = %d，期望 400", got)
	}
	if got := e.do(t, http.MethodPost, "/api/preview", `{"target":"nope"}`, true).code; got != http.StatusBadRequest {
		t.Errorf("未知目标 = %d，期望 400", got)
	}
	// 未带令牌的请求不该走到解析逻辑。
	if got := e.do(t, http.MethodPost, "/api/preview", `{"target":"intl"}`, false).code; got != http.StatusForbidden {
		t.Errorf("无令牌 = %d，期望 403", got)
	}
}

func TestPreviewDescribesRewritesAndLeavesRestAlone(t *testing.T) {
	e := newTestEnv(t, Options{})

	var pv PreviewView
	e.do(t, http.MethodPost, "/api/preview", `{"target":"intl"}`, true).decode(t, &pv)

	if pv.TargetID != variant.Intl {
		t.Fatalf("targetId = %q", pv.TargetID)
	}
	if pv.HostID != variant.CN {
		t.Fatalf("hostId = %q，期望宿主仍是国内版", pv.HostID)
	}
	if pv.Native {
		t.Error("未请求原生模式，native 却为 true")
	}
	// 数据目录必须跟着目标后端走：两套后端账号体系不互通，
	// 共用 profile 会互相冲掉登录态。
	if !strings.Contains(pv.DataDir, variant.Intl.String()) && !strings.Contains(pv.DataDir, ".workbuddy-ai") {
		t.Errorf("dataDir = %q，应当跟随国际版的数据目录", pv.DataDir)
	}
	if pv.ConfigPath == "" {
		t.Error("configPath 为空")
	}
	if pv.CommandLine == "" {
		t.Error("commandLine 为空")
	}

	joined := strings.Join(pv.Changes, "\n")
	for _, want := range []string{
		"endpoint", "dataFolderName", "officialEndpoints", "isOversea",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("改写清单里缺少 %s：\n%s", want, joined)
		}
	}
	// 默认未开启"禁止客户端自动更新"时，不应主动触碰 updates
	if strings.Contains(joined, "updates.startupForceAutoUpdate") {
		t.Errorf("默认未开启可选功能时，改写清单不应包含 updates.startupForceAutoUpdate：\n%s", joined)
	}

	// 开启可选的"禁止客户端自动更新"功能
	e.do(t, http.MethodPost, "/api/client-update", `{"enabled":true}`, true)
	var pvEnabled PreviewView
	e.do(t, http.MethodPost, "/api/preview", `{"target":"intl"}`, true).decode(t, &pvEnabled)
	joinedEnabled := strings.Join(pvEnabled.Changes, "\n")
	if !strings.Contains(joinedEnabled, "updates.startupForceAutoUpdate") {
		t.Errorf("显式开启可选功能后，改写清单应包含 updates.startupForceAutoUpdate：\n%s", joinedEnabled)
	}

	// 这几项绝不能动：改了会让客户端自己的更新与产品标识错乱。
	//
	// 注意 `updates` 本身不是禁项——`updates.startupForceAutoUpdate`（启动时
	// 是否强制自动更新）是**唯一**有意放开的例外，见 product.Options。
	// 禁的是**更新通道**：`updates.url` 一旦被改，国内版就会去拉国际版安装包。
	for _, forbidden := range []string{
		"productName", "updates.url", "updateUrl", "smhHost", "productFeatures",
	} {
		if strings.Contains(joinedEnabled, forbidden) {
			t.Errorf("改写清单里不该出现 %s：\n%s", forbidden, joinedEnabled)
		}
	}
}

func TestPreviewNativeModeSkipsRewrites(t *testing.T) {
	e := newTestEnv(t, Options{})

	var pv PreviewView
	e.do(t, http.MethodPost, "/api/preview", `{"target":"intl","native":true}`, true).decode(t, &pv)

	if !pv.Native {
		t.Fatal("native 应为 true")
	}
	if len(pv.Changes) != 0 {
		t.Errorf("原生模式不该有改写项，却得到 %v", pv.Changes)
	}
	if pv.ConfigPath != "" {
		t.Errorf("原生模式不该生成配置，却得到 %q", pv.ConfigPath)
	}
	// 原生模式用目标档位自己的安装，因此宿主就是国际版。
	if pv.HostID != variant.Intl {
		t.Errorf("hostId = %q，期望国际版", pv.HostID)
	}
}

func TestDoctorReportsChecks(t *testing.T) {
	e := newTestEnv(t, Options{})

	var dv DoctorView
	e.do(t, http.MethodGet, "/api/doctor?target=intl", "", true).decode(t, &dv)

	if len(dv.Checks) == 0 {
		t.Fatal("体检没有任何检查项")
	}
	for _, c := range dv.Checks {
		if c.Name == "" || c.Level == "" {
			t.Errorf("检查项字段不全: %+v", c)
		}
	}
	if dv.Summary == "" {
		t.Error("体检缺少结论")
	}
	if got := e.do(t, http.MethodGet, "/api/doctor?target=nope", "", true).code; got != http.StatusBadRequest {
		t.Errorf("非法 target = %d，期望 400", got)
	}
}

// ---------- 生命周期 ----------

func TestQuitStopsServer(t *testing.T) {
	e := newTestEnv(t, Options{})

	got := e.do(t, http.MethodPost, "/api/quit", "", true)
	if got.code != http.StatusOK {
		t.Fatalf("/api/quit = %d，期望 200", got.code)
	}

	select {
	case <-e.srv.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("请求关闭后服务没有停下")
	}
}

func TestIdleShutdownWhenUnattended(t *testing.T) {
	e := newTestEnv(t, Options{IdleTimeout: 150 * time.Millisecond})

	select {
	case <-e.srv.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("空闲超时没有生效，残留进程会一直占着端口")
	}
}

func TestActivityPostponesIdleShutdown(t *testing.T) {
	// 页面每 60 秒发一次心跳，因此"标签页还开着"不该被算成空闲。
	// 这里把超时压到 300ms、心跳间隔压到 80ms，用同样的比例验证这条规则。
	e := newTestEnv(t, Options{IdleTimeout: 300 * time.Millisecond})

	deadline := time.Now().Add(900 * time.Millisecond)
	for time.Now().Before(deadline) {
		if got := e.do(t, http.MethodGet, "/api/ping", "", true); got.code != http.StatusOK {
			t.Fatalf("心跳返回 %d", got.code)
		}
		select {
		case <-e.srv.Done():
			t.Fatal("有活动时服务不该退出")
		case <-time.After(80 * time.Millisecond):
		}
	}

	// 停止心跳后应当自行退出。
	select {
	case <-e.srv.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("心跳停止后服务没有退出")
	}
}

func TestIdleDisabledKeepsServerAlive(t *testing.T) {
	e := newTestEnv(t, Options{IdleTimeout: 0})

	select {
	case <-e.srv.Done():
		t.Fatal("IdleTimeout 为 0 时不该自动退出")
	case <-time.After(500 * time.Millisecond):
	}
}

// ---------- 纯函数 ----------

func TestShortBuild(t *testing.T) {
	cases := map[string]string{
		"":             "",
		"37a65c0b":     "37a65c0b",
		"37a65c0b1234": "37a65c0b",
	}
	for in, want := range cases {
		if got := shortBuild(in); got != want {
			t.Errorf("shortBuild(%q) = %q，期望 %q", in, got, want)
		}
	}
}

func TestNewGeneratesDistinctTokens(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 8; i++ {
		s, err := New(Options{})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if len(s.token) != 32 {
			t.Fatalf("令牌长度 = %d，期望 32", len(s.token))
		}
		if seen[s.token] {
			t.Fatal("两次启动拿到了相同令牌")
		}
		seen[s.token] = true
	}
}

func TestURLContainsToken(t *testing.T) {
	e := newTestEnv(t, Options{})

	u := e.srv.URL()
	if !strings.HasPrefix(u, "http://127.0.0.1:") {
		t.Errorf("URL 不是回环地址: %q", u)
	}
	if !strings.Contains(u, "t="+e.srv.token) {
		t.Errorf("URL 未带令牌: %q", u)
	}
}

// TestLaunchBothReportsEachSideIndependent 钉住双开的两个语义：
// 一侧失败不影响另一侧（两侧各自汇报），假安装环境下两侧都装不上，
// 响应仍是 200 + 逐侧错误，绝不悄悄只启动一半还报总成功。
func TestLaunchBothReportsEachSideIndependent(t *testing.T) {
	e := newTestEnv(t, Options{})
	resp := e.do(t, "POST", "/api/launch-both", "{}", true)
	if resp.code != 200 {
		t.Fatalf("应 200，得到 %d：%s", resp.code, resp.body)
	}
	var out struct {
		Results []struct {
			Side string `json:"side"`
			OK   bool   `json:"ok"`
			Err  string `json:"err"`
		} `json:"results"`
	}
	resp.decode(t, &out)
	if len(out.Results) != 2 {
		t.Fatalf("应逐侧汇报两条结果，得到 %d 条", len(out.Results))
	}
	sides := map[string]bool{}
	for _, r := range out.Results {
		sides[r.Side] = true
		if r.OK {
			t.Errorf("%s 侧在假安装环境下不该启动成功", r.Side)
		}
		if r.Err == "" {
			t.Errorf("%s 侧失败时必须给出原因", r.Side)
		}
	}
	if !sides["cn"] || !sides["intl"] {
		t.Errorf("两侧都要覆盖：%v", sides)
	}
}

func TestHandleCredentialImportValidation(t *testing.T) {
	e := newTestEnv(t, Options{})

	// 1. 空 Token 请求
	rEmpty := e.do(t, "POST", "/api/credentials/import", `{"side":"intl","token":""}`, true)
	if rEmpty.code != 400 {
		t.Errorf("空 Token 应返回 400，得到 %d", rEmpty.code)
	}

	// 2. 无效 Side 请求
	rBadSide := e.do(t, "POST", "/api/credentials/import", `{"side":"unknown","token":"xxx"}`, true)
	if rBadSide.code != 400 {
		t.Errorf("未知 side 应返回 400，得到 %d", rBadSide.code)
	}

	// 3. GET 请求应拒绝
	rGet := e.do(t, "GET", "/api/credentials/import", "", true)
	if rGet.code != 405 {
		t.Errorf("GET 应返回 405，得到 %d", rGet.code)
	}
}

func TestHandleAccountsAPI(t *testing.T) {
	e := newTestEnv(t, Options{})

	// 1. 获取账号列表
	rList := e.do(t, "GET", "/api/accounts/list?side=intl", "", true)
	if rList.code != 200 {
		t.Fatalf("GET /api/accounts/list 预期 200，得到 %d", rList.code)
	}
	var out struct {
		Side     string `json:"side"`
		Accounts []struct {
			ID        string `json:"id"`
			Active    bool   `json:"active"`
			TokenMask string `json:"tokenMask"`
		} `json:"accounts"`
	}
	rList.decode(t, &out)
	if out.Side != "intl" {
		t.Errorf("Side 预期 intl，得到 %s", out.Side)
	}

	// 2. 切换未知账号应返回 400
	rSwitchBad := e.do(t, "POST", "/api/accounts/switch", `{"side":"intl","id":"acc_non_exist"}`, true)
	if rSwitchBad.code != 400 {
		t.Errorf("切换不存在账号应返回 400，得到 %d", rSwitchBad.code)
	}

	// 3. 错误请求方法
	rSwitchGet := e.do(t, "GET", "/api/accounts/switch", "", true)
	if rSwitchGet.code != 405 {
		t.Errorf("GET 应返回 405，得到 %d", rSwitchGet.code)
	}

	// 4. 刷新账号测试：GET 返回 405
	rRefreshGet := e.do(t, "GET", "/api/accounts/refresh", "", true)
	if rRefreshGet.code != 405 {
		t.Errorf("GET /api/accounts/refresh 应返回 405，得到 %d", rRefreshGet.code)
	}

	// 5. 刷新不存在账号返回 400
	rRefreshBad := e.do(t, "POST", "/api/accounts/refresh", `{"side":"intl","id":"acc_non_exist"}`, true)
	if rRefreshBad.code != 400 {
		t.Errorf("刷新不存在账号应返回 400，得到 %d", rRefreshBad.code)
	}
}

func TestHandleAuthFlowAPI(t *testing.T) {
	e := newTestEnv(t, Options{})

	// 1. GET /api/auth/start 拒绝
	rStartGet := e.do(t, "GET", "/api/auth/start", "", true)
	if rStartGet.code != 405 {
		t.Errorf("GET /api/auth/start 应返回 405，得到 %d", rStartGet.code)
	}

	// 2. GET /api/auth/poll 缺少 state 参数返回 400
	rPollNoState := e.do(t, "GET", "/api/auth/poll", "", true)
	if rPollNoState.code != 400 {
		t.Errorf("缺少 state 参数应返回 400，得到 %d", rPollNoState.code)
	}

	// 3. GET /api/auth/poll 不存在的 state 返回 200 且 status="expired"
	rPollExpired := e.do(t, "GET", "/api/auth/poll?state=test_non_existent", "", true)
	if rPollExpired.code != 200 {
		t.Errorf("GET /api/auth/poll 预期 200，得到 %d", rPollExpired.code)
	}
	var pollRes struct {
		Status  string `json:"status"`
		Message string `json:"message"`
	}
	rPollExpired.decode(t, &pollRes)
	if pollRes.Status != "expired" {
		t.Errorf("预期 status 为 'expired'，得到 %s", pollRes.Status)
	}
}

func TestHandleAuthWebLogin(t *testing.T) {
	e := newTestEnv(t, Options{})

	// 1. POST 拒绝
	rPost := e.do(t, "POST", "/api/auth/web-login", "", true)
	if rPost.code != 405 {
		t.Errorf("POST /api/auth/web-login 应返回 405，得到 %d", rPost.code)
	}

	// 2. GET 带 json=1 返回目标 URL
	rJSON := e.do(t, "GET", "/api/auth/web-login?side=intl&target=/profile/usage&json=1", "", true)
	if rJSON.code != 200 {
		t.Errorf("GET /api/auth/web-login?json=1 应返回 200，得到 %d", rJSON.code)
	}
	var res struct {
		OK  bool   `json:"ok"`
		URL string `json:"url"`
	}
	rJSON.decode(t, &res)
	if !res.OK || !strings.Contains(res.URL, "/profile/usage") {
		t.Errorf("返回的 url 异常: %v", res)
	}

	// 3. 不跟随重定向，验证 302 临时跳转
	req, _ := http.NewRequest("GET", "http://"+e.srv.Addr()+"/api/auth/web-login?side=intl&target=/profile/usage", nil)
	req.Header.Set("X-Wbmux-Token", e.srv.token)
	noRedirectClient := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := noRedirectClient.Do(req)
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Errorf("应返回 302 StatusFound，得到 %d", resp.StatusCode)
	}
	loc := resp.Header.Get("Location")
	if !strings.Contains(loc, "/profile/usage") {
		t.Errorf("重定向 Location 异常: %s", loc)
	}
}

func TestGrowthEndpoints(t *testing.T) {
	e := newTestEnv(t, Options{})

	// 1. 未配置国际账号时，GET /api/growth/streak 返回 404
	rStreakNoCred := e.do(t, "GET", "/api/growth/streak", "", true)
	if rStreakNoCred.code != 404 {
		t.Errorf("未配置国际账号时 /api/growth/streak 预期 404，得到 %d", rStreakNoCred.code)
	}

	// 2. 缺少 tier 时，POST /api/growth/redeem 返回 400
	rRedeemBad := e.do(t, "POST", "/api/growth/redeem", `{}`, true)
	if rRedeemBad.code != 400 {
		t.Errorf("POST /api/growth/redeem 缺少 tier 参数预期 400，得到 %d", rRedeemBad.code)
	}

	// 3. GET /api/growth/redeem 拒绝
	rRedeemGet := e.do(t, "GET", "/api/growth/redeem", "", true)
	if rRedeemGet.code != 405 {
		t.Errorf("GET /api/growth/redeem 应返回 405，得到 %d", rRedeemGet.code)
	}
}

func TestHandleIntlModelSelection(t *testing.T) {
	e := newTestEnv(t, Options{})

	// 1. 初始 GET 查询
	var resGet struct {
		Selected []string `json:"selected"`
	}
	e.do(t, "GET", "/api/custom-models/intl-selection", "", true).decode(t, &resGet)
	if len(resGet.Selected) != 0 {
		t.Errorf("初始选中的模型应为空，得到 %v", resGet.Selected)
	}

	// 2. 单个添加 POST
	var resAdd struct {
		OK       bool     `json:"ok"`
		Selected []string `json:"selected"`
		Note     string   `json:"note"`
	}
	e.do(t, "POST", "/api/custom-models/intl-selection", `{"model":"gpt-5.6-sol","action":"add"}`, true).decode(t, &resAdd)
	if !resAdd.OK || len(resAdd.Selected) != 1 || resAdd.Selected[0] != "gpt-5.6-sol" {
		t.Errorf("添加后 selected 应包含 gpt-5.6-sol，得到 %v", resAdd.Selected)
	}

	// 3. toggle 移出
	var resToggle struct {
		OK       bool     `json:"ok"`
		Selected []string `json:"selected"`
	}
	e.do(t, "POST", "/api/custom-models/intl-selection", `{"model":"gpt-5.6-sol","action":"toggle"}`, true).decode(t, &resToggle)
	if !resToggle.OK || len(resToggle.Selected) != 0 {
		t.Errorf("toggle 移出后 selected 应为空，得到 %v", resToggle.Selected)
	}

	// 4. 批量保存
	var resBatch struct {
		OK       bool     `json:"ok"`
		Selected []string `json:"selected"`
	}
	e.do(t, "POST", "/api/custom-models/intl-selection", `{"selected":["grok-4.7","kimi-k3"]}`, true).decode(t, &resBatch)
	if !resBatch.OK || len(resBatch.Selected) != 2 {
		t.Errorf("批量设置后 selected 应有 2 个，得到 %v", resBatch.Selected)
	}

	// 5. 验证 /api/state 返回了 SelectedIntlModels
	var st State
	e.do(t, "GET", "/api/state", "", true).decode(t, &st)
	if len(st.SelectedIntlModels) != 2 || st.SelectedIntlModels[0] != "grok-4.7" {
		t.Errorf("State.SelectedIntlModels 应包含 grok-4.7，得到 %v", st.SelectedIntlModels)
	}
}

func TestHandleUpdateTargetInfo(t *testing.T) {
	e := newTestEnv(t, Options{})

	// 1. 无 token 拦截
	got := e.do(t, http.MethodGet, "/api/update/target-info", "", false)
	if got.code != http.StatusForbidden {
		t.Fatalf("无 token 应返回 403，得到 %d", got.code)
	}

	// 2. 只接受 GET
	gotPost := e.do(t, http.MethodPost, "/api/update/target-info", "{}", true)
	if gotPost.code != http.StatusMethodNotAllowed {
		t.Fatalf("POST 应返回 405，得到 %d", gotPost.code)
	}

	// 3. 正常获取
	var ti struct {
		TargetExe string `json:"targetExe"`
		TempDir   string `json:"tempDir"`
	}
	e.do(t, http.MethodGet, "/api/update/target-info", "", true).decode(t, &ti)
	if ti.TargetExe == "" {
		t.Errorf("TargetExe 不应为空")
	}
	if ti.TempDir == "" {
		t.Errorf("TempDir 不应为空")
	}
}

func TestHandleOpenFolder(t *testing.T) {
	e := newTestEnv(t, Options{})

	// 1. 无 token 拦截
	got := e.do(t, http.MethodPost, "/api/open-folder", `{"path":"."}`, false)
	if got.code != http.StatusForbidden {
		t.Fatalf("无 token 应返回 403，得到 %d", got.code)
	}

	// 2. 只接受 POST
	gotGet := e.do(t, http.MethodGet, "/api/open-folder", "", true)
	if gotGet.code != http.StatusMethodNotAllowed {
		t.Fatalf("GET 应返回 405，得到 %d", gotGet.code)
	}

	// 3. 空路径拒绝
	gotEmpty := e.do(t, http.MethodPost, "/api/open-folder", `{"path":"   "}`, true)
	if gotEmpty.code != http.StatusBadRequest {
		t.Fatalf("空路径应返回 400，得到 %d", gotEmpty.code)
	}

	// 4. 不存在的路径拒绝
	gotMissing := e.do(t, http.MethodPost, "/api/open-folder", `{"path":"non_existing_file_path_123456"}`, true)
	if gotMissing.code != http.StatusNotFound {
		t.Fatalf("不存在路径应返回 404，得到 %d", gotMissing.code)
	}

	// 5. 存在且合法的临时目录测试：必须打桩，不能真唤起资源管理器。
	//
	// 2026-12-22 真实副作用：以前这里直接调 explorer.exe 打开 t.TempDir()，
	// 临时目录很快被清掉，Explorer 找不到就退到「文档」文件夹弹出来——
	// 每跑一次 go test ./internal/webui 桌面就多一个文档资源管理器窗口。
	var openedPath string
	var openedDir bool
	oldOpener := explorerOpener
	explorerOpener = func(path string, isDir bool) error {
		openedPath, openedDir = path, isDir
		return nil
	}
	defer func() { explorerOpener = oldOpener }()

	tempDir := t.TempDir()
	var res struct {
		OK   bool   `json:"ok"`
		Path string `json:"path"`
	}
	e.do(t, http.MethodPost, "/api/open-folder", fmt.Sprintf(`{"path":%q}`, tempDir), true).decode(t, &res)
	if !res.OK {
		t.Errorf("打开合法目录应返回 ok: true")
	}
	if openedPath != tempDir || !openedDir {
		t.Errorf("应把目录交给资源管理器打开，得到 path=%q isDir=%v", openedPath, openedDir)
	}
}

func TestHandleOpenURL(t *testing.T) {
	e := newTestEnv(t, Options{})

	// 1. 无 token 拦截 403
	got := e.do(t, http.MethodPost, "/api/open-url", `{"url":"https://workbuddy.cn"}`, false)
	if got.code != http.StatusForbidden {
		t.Fatalf("无 token 应返回 403，得到 %d", got.code)
	}

	// 2. GET 拦截 405
	gotGet := e.do(t, http.MethodGet, "/api/open-url", "", true)
	if gotGet.code != http.StatusMethodNotAllowed {
		t.Fatalf("GET 应返回 405，得到 %d", gotGet.code)
	}

	// 3. 空 URL 拦截 400
	gotEmpty := e.do(t, http.MethodPost, "/api/open-url", `{"url":"   "}`, true)
	if gotEmpty.code != http.StatusBadRequest {
		t.Fatalf("空 URL 应返回 400，得到 %d", gotEmpty.code)
	}

	// 4. 非 http/https 拦截 400
	gotBadProto := e.do(t, http.MethodPost, "/api/open-url", `{"url":"file:///C:/Windows"}`, true)
	if gotBadProto.code != http.StatusBadRequest {
		t.Fatalf("非 http/https 应返回 400，得到 %d", gotBadProto.code)
	}

	// 5. 合法 URL 正确通过，mock browserOpener
	oldOpener := browserOpener
	var openedURL string
	browserOpener = func(u string) error {
		openedURL = u
		return nil
	}
	defer func() { browserOpener = oldOpener }()

	var res struct {
		OK  bool   `json:"ok"`
		URL string `json:"url"`
	}
	e.do(t, http.MethodPost, "/api/open-url", `{"url":"https://www.workbuddy.cn"}`, true).decode(t, &res)
	if !res.OK || res.URL != "https://www.workbuddy.cn" {
		t.Fatalf("预期返回 ok:true 与原 URL，实际: %+v", res)
	}
	if openedURL != "https://www.workbuddy.cn" {
		t.Fatalf("预期 mock 捕获到 URL，实际: %q", openedURL)
	}
}

func TestHandleUpdateApplyStreamValidation(t *testing.T) {
	e := newTestEnv(t, Options{})

	// 1. 无 token 拦截
	got := e.do(t, http.MethodGet, "/api/update/apply-stream", "", false)
	if got.code != http.StatusForbidden {
		t.Fatalf("无 token 应返回 403，得到 %d", got.code)
	}

	// 2. 缺少 assetURL/assetName 拒绝
	gotBad := e.do(t, http.MethodGet, "/api/update/apply-stream", "", true)
	if gotBad.code != http.StatusBadRequest {
		t.Fatalf("缺少参数应返回 400，得到 %d", gotBad.code)
	}
}

// TestChatProxyToggleAPI 验证大模型转发代理策略读取与开关切换
func TestChatProxyToggleAPI(t *testing.T) {
	e := newTestEnv(t, Options{})

	// 1. 默认状态：proxyChatRequests 必须为 false
	var st State
	e.do(t, http.MethodGet, "/api/state", "", true).decode(t, &st)
	if st.Settings.ProxyChatRequests {
		t.Errorf("默认设置下 proxyChatRequests 应为 false，得到 %v", st.Settings.ProxyChatRequests)
	}

	// 2. 切换为开启
	resOn := e.do(t, http.MethodPost, "/api/chat-proxy-toggle", `{"enabled":true}`, true)
	if resOn.code != http.StatusOK {
		t.Fatalf("开启应返回 200，得到 %d: %s", resOn.code, string(resOn.body))
	}
	var resOnBody map[string]any
	resOn.decode(t, &resOnBody)
	if resOnBody["proxyChatRequests"] != true {
		t.Errorf("响应中的 proxyChatRequests 应为 true")
	}

	// 再次查 state 确认持久化
	e.do(t, http.MethodGet, "/api/state", "", true).decode(t, &st)
	if !st.Settings.ProxyChatRequests {
		t.Errorf("持久化后 proxyChatRequests 应为 true")
	}

	// 3. 切换回关闭
	resOff := e.do(t, http.MethodPost, "/api/chat-proxy-toggle", `{"enabled":false}`, true)
	if resOff.code != http.StatusOK {
		t.Fatalf("关闭应返回 200，得到 %d", resOff.code)
	}
	e.do(t, http.MethodGet, "/api/state", "", true).decode(t, &st)
	if st.Settings.ProxyChatRequests {
		t.Errorf("关闭后持久化值应为 false")
	}

	// 4. 设置自定义代理端口 "7890"
	resPort := e.do(t, http.MethodPost, "/api/chat-proxy-toggle", `{"addr":"7890"}`, true)
	if resPort.code != http.StatusOK {
		t.Fatalf("设置代理端口应返回 200，得到 %d: %s", resPort.code, string(resPort.body))
	}
	e.do(t, http.MethodGet, "/api/state", "", true).decode(t, &st)
	if st.Settings.ChatProxyAddr != "7890" || !st.Settings.ProxyChatRequests {
		t.Errorf("期望 ChatProxyAddr=7890 且 ProxyChatRequests=true，实际得到 %+v", st.Settings)
	}

	// 5. 清空端口恢复纯直连
	resClear := e.do(t, http.MethodPost, "/api/chat-proxy-toggle", `{"addr":""}`, true)
	if resClear.code != http.StatusOK {
		t.Fatalf("清空代理端口应返回 200，得到 %d", resClear.code)
	}
	e.do(t, http.MethodGet, "/api/state", "", true).decode(t, &st)
	if st.Settings.ChatProxyAddr != "" || st.Settings.ProxyChatRequests {
		t.Errorf("清空后应恢复纯直连，实际得到 %+v", st.Settings)
	}
}
