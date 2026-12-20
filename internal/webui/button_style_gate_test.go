package webui

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

// buttonSkinProps 是按钮“皮肤”属性：颜色、背景、边框、圆角、阴影、字重。
// 页面按钮必须通过 style.css 的统一语义类（primary / ghost / danger /
// btn-hero）取样式，不允许在 HTML 或 JS 里写行内覆盖，否则各页面很快又会
// 长出蓝的、绿的、金的一堆渐变按钮。尺寸类的行内微调暂不在此门禁范围。
var buttonSkinProps = map[string]bool{
	"background":       true,
	"background-color": true,
	"background-image": true,
	"color":            true,
	"border":           true,
	"border-color":     true,
	"border-width":     true,
	"border-style":     true,
	"border-radius":    true,
	"box-shadow":       true,
	"font-weight":      true,
}

func inlineButtonSkinProps(style string) []string {
	var bad []string
	for _, decl := range strings.Split(style, ";") {
		decl = strings.TrimSpace(decl)
		if decl == "" {
			continue
		}
		idx := strings.Index(decl, ":")
		if idx <= 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(decl[:idx]))
		if buttonSkinProps[key] {
			bad = append(bad, key)
		}
	}
	return bad
}

func buttonGateLine(src string, pos int) int {
	return strings.Count(src[:pos], "\n") + 1
}

// TestButtonStyleGate 是按钮风格门禁：
//  1. style.css 必须保留统一按钮基础变量与四个语义变体；
//  2. assets/index.html 的 <button> 标签不能写行内皮肤覆盖；
//  3. assets/js 中 el("button", {...}) 的 style 字符串也不能写行内皮肤覆盖。
//
// 该测试由 go test ./... 在 CI 的 Linux/Windows/macOS 测试矩阵里自动执行。
func TestButtonStyleGate(t *testing.T) {
	cssBytes, err := assets.ReadFile("assets/css/style.css")
	if err != nil {
		t.Fatalf("读取 style.css 失败: %v", err)
	}
	cssText := string(cssBytes)
	for _, want := range []string{
		"--btn-bg:",
		"button.primary",
		"button.ghost",
		"button.danger",
		"button.btn-hero",
	} {
		if !strings.Contains(cssText, want) {
			t.Errorf("style.css 缺少统一按钮样式锚点 %q；按钮变体必须集中在 style.css", want)
		}
	}

	var violations []string
	report := func(file string, line int, where, style string, bad []string) {
		violations = append(violations, fmt.Sprintf("%s:%d %s 行内按钮皮肤属性 %v（style=%q）", file, line, where, bad, style))
	}

	// 1) 静态 HTML 里的 <button ... style="...">
	htmlBytes, err := assets.ReadFile("assets/index.html")
	if err != nil {
		t.Fatalf("读取 index.html 失败: %v", err)
	}
	htmlText := string(htmlBytes)
	reButtonTag := regexp.MustCompile(`(?is)<button\b[^>]*>`)
	reStyleAttr := regexp.MustCompile(`(?is)\bstyle\s*=\s*"([^"]*)"`)
	for _, loc := range reButtonTag.FindAllStringIndex(htmlText, -1) {
		tag := htmlText[loc[0]:loc[1]]
		for _, sm := range reStyleAttr.FindAllStringSubmatchIndex(tag, -1) {
			style := tag[sm[2]:sm[3]]
			if bad := inlineButtonSkinProps(style); len(bad) > 0 {
				pos := loc[0] + sm[0]
				report("assets/index.html", buttonGateLine(htmlText, pos), "<button>", style, bad)
			}
		}
	}

	// 2) JS 里 el("button", { ... style: "..." })
	reElButton := regexp.MustCompile(`el\(\s*["']button["']\s*,\s*\{`)
	reJSButtonStyle := regexp.MustCompile(`(?s)\bstyle\s*:\s*"([^"]*)"`)
	for _, mod := range jsModuleOrder {
		data, err := assets.ReadFile(mod)
		if err != nil {
			t.Fatalf("读取 %s 失败: %v", mod, err)
		}
		src := string(data)
		for _, loc := range reElButton.FindAllStringIndex(src, -1) {
			open := strings.LastIndex(src[loc[0]:loc[1]], "{")
			if open < 0 {
				continue
			}
			start := loc[0] + open
			end := matchingBrace(src, start)
			if end < 0 {
				t.Errorf("%s:%d 无法定位 el(\"button\") 选项对象", mod, buttonGateLine(src, loc[0]))
				continue
			}
			options := src[start:end]
			for _, sm := range reJSButtonStyle.FindAllStringSubmatchIndex(options, -1) {
				style := options[sm[2]:sm[3]]
				if bad := inlineButtonSkinProps(style); len(bad) > 0 {
					report(mod, buttonGateLine(src, start+sm[0]), "el(\"button\")", style, bad)
				}
			}
		}
		// 3) JS 字符串模板里的 raw <button ...>
		for _, loc := range reButtonTag.FindAllStringIndex(src, -1) {
			tag := src[loc[0]:loc[1]]
			for _, sm := range reStyleAttr.FindAllStringSubmatchIndex(tag, -1) {
				style := tag[sm[2]:sm[3]]
				if bad := inlineButtonSkinProps(style); len(bad) > 0 {
					report(mod, buttonGateLine(src, loc[0]+sm[0]), "<button>", style, bad)
				}
			}
		}
	}

	for _, v := range violations {
		t.Error(v)
	}
	if len(violations) > 0 {
		t.Errorf("发现 %d 处行内按钮样式；请改用 style.css 的 primary / ghost / danger / btn-hero 变体", len(violations))
	}
}

// matchingBrace 从 src[start] 的 '{' 起找配对的 '}'，跳过字符串与转义字符。
func matchingBrace(src string, start int) int {
	if start < 0 || start >= len(src) || src[start] != '{' {
		return -1
	}
	depth := 0
	var quote byte
	escaped := false
	for i := start; i < len(src); i++ {
		c := src[i]
		if quote != 0 {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'', '`':
			quote = c
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return -1
}
