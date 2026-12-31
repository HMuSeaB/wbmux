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
	script := renderPanelScript("http://127.0.0.1:1234/embed?t=x", true, "http://127.0.0.1:5678/ui/atelier?t=y", "25|url")

	// 只允许追加托盘 dock，不允许在注入阶段追加 pop / prop。
	if !strings.Contains(script, "document.body.appendChild(dock);") {
		t.Fatal("注入脚本应挂上顶栏托盘")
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

// TestPanelScriptMountsSealEntry：启用时印谱入口（第二颗胶囊）随面板一起挂上。
func TestPanelScriptMountsSealEntry(t *testing.T) {
	script := renderPanelScript("http://127.0.0.1:1234/embed?t=x", true, "http://127.0.0.1:5678/ui/atelier?t=y", "25|url")
	for _, want := range []string{
		"const PROMPTC_ENABLED = true;",
		"wbmux-seal-badge",
		"wbmux-seal-pop",
		"dock.appendChild(badge);",
		"if (seal) dock.appendChild(seal);",
		"sealMounted:",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("面板脚本缺少印谱入口片段: %s", want)
		}
	}
}

// TestPanelScriptDisabledOmitsSeal：没配 promptcDir 时印谱相关 DOM 一律不创建。
func TestPanelScriptDisabledOmitsSeal(t *testing.T) {
	embed := "http://127.0.0.1:1234/embed?t=x"
	tag := TagFor(embed, false, "")
	script := renderPanelScript(embed, false, "", tag)
	if strings.Contains(script, "%%") {
		t.Fatal("占位符没有被全部替换")
	}
	if !strings.Contains(script, "const PROMPTC_ENABLED = false;") {
		t.Fatal("未启用时 PROMPTC_ENABLED 应为 false 字面量")
	}
	// 印谱胶囊与弹层的创建都在 if (PROMPTC_ENABLED) 条件块内
	if !strings.Contains(script, "if (PROMPTC_ENABLED) {\n    seal = document.createElement('div');") {
		t.Fatal("印谱胶囊的创建应被 PROMPTC_ENABLED 包住")
	}
	if !strings.Contains(script, "if (PROMPTC_ENABLED) {\n    prop = makePop('wbmux-seal-pop', '440px', '620px');") {
		t.Fatal("印谱弹层的创建应被 PROMPTC_ENABLED 包住")
	}
	if !strings.Contains(script, "if (seal) dock.appendChild(seal);") {
		t.Fatal("未启用时 dock 不应挂印谱胶囊")
	}
}

// TestPanelScriptSubstitutesPlaceholders 确认占位符都被替换成合法 JS 字面量。
func TestPanelScriptSubstitutesPlaceholders(t *testing.T) {
	embed := "http://127.0.0.1:1234/embed?t=abc&x=\"y\""
	promptc := "http://127.0.0.1:5678/ui/atelier?t=p&q=\"z\""
	script := renderPanelScript(embed, true, promptc, TagFor(embed, true, promptc))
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

// TestPanelScriptEmptyPromptcURL：已启用但 promptc 没在跑 → 地址空串（半透明胶囊 + 点击提示）。
func TestPanelScriptEmptyPromptcURL(t *testing.T) {
	embed := "http://127.0.0.1:1234/embed?t=abc"
	script := renderPanelScript(embed, true, "", TagFor(embed, true, ""))
	if !strings.Contains(script, `const PROMPTC_ENABLED = true;`) {
		t.Fatal("已启用时 PROMPTC_ENABLED 应为 true")
	}
	if !strings.Contains(script, `const PROMPTC_URL = "";`) {
		t.Fatal("promptc 未运行时 PROMPTC_URL 应为空串字面量")
	}
	if strings.Contains(script, "%%") {
		t.Fatal("占位符没有被全部替换")
	}
}

// TestTagForIncludesPromptcURL：promptc 启用状态与地址变化都必须改变标记，触发重注入。
func TestTagForIncludesPromptcURL(t *testing.T) {
	embed := "http://127.0.0.1:1234/embed?t=x"
	a := TagFor(embed, true, "http://127.0.0.1:5678/ui/atelier?t=one")
	b := TagFor(embed, true, "http://127.0.0.1:5678/ui/atelier?t=two")
	c := TagFor(embed, true, "")
	d := TagFor(embed, false, "")
	if a == b || a == c || a == d || b == c || b == d || c == d {
		t.Fatal("TagFor 必须随 promptc 启用状态与地址变化")
	}
	if d != PanelVersion+"|"+embed+"|" {
		t.Fatalf("未启用时标记应为 %q，得到 %q", PanelVersion+"|"+embed+"|", d)
	}
	if !strings.HasPrefix(a, PanelVersion+"|") {
		t.Fatal("标记应以当前 PanelVersion 开头")
	}
}
