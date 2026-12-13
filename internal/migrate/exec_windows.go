//go:build windows

package migrate

import (
	"os/exec"
	"strings"
	"syscall"

	"github.com/HMuSeaB/wbmux/internal/variant"
)

// hideWindow 让子进程不弹控制台窗口。
//
// 图形界面多半是双击启动的，父进程自己已经把控制台藏了；
// 此时子进程再弹一个黑窗口闪一下，用户会以为程序出错。
func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
}

// IsRunning 报告某档位的客户端是不是正在运行。
//
// 结论只用作警告，不阻断：SQLite 跑在 WAL 模式，多进程写同一个库是安全的，
// 真正的影响只是客户端把会话列表读进了内存，要重启才会刷新。
//
// 因此这里刻意"失败即当作没在运行"——误报"请先关闭客户端"比漏报更烦人，
// 用户看到明明关了还被拦会直接不信任这个功能。
//
// 2026-12-11 起两个档位共用可执行文件名 WorkBuddy.exe，只比进程名会把
// "只开了国际版"误报成"国内版也在跑"，于是改成先看数据目录。
func IsRunning(id variant.ID) bool {
	b, err := variant.Get(id)
	if err != nil {
		return false
	}
	if owner, ok := dataDirOwner(b.DataFolderName); ok {
		return owner
	}
	// 拿不到命令行时退回按名字判断（旧行为，宁可信其有）。
	return processNameRunning(b.WinExecutableName + ".exe")
}

// dataDirOwner 报告有没有哪个客户端主进程正用着 folder 这个数据目录。
//
// 判据是主进程命令行里的 `--user-data-dir=<数据目录>`：客户端无论怎么启动
// 都会带这个参数，两个档位的数据目录（~/.workbuddy 与 ~/.workbuddy-ai）
// 又互不包含，比进程名可靠。
//
// ok=false 表示"问不出来"（没有 PowerShell、被策略禁用、超时），
// 由调用方决定退回哪种判断——这不等于"没在运行"。
func dataDirOwner(folder string) (running, ok bool) {
	want := strings.ToLower(folder)
	names := map[string]bool{}
	for _, n := range variant.ExecutableNames() {
		names[strings.ToLower(n)] = true
	}

	// 不用 wmic：Windows 11 已把它列为弃用并从部分镜像里移除，
	// 本机实测 `wmic: command not found`。CIM 是新名字，老系统也有。
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive",
		"-Command", "Get-CimInstance Win32_Process -Filter \"Name='WorkBuddy.exe'\" | "+
			"Select-Object -ExpandProperty CommandLine")
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return false, false
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !cmdLineIsClientMain(line, names) {
			continue
		}
		if cmdLineUsesDataDir(strings.ToLower(line), want) {
			return true, true
		}
	}
	return false, true
}

// cmdLineIsClientMain 判断一行命令行是不是客户端主进程（不是 renderer / gpu 之类）。
//
// 子进程都带 --type=，主进程没有——只看主进程，免得把某个子进程的
// user-data-dir 当成"整个客户端在跑"（其实那也一样，只是更精确些）。
func cmdLineIsClientMain(line string, names map[string]bool) bool {
	if strings.Contains(strings.ToLower(line), "--type=") {
		return false
	}
	lower := strings.ToLower(line)
	for n := range names {
		if strings.Contains(lower, n) {
			return true
		}
	}
	return false
}

// cmdLineUsesDataDir 判断命令行里的 --user-data-dir 是否落在目标数据目录下。
//
// 按路径段比对而不是全文 Contains：`.workbuddy` 是 `.workbuddy-ai` 的前缀，
// 全文匹配会把国际版算成国内版。
//
// 目标目录本身或它的**任意一级子目录**都算——国内版的数据目录有两种形态：
// 主进程给 `~/.workbuddy`，子进程给 `~/.workbuddy/app`，同一台机器上两种都出现过
// （2026-12-11 实测：主进程 `--user-data-dir=C:\…\.workbuddy`，
// renderer 是 `C:\…\.workbuddy\app`）。只认最后一级会把主进程判成"没在跑"。
func cmdLineUsesDataDir(cmdline, wantFolder string) bool {
	const flag = "--user-data-dir"
	idx := strings.Index(cmdline, flag)
	if idx < 0 {
		return false
	}
	rest := strings.TrimLeft(cmdline[idx+len(flag):], "= \t")
	rest = strings.TrimLeft(rest, `"`)
	if end := strings.IndexAny(rest, `" `); end >= 0 {
		rest = rest[:end]
	}
	parts := strings.FieldsFunc(rest, func(r rune) bool { return r == '/' || r == '\\' })
	for _, p := range parts {
		if p == wantFolder {
			return true
		}
	}
	return false
}

// processNameRunning 按镜像名精确比对（兜底路径）。
//
// 命中时 tasklist 输出以镜像名开头的行；未命中时输出一句本地化的提示，
// 那句话里不含镜像名。所以按行首比对，而不是全文 Contains——
// 否则换个系统语言就可能把提示文案误判成"正在运行"。
// 行首之后必须跟分隔符，否则 `WorkBuddy.exe` 会命中 `WorkBuddyAI.exe`。
func processNameRunning(name string) bool {
	cmd := exec.Command("tasklist", "/FI", "IMAGENAME eq "+name, "/NH")
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	want := strings.ToLower(name)
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.ToLower(strings.TrimSpace(line))
		if !strings.HasPrefix(line, want) {
			continue
		}
		rest := line[len(want):]
		if rest == "" || rest[0] == ' ' || rest[0] == '\t' || rest[0] == ',' {
			return true
		}
	}
	return false
}
