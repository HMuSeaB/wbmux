package inject

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestPanelScriptStartsWithCollapsedPopup 守住 2026-12-11 那个坑：
// 注入完成后文档里只能有胶囊，弹层与 iframe 一律不进 DOM。
//
// 反向验证过——把末尾的 appendChild(pop) 加回来，本测试立刻失败。
func TestPanelScriptStartsWithCollapsedPopup(t *testing.T) {
	script := renderPanelScript("http://127.0.0.1:1234/embed?t=x", "23|url")

	// 只允许追加 badge，不允许在注入阶段追加 pop。
	if !strings.Contains(script, "document.body.appendChild(badge);") {
		t.Fatal("注入脚本应挂上胶囊")
	}
	if strings.Contains(script, "\n  document.body.appendChild(pop);") {
		t.Fatal("注入阶段不应把弹层挂进文档：收起的 400×600 元素会把客户端的居中浮层挤走")
	}
	if !strings.Contains(script, "pop.remove();") || !strings.Contains(script, "frame.remove();") {
		t.Fatal("折叠态必须把弹层和 iframe 一起移出文档")
	}
}

// TestPanelScriptSubstitutesPlaceholders 确认三个占位符都被替换成合法 JS 字面量。
func TestPanelScriptSubstitutesPlaceholders(t *testing.T) {
	embed := "http://127.0.0.1:1234/embed?t=abc&x=\"y\""
	script := renderPanelScript(embed, TagFor(embed))
	if strings.Contains(script, "%%") {
		t.Fatal("占位符没有被全部替换")
	}
	want, _ := json.Marshal(embed)
	if !strings.Contains(script, "const EMBED_URL = "+string(want)+";") {
		t.Fatal("EMBED_URL 应被写成 JSON 字符串（转义引号与 &）")
	}
}
