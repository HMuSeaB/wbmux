package dataimport

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

//go:embed assets/import.js
var importScript []byte

var scriptSeq atomic.Uint64

// importSpec 是传给内嵌 Node 脚本的参数。
type importSpec struct {
	DBPath        string    `json:"dbPath"`
	Table         string    `json:"table"`
	Columns       []string  `json:"columns"`
	Rows          [][]any   `json:"rows"`
	Keys          []string  `json:"keys"`
	LibPath       string    `json:"libPath"`
	NativeBinding string    `json:"nativeBinding"`
	Source        string    `json:"source,omitempty"`
	Sheet         string    `json:"sheet,omitempty"`
	KeyColumns    []string  `json:"keyColumns,omitempty"`
	Job           importJob `json:"job"`
}

type importJob struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// importResult 是脚本输出。
type importResult struct {
	Error          string   `json:"error"`
	Created        bool     `json:"created"`
	Seen           int      `json:"seen"`
	Inserted       int      `json:"inserted"`
	Skipped        int      `json:"skipped"`
	AddedColumns   []string `json:"addedColumns"`
	MissingColumns []string `json:"missingColumns"`
}

// sqliteRuntime 是一处可用安装提供的 Electron 与 better-sqlite3 路径。
type sqliteRuntime struct {
	exe           string
	libPath       string
	nativeBinding string
}

func (rt sqliteRuntime) usable() bool {
	return rt.exe != "" && rt.libPath != "" && rt.nativeBinding != ""
}

// findSQLiteRuntime 找一处带 better-sqlite3 的客户端安装。
//
// 与 internal/migrate 同款约束：Electron 主程序与原生模块必须来自同一次安装，
// 混用会因 ABI 不匹配崩在子进程里。
func findSQLiteRuntime(probe *variant.Probe) (sqliteRuntime, error) {
	if probe == nil {
		probe = variant.DefaultProbe()
	}
	var tried []string
	for _, id := range []variant.ID{variant.CN, variant.Intl} {
		inst := probe.Detect(id, "")
		if !inst.Found {
			tried = append(tried, string(id)+": 未安装")
			continue
		}
		base := filepath.Join(inst.ResourcesDir, "app.asar.unpacked", "node_modules", "better-sqlite3")
		rt := sqliteRuntime{
			exe:           inst.Executable,
			libPath:       filepath.Join(base, "lib", "index.js"),
			nativeBinding: filepath.Join(base, "build", "Release", "better_sqlite3.node"),
		}
		if fileExists(rt.exe) && fileExists(rt.libPath) && fileExists(rt.nativeBinding) {
			return rt, nil
		}
		tried = append(tried, string(id)+": 安装内缺少 better-sqlite3")
	}
	return sqliteRuntime{}, fmt.Errorf("找不到可写 SQLite 的客户端安装（%s）；数据导入复用客户端自带的 better-sqlite3，需要本机装有 WorkBuddy 客户端", strings.Join(tried, "；"))
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// runImport 调客户端 Electron（Node 模式）执行导入脚本。
func runImport(rt sqliteRuntime, spec importSpec) (importResult, error) {
	if !rt.usable() {
		return importResult{}, errors.New("缺少可用的 better-sqlite3 运行时")
	}
	spec.LibPath = rt.libPath
	spec.NativeBinding = rt.nativeBinding
	raw, err := json.Marshal(spec)
	if err != nil {
		return importResult{}, fmt.Errorf("序列化导入参数失败: %w", err)
	}

	dir, err := config.Dir()
	if err != nil {
		return importResult{}, err
	}
	tmp := filepath.Join(dir, "tmp")
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return importResult{}, fmt.Errorf("创建临时目录失败: %w", err)
	}
	seq := scriptSeq.Add(1)
	// PID 参与文件名：同一台机器上可能同时跑两个 wbmux 进程（如 wbmux data run
	// 与一次手动 sync），只靠进程内序号会互相覆盖脚本/参数文件。
	scriptPath := filepath.Join(tmp, fmt.Sprintf("dataimport-%d-%d.js", os.Getpid(), seq))
	specPath := filepath.Join(tmp, fmt.Sprintf("dataimport-%d-%d.json", os.Getpid(), seq))
	defer func() {
		_ = os.Remove(scriptPath)
		_ = os.Remove(specPath)
	}()
	if err := os.WriteFile(scriptPath, importScript, 0o600); err != nil {
		return importResult{}, fmt.Errorf("写出导入脚本失败: %w", err)
	}
	if err := os.WriteFile(specPath, raw, 0o600); err != nil {
		return importResult{}, fmt.Errorf("写出导入参数失败: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, rt.exe, scriptPath, specPath)
	cmd.Env = childEnv()
	hideWindow(cmd)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if res, perr := parseImportResult(stdout.Bytes()); perr == nil && res.Error != "" {
			return importResult{}, errors.New(res.Error)
		}
		if ctx.Err() == context.DeadlineExceeded {
			return importResult{}, errors.New("写入 SQLite 超时（10 分钟），数据量过大时可先拆分源文件")
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return importResult{}, fmt.Errorf("SQLite 写入子进程失败: %s", headText(msg, 300))
	}
	res, err := parseImportResult(stdout.Bytes())
	if err != nil {
		return importResult{}, err
	}
	if res.Error != "" {
		return importResult{}, errors.New(res.Error)
	}
	return res, nil
}

func parseImportResult(raw []byte) (importResult, error) {
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var res importResult
		if json.Unmarshal([]byte(line), &res) == nil {
			return res, nil
		}
	}
	return importResult{}, errors.New("导入脚本没有输出可解析的结果")
}

// childEnvKeep 是允许传给数据库子进程的系统级环境变量白名单。
//
// wbmux 若从 WorkBuddy 的终端/会话环境启动，会继承上百个 CODEBUDDY_* /
// WORKBUDDY_* / SANDBOX_* / MSYS_* 等宿主变量以及 NODE_OPTIONS、ELECTRON_* 开关：
// 这些与 Electron 以 Node 模式跑 sqlite.js 无关，还可能干扰它（如 NODE_OPTIONS
// 指向宿主 shim）。白名单只负责不把它们传下去。
//
// 注意：从 agent 工具直接启动的 wbmux gui 实例，任何子进程都会立刻 exit 5
// （2026-12-30 实测，与子进程环境无关）；正确启动方式是经 explorer.exe 跑批处理。
//
// 与 internal/migrate 的同款处理（白名单）。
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

// childEnv 构造数据库子进程的环境变量：系统级白名单 + ELECTRON_RUN_AS_NODE=1。
//
// 不能把 ELECTRON_RUN_AS_NODE=1 直接 append 到原环境末尾了事：Windows 环境变量名
// 不区分大小写，exec 对重复键取哪个值并无保证；留着旧值可能让该开关失效，
// Electron 就当成正常 GUI 启动——脚本永不返回。
func childEnv() []string {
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
	return append(out, "ELECTRON_RUN_AS_NODE=1")
}

func headText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
