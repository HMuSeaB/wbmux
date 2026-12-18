package custommodels

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/usage"
)

func lm(id string, free bool) usage.LiveModel {
	return usage.LiveModel{ID: id, Name: id, FreeNow: free}
}

// TestSyncCarriesOfficialCapabilities 钉住注入条目里的能力与上限来自
// 官方配置：supportsToolCall 写错成 false，国内客户端就会把请求体里的
// tools 删掉，Agent 直接废掉（2026-09-27 一并修掉的问题）。
func TestSyncCarriesOfficialCapabilities(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.json")
	m := usage.LiveModel{
		ID: "deepseek-v4.1-flash", Name: "Deepseek-V4.1-Flash", FreeNow: true,
		Tools: true, Images: true, Ctx: 1000000, MaxOutput: 128000,
	}
	if _, err := Sync(path, "http://127.0.0.1:1/v1/chat/completions", "tok", []usage.LiveModel{m}, nil); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	raw, _ := os.ReadFile(path)
	list := mustParse(t, raw)
	if len(list) != 1 {
		t.Fatalf("应有 1 条，得到 %d", len(list))
	}
	got := list[0]
	if got["supportsToolCall"] != true || got["supportsImages"] != true {
		t.Errorf("能力开关应照抄官方配置：%v", got)
	}
	if got["maxInputTokens"] != float64(1000000) || got["maxOutputTokens"] != float64(128000) {
		t.Errorf("上限应照抄官方配置：%v", got)
	}
	if got["url"] != "http://127.0.0.1:1/v1/chat/completions" || got["useCustomProtocol"] != true {
		t.Errorf("代理地址与协议标志不对：%v", got)
	}
}

// TestSyncCarriesOfficialReasoningCapabilities 钉住思考能力必须照抄官方配置：
// supportsReasoning 写成 false 时客户端会删掉请求里的 reasoning_effort/
// reasoning_summary，推理模型跑在非思考模式，只会机械循环调工具
// （2026-12-18 实测 63 轮 Bash 循环、reasoning_tokens 全 0）。
func TestSyncCarriesOfficialReasoningCapabilities(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.json")
	m := usage.LiveModel{
		ID: "deepseek-v4.1-flash", Name: "DeepSeek-V4.1-Flash", FreeNow: true,
		Tools: true, Images: true, Ctx: 1000000, MaxOutput: 128000,
		SupportsReasoning: true, OnlyReasoning: true,
		Reasoning: json.RawMessage(`{"canDisableThinking":true,"defaultEffort":"high","summary":"auto","supportedEfforts":["low","high","max"]}`),
	}
	if _, err := Sync(path, "http://127.0.0.1:1/v1/chat/completions", "tok", []usage.LiveModel{m}, nil); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	raw, _ := os.ReadFile(path)
	list := mustParse(t, raw)
	if len(list) != 1 {
		t.Fatalf("应有 1 条，得到 %d", len(list))
	}
	got := list[0]
	if got["supportsReasoning"] != true || got["onlyReasoning"] != true {
		t.Errorf("思考开关应照抄官方配置：%v", got)
	}
	reasoning, ok := got["reasoning"].(map[string]any)
	if !ok || reasoning["defaultEffort"] != "high" || reasoning["summary"] != "auto" {
		t.Errorf("reasoning 对象应原样带出：%v", got["reasoning"])
	}
}

// TestSyncOmitsUnknownLimits 官方没给上限时不能写 0——
// 客户端会把 0 当成"上限为零"，而不是"未知"。
func TestSyncOmitsUnknownLimits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.json")
	if _, err := Sync(path, "http://x/v1/chat/completions", "tok", []usage.LiveModel{lm("hy3", true)}, nil); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "maxInputTokens") || strings.Contains(string(raw), "maxOutputTokens") {
		t.Errorf("未知上限不应写进条目：%s", raw)
	}
}

// TestSyncAddsFreeOnlyAndPreservesUserEntries 钉住三条规则：
// 只注入限时免费、用户自己的条目原样保留、旧注入条目整体替换不残留。
func TestSyncAddsFreeOnlyAndPreservesUserEntries(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "models.json")
	user := map[string]any{"id": "gpt-5.6-sol", "vendor": "Custom", "apiKey": "user-key"}
	old := map[string]any{"id": IDPrefix + "stale", "vendor": "Custom"}
	// 前置文件故意用**旧版裸数组**格式：新版客户端虽已改成对象，但用户
	// 从旧版升上来时文件还是数组，读不动就等于把用户的自定义模型弄丢。
	_ = os.WriteFile(path, mustJSON([]map[string]any{user, old}), 0o644)

	added, err := Sync(path, "http://127.0.0.1:8817/v1/chat/completions", "tok",
		[]usage.LiveModel{lm("deepseek-v4.1-flash", true), lm("gpt-6-astra", false)}, nil)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if added != 1 {
		t.Fatalf("只应注入 1 个限时免费模型，得到 %d", added)
	}
	raw, _ := os.ReadFile(path)
	list := mustParse(t, raw)
	var ids []string
	for _, m := range list {
		ids = append(ids, m["id"].(string))
		if m["id"] == "gpt-5.6-sol" && m["apiKey"] != "user-key" {
			t.Errorf("用户条目被改动")
		}
	}
	want := IDPrefix + "deepseek-v4.1-flash"
	found := false
	stale := false
	for _, id := range ids {
		if id == want {
			found = true
		}
		if id == IDPrefix+"stale" {
			stale = true
		}
	}
	if !found {
		t.Errorf("注入条目缺失：%v", ids)
	}
	if stale {
		t.Errorf("旧注入条目应被替换掉：%v", ids)
	}
	if _, err := os.Stat(path + ".wbmux-bak"); err != nil {
		t.Errorf("应留下写前备份")
	}
}

