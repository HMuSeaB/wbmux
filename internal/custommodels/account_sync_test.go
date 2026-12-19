package custommodels

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/HMuSeaB/wbmux/internal/usage"
)

func TestSyncWithAccountsInjectsSelectedModels(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "models.json")
	chatURL := "http://127.0.0.1:35907/v1/chat/completions"

	groups := []AccountModelGroup{{
		Side:        "cn",
		AccountID:   "acc_spare-1",
		AccountName: "备用号",
		Models: []usage.LiveModel{
			{ID: "deepseek-v4.1-flash", Name: "Deepseek-V4.1-Flash", Tools: true, Images: true, Ctx: 1000000, MaxOutput: 64000,
				SupportsReasoning: true, OnlyReasoning: true,
				Reasoning: json.RawMessage(`{"canDisableThinking":true,"defaultEffort":"high","summary":"auto","supportedEfforts":["low","high","max"]}`)},
			{ID: "not-selected", Name: "Not Selected", Tools: true, Images: false, Ctx: 128000},
		},
		Selected: []string{"deepseek-v4.1-flash"},
	}}

	added, err := SyncWithAccounts(path, chatURL, "tok", nil, nil, nil, groups)
	if err != nil {
		t.Fatalf("SyncWithAccounts: %v", err)
	}
	if added != 1 {
		t.Fatalf("应只注入勾选的 1 个模型，得到 %d", added)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 models.json: %v", err)
	}
	var doc modelsDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("解析 models.json: %v", err)
	}
	if len(doc.Models) != 1 {
		t.Fatalf("应有 1 条，得到 %d: %s", len(doc.Models), raw)
	}
	got := doc.Models[0]
	wantID := AccountEntryID("cn", "acc_spare-1", "deepseek-v4.1-flash")
	if got["id"] != wantID {
		t.Errorf("条目 id = %v，期望 %s", got["id"], wantID)
	}
	if name, _ := got["name"].(string); !strings.Contains(name, "备用号") {
		t.Errorf("条目名称应带账号昵称，得到 %q", name)
	}
	if got["url"] != chatURL || got["apiKey"] != "tok" || got["vendor"] != "Custom" || got["useCustomProtocol"] != true {
		t.Errorf("代理转发字段不对: %v", got)
	}
	if got["supportsToolCall"] != true || got["supportsImages"] != true {
		t.Errorf("能力开关应照抄模型元数据: %v", got)
	}
	if got["supportsReasoning"] != true || got["onlyReasoning"] != true {
		t.Errorf("账号路由条目必须带思考能力，否则推理模型不思考: %v", got)
	}
	if reasoning, ok := got["reasoning"].(map[string]any); !ok || reasoning["defaultEffort"] != "high" {
		t.Errorf("reasoning 对象应原样带出: %v", got["reasoning"])
	}
	if got["maxInputTokens"] != float64(1000000) || got["maxOutputTokens"] != float64(64000) {
		t.Errorf("上下文上限应照抄模型元数据: %v", got)
	}

	// 取消全部勾选且无其他来源：一个字节都不该写（保留旧注入条目）。
	before, _ := os.ReadFile(path)
	added2, err := SyncWithAccounts(path, chatURL, "tok", nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("空来源 SyncWithAccounts: %v", err)
	}
	if added2 != 0 {
		t.Errorf("空来源不应注入任何条目，得到 %d", added2)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Errorf("无来源时不应改写 models.json")
	}

	// 有其他来源（国际免费模型）时，已取消的其他账号条目会被清掉。
	added3, err := SyncWithAccounts(path, chatURL, "tok", []usage.LiveModel{{ID: "hy4free", Name: "Hy4Free", FreeNow: true}}, nil, nil, nil)
	if err != nil {
		t.Fatalf("SyncWithAccounts 清理: %v", err)
	}
	if added3 != 1 {
		t.Fatalf("应只剩 1 个免费模型，得到 %d", added3)
	}
	out, _ := os.ReadFile(path)
	if strings.Contains(string(out), AccountEntryID("cn", "acc_spare-1", "deepseek-v4.1-flash")) {
		t.Errorf("取消勾选后旧的账号路由条目应被清理：%s", out)
	}
}
