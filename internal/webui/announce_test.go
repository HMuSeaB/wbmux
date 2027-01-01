package webui

import (
	"strings"
	"testing"
)

// TestAnnouncementIncludedInIndexPage 守住版本公告：页面必须带上手动入口，
// 打包后的脚本必须包含适配版本、下载地址与使用边界说明，避免下次改资源时漏掉。
func TestAnnouncementIncludedInIndexPage(t *testing.T) {
	page, err := RenderIndexPage()
	if err != nil {
		t.Fatalf("RenderIndexPage: %v", err)
	}
	html := string(page)
	wants := []string{
		`id="btn-compat"`,
		`id="btn-announce"`,
		"wbmux 更新公告",
		"wbmux 适配公告（长期有效）",
		"长期公告",
		"WorkBuddy 5.13.2",
		"5.14+ 暂不适配",
		"https://www.codebuddy.cn/docs/workbuddy/Download-History",
		"WorkBuddy-win32-x64-user-5.13.2.46730741-396a5079.exe",
		"https://github.com/HMuSeaB/wbmux/releases/tag/v1.26.0",
		"只支持模型转发",
		"不支持在同一个客户端里随意切换国内 / 国际",
		"https://github.com/HMuSeaB/wbmux/issues",
		"永久删除（不进回收站）",
		"记忆库",
		"wbmux memory mcp",
		"会话交接",
		"429 / 402",
		"仅本次请求换号",
		"额度 / 用量 / 操作 / 会话",
		"promptcDir",
		"「印谱」胶囊",
		"按已用占比",
		"SQLite 子进程",
	}
	for _, w := range wants {
		if !strings.Contains(html, w) {
			t.Errorf("页面缺少公告内容：%q", w)
		}
	}
}
