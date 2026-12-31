package inject

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestPanelScriptStartsWithCollapsedPopup 守住 2026-12-11 那个坑：
// 注入完成后文档里只能有顶栏托盘（胶囊），弹层与 iframe 一律不进 DOM。
//
// 反向验证过——把末尾的 appendChild(pop) 加回来，本测试立刻失败。
func TestPanelScriptStartsWithCollapsedPopup(t *testing.T) {
	script := renderPanelScript("http://127.0.0.1:1234/embed?t=x", "http://127.0.0.1:5678/ui/atelier?t=y", "24|url")

	// 只允许追加托盘 dock，不允许在注入阶段追加 pop / prop。
	if !strings.Contains(script, "document.body.appendChild(dock);") {
		t.Fatal("注入脚本应挂上顶栏托盘（含 wbmux 与印谱两颗胶囊）")
	}
	// 末尾初始化段（dock.appendChild(badge) 之后）只能挂 dock，不能挂弹层。
	tailIdx := strings.Index(script, "dock.appendChild(badge);")
	if tailIdx < 0 {
		t.Fatal("找不到托盘初始化段")
	}
	tail := script[tailIdx:]
	if strings.Contains(tail, "appendChild(pop)") || strings.Contains(tail, "appendChild(prop)") {
		t.Fatal("注入阶段不应把弹层挂进文档：收起的 400×600 元素会把客户端的居中浮层挤走")
	}
	if !strings.Contains(script, "pop.remove();") || !strings.Contains(script, "frame.remove();") {
		t.Fatal("折叠态必须把 wbmux 弹层和 iframe 一起移出文档")
	}
	if !strings.Contains(script, "prop.remove();") || !strings.Contains(script, "pframe.remove();") {
		t.Fatal("折叠态必须把印谱弹层和 iframe 一起移出文档")
	}
}

// TestPanelScriptMountsSealEntry 确认印谱入口（第二颗胶囊）随面板一起挂上。
func TestPanelScriptMountsSealEntry(t *testing.T) {
	script := renderPanelScript("http://127.0.0.1:1234/embed?t=x", "http://127.0.0.1:5678/ui/atelier?t=y", "24|url")
	for _, want := range []string{
		"wbmux-seal-badge",
		"wbmux-seal-pop",
		"dock.appendChild(badge);",
		"dock.appendChild(seal);",
		"sealMounted:",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("面板脚本缺少印谱入口片段: %s", want)
		}
	}
}

// TestPanelScriptSubstitutesPlaceholders 确认四个占位符都被替换成合法 JS 字面量。
func TestPanelScriptSubstitutesPlaceholders(t *testing.T) {
	embed := "http://127.0.0.1:1234/embed?t=abc&x=\"y\""
	promptc := "http://127.0.0.1:5678/ui/atelier?t=p&q=\"z\""
	script := renderPanelScript(embed, promptc, TagFor(embed, promptc))
	if strings.Contains(script, "%%") {
		t.Fatal("占位符没有被全部替换")
	}
	wantEmbed, _ := json.Marshal(embed)
	if !strings.Contains(script, "const EMBED_URL = "+string(wantEmbed)+";") {
		t.Fatal("EMBED_URL 应被写成 JSON 字符串（转义引号与 &）")
	}
	wantPromptc, _ := json.Marshal(promptc)
	if !strings.Contains(script, "const PROMPTC_URL = "+string(wantPromptc)+";") {
		t.Fatal("PROMPTC_URL 应被写成 JSON 字符串（转义引号与 &）")
	}
}

// TestPanelScriptEmptyPromptcURL：promptc 没运行时也要能注入，只是印谱地址为空串。
func TestPanelScriptEmptyPromptcURL(t *testing.T) {
	embed := "http://127.0.0.1:1234/embed?t=abc"
	script := renderPanelScript(embed, "", TagFor(embed, ""))
	if !strings.Contains(script, `const PROMPTC_URL = "";`) {
		t.Fatal("promptc 未运行时 PROMPTC_URL 应为空串字面量")
	}
	if strings.Contains(script, "%%") {
		t.Fatal("占位符没有被全部替换")
	}
}

// TestTagForIncludesPromptcURL：promptc 地址变化（重启换端口/令牌）必须改变标记，触发重注入。
func TestTagForIncludesPromptcURL(t *testing.T) {
	embed := "http://127.0.0.1:1234/embed?t=x"
	a := TagFor(embed, "http://127.0.0.1:5678/ui/atelier?t=one")
	b := TagFor(embed, "http://127.0.0.1:5678/ui/atelier?t=two")
	c := TagFor(embed, "")
	if a == b || a == c || b == c {
		t.Fatal("TagFor 必须随 promptc 地址变化")
	}
	if !strings.HasPrefix(a, PanelVersion+"|") {
		t.Fatal("标记应以当前 PanelVersion 开头")
	}
}