// TestSyncMissingFileCreatesIt 文件不存在时（新客户端）应能凭空创建。
func TestSyncMissingFileCreatesIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.json")
	added, err := Sync(path, "http://x/v1/chat/completions", "tok", []usage.LiveModel{lm("hy3", true)}, nil)
	if err != nil || added != 1 {
		t.Fatalf("added=%d err=%v", added, err)
	}
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), "hy3") {
		t.Errorf("文件应包含注入条目")
	}
}

// mustParse 按实现的同一套解析器读回，断言它认这份内容。
// 用它而不是就地 json.Unmarshal，是为了让测试与实现同源——
// 断言"我们自己写出去的东西自己读得动"，这正是客户端那边会做的事。
func mustParse(t *testing.T, raw []byte) []map[string]any {
	t.Helper()
	list, ok := parseModelsJSON(raw)
	if !ok {
		t.Fatalf("写后应可解析回清单，实际：%s", raw)
	}
	return list
}

// mustJSON 序列化辅助（失败直接 panic——测试前置数据坏了就该炸）。
func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// TestSyncInjectsBYOKProviders 自备提供方也要按卡片清单注入，并且：
//   - 条目 id 带提供方前缀（代理靠它路由到对的那个端点）
//   - 条目里的 url/apiKey 指向**本机代理**，上游 key 绝不能落到客户端目录里
//   - 能力开关缺省为"支持工具、不支持图片"（写 false 会让客户端删掉 tools）
func TestSyncInjectsBYOKProviders(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.json")
	const upstreamKey = "sk-upstream-should-not-leak"
	providers := []config.Provider{{
		ID:      "p1",
		Name:    "自备",
		BaseURL: "https://api.example.com/v1/chat/completions",
		APIKey:  upstreamKey,
		Models:  []string{"deepseek-chat", "qwen-max"},
	}}
	added, err := Sync(path, "http://127.0.0.1:9/v1/chat/completions", "gui-token", nil, providers)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if added != 2 {
		t.Fatalf("两张模型应各注入一条，得到 %d", added)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), upstreamKey) {
		t.Fatalf("上游 key 不该出现在客户端清单里：%s", raw)
	}
	var list = mustParse(t, raw)
	byID := map[string]map[string]any{}
	for _, m := range list {
		byID[m["id"].(string)] = m
	}
	entry, ok := byID["wbmux-byok-p1-deepseek-chat"]
	if !ok {
		t.Fatalf("缺少带提供方前缀的条目，实际有 %v", keysOf(byID))
	}
	if entry["url"] != "http://127.0.0.1:9/v1/chat/completions" || entry["apiKey"] != "gui-token" {
		t.Errorf("条目应指向本机代理：%v", entry)
	}
	if entry["supportsToolCall"] != true || entry["supportsImages"] != false {
		t.Errorf("能力缺省应为「支持工具、不支持图片」：%v", entry)
	}
	if name, _ := entry["name"].(string); !strings.Contains(name, "自备") || !strings.Contains(name, "deepseek-chat") {
		t.Errorf("名字应能让人认出是哪张卡片：%q", name)
	}
}

// TestSyncReplacesStaleBYOKEntries 卡片删掉后，旧条目也要跟着消失——
// 否则用户会把已经失效的模型留在选择器里点。
func TestSyncReplacesStaleBYOKEntries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.json")
	one := []config.Provider{{ID: "p1", Name: "A", BaseURL: "https://a/v1/chat/completions", APIKey: "k", Models: []string{"m1", "m2"}}}
	if _, err := Sync(path, "http://127.0.0.1:9/v1/chat/completions", "tok", nil, one); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	// 缩到只剩 m1（等价于用户改卡片时删了一个模型）
	shrunk := []config.Provider{{ID: "p1", Name: "A", BaseURL: "https://a/v1/chat/completions", APIKey: "k", Models: []string{"m1"}}}
	if _, err := Sync(path, "http://127.0.0.1:9/v1/chat/completions", "tok", nil, shrunk); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "m2") {
		t.Errorf("旧的 BYOK 条目应被清掉：%s", raw)
	}
}

