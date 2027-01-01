package sqliteenv

import (
	"os"
	"runtime"
	"strings"
	"testing"
)

// TestChildEnvStripsHostSessionVars 钉住数据库子进程的环境清理：从 WorkBuddy
// 会话终端启动 wbmux 时，宿主会带进整套 CODEBUDDY_* / WORKBUDDY_* / SANDBOX_*
// 与 NODE_OPTIONS，这些不该传给跑 sqlite.js 的 Electron。子进程环境恰好带一个
// ELECTRON_RUN_AS_NODE=1；Windows 只保留系统白名单，POSIX 保留用户环境
// （HOME 等运行必需变量不能被剥掉，否则 Linux/macOS 会起不来）。
func TestChildEnvStripsHostSessionVars(t *testing.T) {
	t.Setenv("CODEBUDDY_SESSION_ID", "sess-1")
	t.Setenv("WORKBUDDY_APP_LIFETIME_JOB", `Local\WBAppJob-1`)
	t.Setenv("SANDBOX_CENTER_IPC_ADDRESS", `\\.\pipe\x`)
	t.Setenv("WBNET_CLI", "0")
	t.Setenv("NODE_OPTIONS", `--require="shim.cjs"`)
	t.Setenv("NODE_EXTRA_CA_CERTS", `C:/ca.pem`)
	t.Setenv("NODE_TLS_REJECT_UNAUTHORIZED", "0")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:44029")
	t.Setenv("ELECTRON_RUN_AS_NODE", "0")
	t.Setenv("WBMUX_TEST_KEEP", "1")

	env := ChildEnv()
	got := map[string]string{}
	nodeCount := 0
	for _, kv := range env {
		i := strings.IndexByte(kv, '=')
		if i <= 0 {
			t.Errorf("不应包含无键环境项: %q", kv)
			continue
		}
		k := strings.ToUpper(kv[:i])
		if k == "ELECTRON_RUN_AS_NODE" {
			nodeCount++
		}
		got[k] = kv[i+1:]
	}
	for _, k := range []string{"CODEBUDDY_SESSION_ID", "WORKBUDDY_APP_LIFETIME_JOB", "SANDBOX_CENTER_IPC_ADDRESS",
		"WBNET_CLI", "NODE_OPTIONS", "NODE_EXTRA_CA_CERTS", "NODE_TLS_REJECT_UNAUTHORIZED", "HTTP_PROXY"} {
		if _, ok := got[k]; ok {
			t.Errorf("子进程环境不应带上宿主变量 %s", k)
		}
	}
	if nodeCount != 1 || got["ELECTRON_RUN_AS_NODE"] != "1" {
		t.Errorf("应恰好有一个 ELECTRON_RUN_AS_NODE=1，得到 count=%d value=%q", nodeCount, got["ELECTRON_RUN_AS_NODE"])
	}
	if runtime.GOOS == "windows" {
		if _, ok := got["WBMUX_TEST_KEEP"]; ok {
			t.Errorf("白名单外的自定义变量不应传给子进程")
		}
		if got["USERPROFILE"] == "" || got["SYSTEMROOT"] == "" {
			t.Errorf("系统级变量应保留，得到 USERPROFILE=%q SYSTEMROOT=%q", got["USERPROFILE"], got["SYSTEMROOT"])
		}
		return
	}
	// macOS / Linux：用户环境要保留，运行必需变量不能被白名单误剥。
	if _, ok := got["WBMUX_TEST_KEEP"]; !ok {
		t.Errorf("POSIX 下应保留白名单外的普通用户变量")
	}
	if home := os.Getenv("HOME"); home != "" && got["HOME"] != home {
		t.Errorf("POSIX 下应保留 HOME，得到 %q", got["HOME"])
	}
}
