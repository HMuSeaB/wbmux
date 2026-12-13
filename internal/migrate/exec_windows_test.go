//go:build windows

package migrate

import "testing"

// TestCmdLineUsesDataDir 守住 2026-12-11 那个误报：
// `.workbuddy` 是 `.workbuddy-ai` 的前缀，全文匹配会把国际版算成国内版，
// 于是只开了国际版时工作区页仍然报"客户端正在运行"、按钮全锁。
func TestCmdLineUsesDataDir(t *testing.T) {
	cases := []struct {
		name    string
		cmdline string
		folder  string
		want    bool
	}{
		{
			name:    "国内版主进程",
			cmdline: `d:\tools\workbuddy\workbuddy.exe --user-data-dir=c:\users\36230\.workbuddy\app --remote-debugging-port=0`,
			folder:  ".workbuddy",
			want:    true,
		},
		{
			name:    "国际版主进程不能被当成国内版",
			cmdline: `d:\tools\workbuddy\workbuddy.exe --user-data-dir=c:\users\36230\.workbuddy-ai --remote-debugging-port=0`,
			folder:  ".workbuddy",
			want:    false,
		},
		{
			name:    "国际版认自己",
			cmdline: `d:\tools\workbuddy\workbuddy.exe --user-data-dir=c:\users\36230\.workbuddy-ai`,
			folder:  ".workbuddy-ai",
			want:    true,
		},
		{
			name:    "带引号且路径末尾有反斜杠",
			cmdline: `"d:\tools\workbuddy\workbuddy.exe" --user-data-dir="c:\users\x\.workbuddy\" --type=renderer`,
			folder:  ".workbuddy",
			want:    true,
		},
		{
			name:    "国内版的 app 子目录也算（renderer 的写法）",
			cmdline: `"d:\tools\workbuddy\workbuddy.exe" --type=renderer --user-data-dir="c:\users\36230\.workbuddy\app"`,
			folder:  ".workbuddy",
			want:    true,
		},
		{
			name:    "没有该参数",
			cmdline: `d:\tools\workbuddy\workbuddy.exe`,
			folder:  ".workbuddy",
			want:    false,
		},
	}
	for _, c := range cases {
		if got := cmdLineUsesDataDir(c.cmdline, c.folder); got != c.want {
			t.Errorf("%s: cmdLineUsesDataDir(%q, %q) = %v, 期望 %v", c.name, c.cmdline, c.folder, got, c.want)
		}
	}
}

// TestCmdLineIsClientMain 子进程不该被当成"客户端主进程在跑"。
func TestCmdLineIsClientMain(t *testing.T) {
	names := map[string]bool{"workbuddy.exe": true, "workbuddyai.exe": true}
	main := `d:\tools\workbuddy\workbuddy.exe --user-data-dir=c:\users\36230\.workbuddy\app`
	if !cmdLineIsClientMain(main, names) {
		t.Fatal("主进程应被识别")
	}
	child := `"d:\tools\workbuddy\workbuddy.exe" --type=renderer --user-data-dir="c:\users\36230\.workbuddy\app"`
	if cmdLineIsClientMain(child, names) {
		t.Fatal("--type=renderer 是子进程，不该算主进程")
	}
}