// TestSyncNoSourcesDoesNotTouchFile 是 2026-10-09 事故的回归测试：
// 国际侧凭据不可用（intl 空）且用户没建 BYOK 卡片（providers 空）时，
// Sync **必须一个字节都不写**——原实现在这种情况下会"剥旧后原样覆盖"，
// 把已注入的 wbmux-intl-* 条目清光，客户端里表现为"升级完模型全没了"。
func TestSyncNoSourcesDoesNotTouchFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "models.json")
	// 模拟"客户端升级前已经注入好"的状态。
	before := []map[string]any{
		{"id": IDPrefix + "deepseek-v4.1-flash", "vendor": "Custom", "apiKey": "tok"},
		{"id": IDPrefix + "hy3", "vendor": "Custom", "apiKey": "tok"},
	}
	_ = os.WriteFile(path, mustJSON(before), 0o644)
	orig, _ := os.ReadFile(path)

	added, err := Sync(path, "http://127.0.0.1:8811/v1/chat/completions", "tok", nil, nil)
	if err != nil {
		t.Fatalf("Sync 不该报错：%v", err)
	}
	if added != 0 {
		t.Fatalf("没有来源就不该注入，得到 %d", added)
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(orig) {
		t.Fatalf("无来源时文件必须原样不动\n前: %s\n后: %s", orig, after)
	}
	if _, err := os.Stat(path + ".wbmux-bak"); err == nil {
		t.Errorf("没写盘就不该产生备份（会误导人以为动过）")
	}
}

// TestSyncOnlyNonFreeIntlDoesNotWipeFile 国际侧拿到了模型、但一个都不是
// 限时免费（Sync 只收 FreeNow）时，同样属于"本轮无东西可注入"，
// 也必须不碰文件——否则限时活动结束的那天又会清一次清单。
func TestSyncOnlyNonFreeIntlDoesNotWipeFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "models.json")
	before := []map[string]any{{"id": IDPrefix + "hy3", "vendor": "Custom"}}
	_ = os.WriteFile(path, mustJSON(before), 0o644)
	orig, _ := os.ReadFile(path)

	added, err := Sync(path, "http://x/v1/chat/completions", "tok",
		[]usage.LiveModel{lm("gpt-6-astra", false)}, nil)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if added != 0 {
		t.Fatalf("非限时免费不该注入，得到 %d", added)
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(orig) {
		t.Fatalf("非免费来源不构成注入理由，文件应原样：%s", after)
	}
}

// TestSyncRecoversFromCorruptFile 客户端升级期可能把 models.json 短暂写成
// `null`。`null` 是合法 JSON（Unmarshal 成 nil 切片且不报错），所以判据
// 不能只看 parse error——必须显式确认是数组。这种时候**不能**当作空清单
// 重建（那会连用户自己的条目一起丢），而应保留原文、只在其上追加注入条目。
func TestSyncRecoversFromCorruptFile(t *testing.T) {
	for _, bad := range []string{"null", "{}", "", "  \n "} {
		t.Run("bad="+strconv.Quote(bad), func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "models.json")
			_ = os.WriteFile(path, []byte(bad), 0o644)

			added, err := Sync(path, "http://x/v1/chat/completions", "tok",
				[]usage.LiveModel{lm("hy3", true)}, nil)
			if err != nil {
				t.Fatalf("Sync: %v", err)
			}
			if added != 1 {
				t.Fatalf("应仍能注入，得到 %d", added)
			}
			// 原文留档，不参与重建（空文件没有留档意义，允许没有）。
			if strings.TrimSpace(bad) != "" {
				if raw, err := os.ReadFile(path + ".wbmux-corrupt"); err != nil || string(raw) != bad {
					t.Errorf("原文应留一份 .wbmux-corrupt 供事后查看：%v %q", err, raw)
				}
			}
			raw, _ := os.ReadFile(path)
			list := mustParse(t, raw)
			if len(list) != 1 || list[0]["id"] != IDPrefix+"hy3" {
				t.Errorf("应只含注入条目：%v", list)
			}
		})
	}
}

// TestSyncCorruptFileKeepsUserEntries 是上一条的重点补充：损坏的是"文件
// 外壳"，但用户条目其实还在（比如数组里手抖多写了个逗号）。原实现把它
// 改名 `.wbmux-corrupt` 后当空清单重建，用户条目就此蒸发。现在必须尽力
// 保住能解析出的合法条目。
func TestSyncCorruptFileKeepsWholeFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "models.json")
	// 尾部多余逗号——非法 JSON，但明显是用户的清单。
	broken := `[{"id":"gpt-5.6-sol","vendor":"Custom","apiKey":"user-key"},]`
	_ = os.WriteFile(path, []byte(broken), 0o644)

	if _, err := Sync(path, "http://x/v1/chat/completions", "tok", []usage.LiveModel{lm("hy3", true)}, nil); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	// 原文必须被完整留档（含用户条目），用户能据此找回。
	got, err := os.ReadFile(path + ".wbmux-corrupt")
	if err != nil {
		t.Fatalf("应留档原文: %v", err)
	}
	if string(got) != broken {
		t.Errorf("留档应是原文：%q", got)
	}
}

