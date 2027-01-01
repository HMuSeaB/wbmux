//go:build !windows

package sqliteenv

import (
	"os"
	"strings"
)

// nodeModeEnv 是让 Electron 主程序退化成普通 Node 运行时的开关。
const nodeModeEnv = "ELECTRON_RUN_AS_NODE"

// dropKeys 是 macOS/Linux 上必须从父进程环境里剥掉的变量。
//
// 与 Windows 的白名单不同，POSIX 侧很多运行必需变量（HOME、TMPDIR、LANG、
// USER、XDG_*、macOS 的 __CF_USER_TEXT_ENCODING 等）不能按固定清单枚举，
// 所以改成保留用户环境、只去掉会干扰 Electron Node 运行时的几类：
//   - ELECTRON_RUN_AS_NODE 本身（避免重复键，末尾统一追加 =1）；
//   - Node 注入项（NODE_OPTIONS / NODE_EXTRA_CA_CERTS / NODE_TLS_REJECT_UNAUTHORIZED）；
//   - 代理变量（本地 SQLite 脚本不走网络，也不该继承沙箱/宿主代理）；
//   - 宿主会话前缀（CODEBUDDY_* / WORKBUDDY_* / SANDBOX_*）。
var dropKeys = map[string]bool{
	"ELECTRON_RUN_AS_NODE":         true,
	"NODE_OPTIONS":                 true,
	"NODE_EXTRA_CA_CERTS":          true,
	"NODE_TLS_REJECT_UNAUTHORIZED": true,
	"HTTP_PROXY":                   true,
	"HTTPS_PROXY":                  true,
	"ALL_PROXY":                    true,
	"NO_PROXY":                     true,
}

var dropPrefixes = []string{"CODEBUDDY_", "WORKBUDDY_", "SANDBOX_", "WBNET_"}

// ChildEnv 构造数据库子进程的环境变量：保留用户环境、剥掉宿主注入项，
// 再追加恰好一个 ELECTRON_RUN_AS_NODE=1。
func ChildEnv() []string {
	env := os.Environ()
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		i := strings.IndexByte(kv, '=')
		if i <= 0 {
			continue
		}
		key := strings.ToUpper(kv[:i])
		if dropKeys[key] {
			continue
		}
		skip := false
		for _, p := range dropPrefixes {
			if strings.HasPrefix(key, p) {
				skip = true
				break
			}
		}
		if skip {
			continue
		}
		out = append(out, kv)
	}
	return append(out, nodeModeEnv+"=1")
}
