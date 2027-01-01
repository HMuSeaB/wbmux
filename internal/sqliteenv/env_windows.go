//go:build windows

// Package sqliteenv 构造交给 Electron Node 模式数据库脚本的子进程环境。
//
// wbmux 的数据库脚本（internal/migrate 的 sqlite.js、internal/dataimport 的
// import.js）都通过客户端主程序以 ELECTRON_RUN_AS_NODE=1 执行。子进程不该
// 继承宿主会话注入的 CODEBUDDY_* / WORKBUDDY_* / SANDBOX_* / NODE_OPTIONS
// 等变量，也不该出现重复的 ELECTRON_RUN_AS_NODE（Windows 环境变量名不区分
// 大小写，exec 对重复键取哪个值并无保证）。
//
// 两个包此前各写了一份几乎相同的白名单；这里收成一份，并按平台给出不同
// 策略：Windows 只透传系统级变量；macOS/Linux 保留用户环境、只剥掉会干扰
// Node 运行时的变量（见 env_other.go）。
package sqliteenv

import (
	"os"
	"strings"
)

// nodeModeEnv 是让 Electron 主程序退化成普通 Node 运行时的开关。
const nodeModeEnv = "ELECTRON_RUN_AS_NODE"

// childEnvKeep 是 Windows 上允许传给数据库子进程的系统级环境变量白名单。
//
// 从 WorkBuddy 的终端/会话环境启动 wbmux 时会继承上百个宿主变量以及
// NODE_OPTIONS、ELECTRON_* 开关：这些与 Electron 以 Node 模式跑脚本无关，
// 还可能干扰它（如 NODE_OPTIONS 指向宿主 shim）。白名单只负责不把它们
// 传下去。
var childEnvKeep = map[string]bool{
	"ALLUSERSPROFILE": true, "APPDATA": true, "COMMONPROGRAMFILES": true,
	"COMMONPROGRAMFILES(X86)": true, "COMMONPROGRAMW6432": true, "COMPUTERNAME": true,
	"COMSPEC": true, "HOMEDRIVE": true, "HOMEPATH": true, "LOCALAPPDATA": true,
	"LOGONSERVER": true, "NUMBER_OF_PROCESSORS": true, "OS": true, "PATH": true,
	"PATHEXT": true, "PROCESSOR_ARCHITECTURE": true, "PROCESSOR_IDENTIFIER": true,
	"PROCESSOR_LEVEL": true, "PROCESSOR_REVISION": true, "PROGRAMDATA": true,
	"PROGRAMFILES": true, "PROGRAMFILES(X86)": true, "PROGRAMW6432": true,
	"PUBLIC": true, "SESSIONNAME": true, "SYSTEMDRIVE": true, "SYSTEMROOT": true,
	"TEMP": true, "TMP": true, "USERDOMAIN": true, "USERDOMAIN_ROAMINGPROFILE": true,
	"USERNAME": true, "USERPROFILE": true, "WINDIR": true, "ONEDRIVE": true,
	"ONEDRIVECONSUMER": true, "PSMODULEPATH": true,
}

// ChildEnv 构造数据库子进程的环境变量：系统级白名单 + ELECTRON_RUN_AS_NODE=1。
//
// 不能把 ELECTRON_RUN_AS_NODE=1 直接 append 到原环境末尾了事：重复键的值
// 没有保证；留着旧值（如 ELECTRON_RUN_AS_NODE=0）可能让该开关失效，
// Electron 就当成正常 GUI 启动——脚本永不返回。
func ChildEnv() []string {
	env := os.Environ()
	out := make([]string, 0, len(childEnvKeep)+1)
	for _, kv := range env {
		i := strings.IndexByte(kv, '=')
		if i <= 0 {
			continue // Windows 伪变量（=C: / =ExitCode）不带
		}
		if !childEnvKeep[strings.ToUpper(kv[:i])] {
			continue
		}
		out = append(out, kv)
	}
	return append(out, nodeModeEnv+"=1")
}