// TestSyncLeavesNoTempFile 钉住原子写：成功后不该残留 .wbmux-tmp。
func TestSyncLeavesNoTempFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "models.json")
	if _, err := Sync(path, "http://x/v1/chat/completions", "tok", []usage.LiveModel{lm("hy3", true)}, nil); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if _, err := os.Stat(path + ".wbmux-tmp"); err == nil {
		t.Errorf("原子写成功后不该留下临时文件")
	}
}

// TestRemoveNoopKeepsFile 没有可移除条目时不该写盘（回滚操作同样不该
// 无谓地碰用户文件）。
func TestRemoveNoopKeepsFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "models.json")
	_ = os.WriteFile(path, mustJSON([]map[string]any{{"id": "gpt-5.6-sol"}}), 0o644)
	orig, _ := os.ReadFile(path)
	n, err := Remove(path)
	if err != nil || n != 0 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(orig) {
		t.Errorf("无可移除项时文件应原样：%s", after)
	}
}

func keysOf(m map[string]map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestSyncWritesObjectFormat 钉住写出去的顶层形状必须是 `{"models":[...]}`。
//
// # 为什么（2026-10-16 用户报"ds4.1 的 1M 都到不了"）
//
// 客户端 5.8.3 起改了 models.json 的解析器：
//
//	parseModelsJson = t => (!t || typeof t !== "object" || Array.isArray(t))
//	    ? {models: []} : {models: Array.isArray(t.models) ? t.models : []}
//
// **裸数组会被整个当成空清单**。后果不是"少几条模型"这么轻——条目里的
// contextWindow 与 maxInputTokens 一起丢，客户端回落到内置默认上下文
// （实测约 300k），长会话被提前压缩。wbmux 原来写的就是裸数组。
func TestSyncWritesObjectFormat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.json")
	if _, err := Sync(path, "http://x/v1/chat/completions", "tok",
		[]usage.LiveModel{lm("hy3", true)}, nil); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	raw, _ := os.ReadFile(path)
	if !strings.HasPrefix(strings.TrimSpace(string(raw)), "{") {
		t.Fatalf("顶层必须是对象（客户端新版只认这个），实际：%s", raw)
	}
	// 逐字段确认形状，别只嗅首字符。
	var doc struct {
		Models []map[string]any `json:"models"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("应能按 {models:[...]} 解析：%v", err)
	}
	if len(doc.Models) != 1 || doc.Models[0]["id"] != IDPrefix+"hy3" {
		t.Errorf("models 里应是注入条目：%v", doc.Models)
	}
}

// TestSyncReadsLegacyArrayFormat 旧版裸数组仍要读得动。
//
// 用户从旧客户端升上来时，磁盘上的文件还是数组——读不动就等于把用户的
// 自定义模型条目弄丢（它们是我们"保留"而不是"重写"的那部分）。
func TestSyncReadsLegacyArrayFormat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.json")
	legacy := []map[string]any{
		{"id": "gpt-5.6-sol", "vendor": "Custom", "apiKey": "user-key"},
		{"id": IDPrefix + "stale", "vendor": "Custom"},
	}
	_ = os.WriteFile(path, mustJSON(legacy), 0o644) // 裸数组

	added, err := Sync(path, "http://x/v1/chat/completions", "tok",
		[]usage.LiveModel{lm("hy3", true)}, nil)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if added != 1 {
		t.Fatalf("应注入 1 条，得到 %d", added)
	}
	list := mustParse(t, mustRead(t, path))
	var hasUser, hasStale, hasNew bool
	for _, m := range list {
		switch m["id"] {
		case "gpt-5.6-sol":
			hasUser = true
			if m["apiKey"] != "user-key" {
				t.Errorf("用户条目的 key 被改了：%v", m)
			}
		case IDPrefix + "stale":
			hasStale = true
		case IDPrefix + "hy3":
			hasNew = true
		}
	}
	if !hasUser {
		t.Error("用户自己的条目必须保留")
	}
	if hasStale {
		t.Error("旧的注入条目应被替换掉")
	}
	if !hasNew {
		t.Error("新注入条目缺失")
	}
	// 读进来是数组，写出去应变成对象——升一次就迁移。
	if !strings.HasPrefix(strings.TrimSpace(string(mustRead(t, path))), "{") {
		t.Error("写回时应已迁移成对象格式")
	}
}

// TestParseModelsJSONBothFormats 解析器两种形状都要认，坏内容要如实报 false。
func TestParseModelsJSONBothFormats(t *testing.T) {
	cases := []struct {
		name string
		in   string
		ok   bool
		n    int
	}{
		{"旧版裸数组", `[{"id":"a"},{"id":"b"}]`, true, 2},
		{"新版对象", `{"models":[{"id":"a"}]}`, true, 1},
		{"新版空清单", `{"models":[]}`, true, 0},
		{"null", `null`, false, 0},
		{"空文件", ``, false, 0},
		{"对象但没有 models", `{"foo":1}`, false, 0},
		{"模型不是数组", `{"models":"x"}`, false, 0},
		{"乱码", `{oops`, false, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := parseModelsJSON([]byte(c.in))
			if ok != c.ok {
				t.Fatalf("ok = %v，期望 %v", ok, c.ok)
			}
			if ok && len(got) != c.n {
				t.Errorf("条数 = %d，期望 %d", len(got), c.n)
			}
		})
	}
}

// mustRead 读文件，失败直接炸。
func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读 %s: %v", path, err)
	}
	return raw
}

// TestSyncAddsPaidSelectedModels 验证用户自选的付费模型可注入国内客户端，
// 且正确带上费率倍率后缀，而未选中的付费模型不注入。
func TestSyncAddsPaidSelectedModels(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "models.json")

	intl := []usage.LiveModel{
		{ID: "deepseek-v4.1-flash", Name: "Deepseek-V4.1-Flash", FreeNow: true, Rate: 0.0},
		{ID: "gpt-5.6-sol", Name: "GPT-5.6-Sol", FreeNow: false, Rate: 2.0, Ctx: 200000, Tools: true, Images: true},
		{ID: "grok-4.7", Name: "Grok-4.7", FreeNow: false, Rate: 1.5, Ctx: 128000, Tools: true},
		{ID: "claude-3.7-sonnet", Name: "Claude-3.7-Sonnet", FreeNow: false, Rate: 3.0},
	}

	selected := []string{"gpt-5.6-sol", "grok-4.7"}
	added, err := Sync(path, "http://127.0.0.1:8817/v1/chat/completions", "gui-token", intl, nil, selected)
	if err != nil {
		t.Fatalf("Sync 失败: %v", err)
	}
	// 期望注入 3 个模型：1 个免费 (deepseek) + 2 个自选付费 (gpt-5.6-sol, grok-4.7)
	if added != 3 {
		t.Fatalf("期望注入 3 个模型，实际注入 %d", added)
	}

	raw := mustRead(t, path)
	list := mustParse(t, raw)
	if len(list) != 3 {
		t.Fatalf("期望写入 3 条，实际写入 %d", len(list))
	}

	names := make(map[string]string)
	for _, m := range list {
		id, _ := m["id"].(string)
		name, _ := m["name"].(string)
		names[id] = name
	}

	// 1. 验证免费模型后缀
	if got := names[IDPrefix+"deepseek-v4.1-flash"]; got != "Deepseek-V4.1-Flash（国际免费）" {
		t.Errorf("免费模型显示名不符合预期: %q", got)
	}
	// 2. 验证付费模型带费率后缀
	if got := names[IDPrefix+"gpt-5.6-sol"]; got != "GPT-5.6-Sol（国际 · 2.00x）" {
		t.Errorf("付费模型费率后缀不符合预期: %q", got)
	}
	if got := names[IDPrefix+"grok-4.7"]; got != "Grok-4.7（国际 · 1.50x）" {
		t.Errorf("付费模型费率后缀不符合预期: %q", got)
	}
	// 3. 验证未选中的付费模型不会注入
	if _, exists := names[IDPrefix+"claude-3.7-sonnet"]; exists {
		t.Errorf("未勾选的付费模型不应被注入")
	}
}

// TestSyncSelectedIntlDeduplication 验证当模型同时命中 FreeNow 和 Selected 时的去重逻辑，
// 优先保留免费标记且不重复注入。
func TestSyncSelectedIntlDeduplication(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "models.json")

	intl := []usage.LiveModel{
		{ID: "step-5-preview", Name: "Step-5-Preview", FreeNow: true, Rate: 0.0},
	}

	// 选了 step-5-preview，但它本身当前又是限免模型
	added, err := Sync(path, "http://127.0.0.1:8817/v1/chat/completions", "gui-token", intl, nil, []string{"step-5-preview"})
	if err != nil {
		t.Fatalf("Sync 失败: %v", err)
	}
	if added != 1 {
		t.Fatalf("重复命中应去重只注入 1 个，得到 %d", added)
	}

	raw := mustRead(t, path)
	list := mustParse(t, raw)
	if len(list) != 1 {
		t.Fatalf("条目数应为 1，得到 %d", len(list))
	}
	name, _ := list[0]["name"].(string)
	if name != "Step-5-Preview（国际免费）" {
		t.Errorf("应优先显示免费标记，得到 %q", name)
	}
}

// TestSyncAutoFreeModelInjection 验证当 selectedIntl 包含 auto 时，成功注入智能最速限免虚拟条目。
func TestSyncAutoFreeModelInjection(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "models.json")

	intl := []usage.LiveModel{
		{ID: "deepseek-chat", Name: "DeepSeek V3", FreeNow: true, Rate: 0.0},
	}

	added, err := Sync(path, "http://127.0.0.1:8817/v1/chat/completions", "gui-token", intl, nil, []string{"auto"})
	if err != nil {
		t.Fatalf("Sync 失败: %v", err)
	}
	if added != 2 {
		t.Fatalf("应注入 1 个常规免费模型 + 1 个 auto 虚拟模型，得到 %d", added)
	}

	raw := mustRead(t, path)
	list := mustParse(t, raw)
	foundAuto := false
	for _, m := range list {
		if m["id"] == IDPrefix+"auto" {
			foundAuto = true
			if m["name"] != "⚡ 最速限免智能优选 (Auto-Free)" {
				t.Errorf("auto 条目名称不符: %v", m["name"])
			}
			break
		}
	}
	if !foundAuto {
		t.Errorf("未在注入列表中找到 %s 条目", IDPrefix+"auto")
	}
}

// locked 造一个"需要更高档位"的模型（官方 modelTiers 标了 Pro Only）。
func locked(id string) usage.LiveModel {
	return usage.LiveModel{
		ID: id, Name: id, Rate: 1.33, Locked: true,
		TierBadge: "Pro Only", TierHint: "模型仅面向 Pro 用户开放。",
	}
}

// TestSyncAllowsTierLockedModelsWhenSelected 验证用户主动勾选的高档位模型（如 Pro Only）
// 依然允许注入，且名称带上档位徽章；未勾选且非免费的锁定模型不自动注入。
func TestSyncAllowsTierLockedModelsWhenSelected(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.json")
	intl := []usage.LiveModel{
		lm("deepseek-v4.1-flash", true),
		locked("gpt-6.1-sol"),
		locked("gpt-6-sol"),
		lm("kimi-k3.1-pro", false), // 未锁定的付费模型
	}
	// 用户勾选了 gpt-6.1-sol 和 kimi-k3.1-pro，没勾选 gpt-6-sol
	selected := []string{"gpt-6.1-sol", "kimi-k3.1-pro"}

	added, err := Sync(path, "http://127.0.0.1:1/v1/chat/completions", "tok", intl, nil, selected)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	// 应注入 3 个：1 免费 (deepseek) + 1 自选 Pro (gpt-6.1-sol) + 1 自选普通付费 (kimi)
	if added != 3 {
		t.Fatalf("应注入 3 个，得到 %d", added)
	}
	raw, _ := os.ReadFile(path)
	items := mustParse(t, raw)
	names := map[string]string{}
	for _, m := range items {
		names[m["id"].(string)] = m["name"].(string)
	}
	if !strings.Contains(names[IDPrefix+"gpt-6.1-sol"], "Pro Only") {
		t.Errorf("自选锁定模型的名称应包含 Pro Only 徽标提示，得到 %q", names[IDPrefix+"gpt-6.1-sol"])
	}
	if names[IDPrefix+"gpt-6-sol"] != "" {
		t.Errorf("未勾选的锁定模型不应被自动注入")
	}
}

// TestSyncLockedFreeModelStillInjected 官方若把 Pro Only 模型也送去限免，
// 说明确实放开了——这时 Locked 默认自动注入。
func TestSyncLockedFreeModelStillInjected(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.json")
	m := locked("gpt-6.1-sol")
	m.FreeNow = true

	added, err := Sync(path, "http://127.0.0.1:1/v1/chat/completions", "tok",
		[]usage.LiveModel{m}, nil)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if added != 1 {
		t.Fatalf("限免放宽后应注入，得到 %d", added)
	}
}

// TestSyncOnlyLockedDoesNotTouchFile 未勾选且全是锁定模型时，属于"没东西可注入"，
// 一个字节都不该写——否则会清掉清单里已有的注入条目（2026-10-09 事故口径）。
func TestSyncOnlyLockedDoesNotTouchFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.json")
	original := mustJSON([]map[string]any{
		{"id": IDPrefix + "deepseek-v4.1-flash", "vendor": "Custom"},
	})
	_ = os.WriteFile(path, original, 0o644)
	before, _ := os.ReadFile(path)

	// 未勾选任何模型 (selected 为空)
	added, err := Sync(path, "http://127.0.0.1:1/v1/chat/completions", "tok",
		[]usage.LiveModel{locked("gpt-6-sol")}, nil, nil)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if added != 0 {
		t.Errorf("未勾选时锁定的模型不该注入，得到 %d", added)
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Error("没有可注入的东西时不该改动文件")
	}
}

// TestBuildContextWindowDoc 验证 contextWindow 阶梯档位对象生成：
// 必须严格保证 supportedLengths 为 2 档或 3 档（客户端前端 resolveContextUsageWindowTiers
// 硬编码要求 r.length === 2 || r.length === 3，超出则前端开关完全不渲染），且阶梯按 1000 整千对齐。
func TestBuildContextWindowDoc(t *testing.T) {
	doc := buildContextWindowDoc(1000000)
	lengths, ok := doc["supportedLengths"].([]int)
	if !ok || (len(lengths) != 2 && len(lengths) != 3) {
		t.Fatalf("supportedLengths 档位数量必须为 2 档或 3 档，实际得到 %d 档: %v", len(lengths), doc)
	}
	if doc["defaultLength"] != 1000000 {
		t.Errorf("defaultLength 应为 1000000, 得到 %v", doc["defaultLength"])
	}
	// 验证包含整千阶梯并以 maxInputTokens 结尾
	for _, l := range lengths {
		if l%1000 != 0 {
			t.Errorf("档位值必须为 1000 的倍数以保证前端优雅格式化为 K/M，得到 %d", l)
		}
	}
	last := lengths[len(lengths)-1]
	if last != 1000000 {
		t.Errorf("最后一档应等于上限 1000000，得到 %d", last)
	}

	// 192k 模型（Hy3）
	hy3Doc := buildContextWindowDoc(192000)
	hy3Lengths := hy3Doc["supportedLengths"].([]int)
	if len(hy3Lengths) != 2 && len(hy3Lengths) != 3 {
		t.Errorf("Hy3 阶梯数量应为 2 档或 3 档: %v", hy3Doc)
	}

	// 小窗口模型
	small := buildContextWindowDoc(32000)
	smallLengths := small["supportedLengths"].([]int)
	if len(smallLengths) != 2 && len(smallLengths) != 3 {
		t.Errorf("小窗口模型也应保证 2 档或 3 档: %v", small)
	}
}

// TestSyncCNIntoIntl 验证把国内模型反向注入国际版客户端 models.json：
// 1. 自动过滤纯生图/生视频多媒体模型
// 2. 携带 IDPrefixCN ("wbmux-cn-")
// 3. 剥离旧条目并保留用户原生自定义模型
// 4. 生成规范的 2~3 档整千阶梯 contextWindow
func TestSyncCNIntoIntl(t *testing.T) {
	tempDir := t.TempDir()
	path := filepath.Join(tempDir, "models.json")

	// 模拟已存在用户自建模型与旧 wbmux 注入模型
	initialDoc := map[string]any{
		"models": []map[string]any{
			{"id": "user-custom-1", "name": "我的专属模型", "url": "https://api.openai.com/v1"},
			{"id": "wbmux-cn-old-model", "name": "旧国内模型", "url": "http://127.0.0.1:35907"},
		},
	}
	rawInit, _ := json.Marshal(initialDoc)
	_ = os.WriteFile(path, rawInit, 0o644)

	cnModels := []usage.LiveModel{
		{ID: "minimax-m2.5", Name: "MiniMax-M2.5", Tools: true, Ctx: 200000, MaxOutput: 64000},
		{ID: "kling-video-v1", Name: "快手可灵生视频", Tools: false}, // 纯视频多媒体，应过滤
		{ID: "flux-image-pro", Name: "Flux绘图", Tools: false},  // 纯生图，应过滤
		{ID: "glm-5.1", Name: "GLM-5.1", Tools: true, Ctx: 256000},
	}

	providers := []config.Provider{
		{
			ID:      "byok-test",
			Name:    "自备模型",
			BaseURL: "https://api.example.com/v1",
			APIKey:  "sk-test",
			Models:  []string{"custom-gpt-4o"},
		},
	}

	// 默认未指定自选列表时：自动使用 DefaultCuratedCNModels（minimax-m2.5 和 glm-5.1 在其中）
	added, err := SyncCNIntoIntl(path, "http://127.0.0.1:35907/v1/chat/completions", "tok123", cnModels, providers, nil)
	if err != nil {
		t.Fatalf("SyncCNIntoIntl 失败: %v", err)
	}
	// 期望注入：minimax-m2.5 + glm-5.1 (2个国内精选) + custom-gpt-4o (1个BYOK) = 3个
	if added != 3 {
		t.Errorf("期望注入 3 个模型，实际注入 %d 个", added)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 models.json 失败: %v", err)
	}
	list := mustParse(t, raw)

	// 总条目：保留的 1 个用户模型 + 3 个注入模型 = 4 条
	if len(list) != 4 {
		t.Fatalf("期望保留 4 条模型，实际得到 %d 条: %s", len(list), string(raw))
	}

	foundUser := false
	foundMiniMax := false
	foundGLM := false
	foundBYOK := false
	foundMedia := false

	for _, m := range list {
		id, _ := m["id"].(string)
		if id == "user-custom-1" {
			foundUser = true
		}
		if id == "wbmux-cn-minimax-m2.5" {
			foundMiniMax = true
			if m["maxInputTokens"] != float64(200000) {
				t.Errorf("MiniMax maxInputTokens 期望 200000，实际: %v", m["maxInputTokens"])
			}
			cw, ok := m["contextWindow"].(map[string]any)
			if !ok {
				t.Fatalf("缺少 contextWindow 结构: %v", m)
			}
			lengths := cw["supportedLengths"].([]any)
			if len(lengths) < 2 || len(lengths) > 3 {
				t.Errorf("contextWindow 阶梯数必须为 2 档或 3 档，实际: %d", len(lengths))
			}
		}
		if id == "wbmux-cn-glm-5.1" {
			foundGLM = true
		}
		if strings.Contains(id, "kling") || strings.Contains(id, "image") {
			foundMedia = true
		}
		if id == "wbmux-byok-byok-test-custom-gpt-4o" {
			foundBYOK = true
		}
		if id == "wbmux-cn-old-model" {
			t.Errorf("旧的 wbmux-cn-old-model 不应被保留")
		}
	}

	if !foundUser {
		t.Errorf("用户原有模型 user-custom-1 应被完整保留")
	}
	if !foundMiniMax {
		t.Errorf("国内模型 wbmux-cn-minimax-m2.5 未注入")
	}
	if !foundGLM {
		t.Errorf("国内模型 wbmux-cn-glm-5.1 未注入")
	}
	if !foundBYOK {
		t.Errorf("BYOK 提供方模型未注入")
	}
	if foundMedia {
		t.Errorf("纯多媒体生图/生视频模型未被过滤")
	}

	// 显式指定自选列表：只选 glm-5.1
	addedCustom, err := SyncCNIntoIntl(path, "http://127.0.0.1:35907/v1/chat/completions", "tok123", cnModels, providers, []string{"glm-5.1"})
	if err != nil {
		t.Fatalf("自选同步失败: %v", err)
	}
	if addedCustom != 2 { // 1 个国内自选 glm-5.1 + 1 个 BYOK
		t.Errorf("自选模式期望注入 2 个模型，实际注入 %d 个", addedCustom)
	}
	rawCustom, _ := os.ReadFile(path)
	if strings.Contains(string(rawCustom), "wbmux-cn-minimax-m2.5") {
		t.Errorf("未勾选的 minimax-m2.5 不应被注入")
	}
	if !strings.Contains(string(rawCustom), "wbmux-cn-glm-5.1") {
		t.Errorf("勾选的 glm-5.1 必须被注入")
	}
}

// TestSyncOfficialContextWindowLadder 验证从官方配置读取或模型库对齐后的上下文阶梯准确写入 models.json：
// 1. DeepSeek-V4.1-Flash 必须为 [300000, 1000000]，默认 300000 (300K)
// 2. Grok-4.7 必须为 [200000, 500000]，默认 200000 (200K)
func TestSyncOfficialContextWindowLadder(t *testing.T) {
	tempDir := t.TempDir()
	path := filepath.Join(tempDir, "models.json")

	intlModels := []usage.LiveModel{
		{
			ID:      "deepseek-v4.1-flash-sg",
			Name:    "Deepseek-V4.1-Flash",
			Ctx:     1000000,
			FreeNow: true,
			Tools:   true,
			ContextWindow: &usage.LiveContextWindow{
				DefaultLength:    300000,
				SupportedLengths: []int{300000, 1000000},
			},
		},
		{
			ID:    "grok-4.7",
			Name:  "Grok-4.7",
			Ctx:   500000,
			Tools: true,
		},
	}

	added, err := Sync(path, "http://127.0.0.1:35907/v1/chat/completions", "tok", intlModels, nil, []string{"grok-4.7"})
	if err != nil {
		t.Fatalf("Sync 失败: %v", err)
	}
	if added != 2 {
		t.Fatalf("期望注入 2 个模型，实际: %d", added)
	}

	raw, _ := os.ReadFile(path)
	var doc modelsDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("反序列化 models.json 失败: %v", err)
	}

	foundDS := false
	foundGrok := false
	for _, m := range doc.Models {
		if m["id"] == "wbmux-intl-deepseek-v4.1-flash-sg" {
			foundDS = true
			cw := m["contextWindow"].(map[string]any)
			lengths := cw["supportedLengths"].([]any)
			if len(lengths) != 2 || int(lengths[0].(float64)) != 300000 || int(lengths[1].(float64)) != 1000000 {
				t.Errorf("DeepSeek contextWindow supportedLengths 期望 [300000, 1000000]，实际: %v", lengths)
			}
			if int(cw["defaultLength"].(float64)) != 300000 {
				t.Errorf("DeepSeek contextWindow defaultLength 期望 300000，实际: %v", cw["defaultLength"])
			}
		}
		if m["id"] == "wbmux-intl-grok-4.7" {
			foundGrok = true
			cw := m["contextWindow"].(map[string]any)
			lengths := cw["supportedLengths"].([]any)
			if len(lengths) != 2 || int(lengths[0].(float64)) != 200000 || int(lengths[1].(float64)) != 500000 {
				t.Errorf("Grok contextWindow supportedLengths 期望 [200000, 500000]，实际: %v", lengths)
			}
			if int(cw["defaultLength"].(float64)) != 200000 {
				t.Errorf("Grok contextWindow defaultLength 期望 200000，实际: %v", cw["defaultLength"])
			}
		}
	}
	if !foundDS {
		t.Errorf("未找到注入的 DeepSeek 模型条目")
	}
	if !foundGrok {
		t.Errorf("未找到注入的 Grok 模型条目")
	}
}
