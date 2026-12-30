package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	_ "embed"

	"github.com/HMuSeaB/wbmux/internal/config"
	"github.com/HMuSeaB/wbmux/internal/variant"
)

//go:embed assets/memory.js
var script []byte

// scriptSeq 是临时文件名序号：同一台机器可能同时跑索引与界面查询，
// 固定文件名会互相覆盖（internal/migrate 踩过同款坑）。
var scriptSeq atomic.Uint64

// nodeModeEnv 让 Electron 主程序退化成普通 Node 运行时。
const nodeModeEnv = "ELECTRON_RUN_AS_NODE"

// NodeExeEnv 可显式指定跑脚本的 Node 运行时（Electron 主程序或任意 Node 22+）。
// 测试与非标准安装用；不设则自动探测本机 WorkBuddy 安装。
const NodeExeEnv = "WBMUX_NODE_EXE"

// findNodeExe 找可用的 Node 运行时。
//
// 优先环境变量；否则用本机 WorkBuddy（国内/国际）的主程序，在
// ELECTRON_RUN_AS_NODE=1 下它就是 Node 22，自带 node:sqlite（SQLite 3.50，
// 含 FTS5 与 trigram 分词器）。这与 dataimport 用的 better-sqlite3 不同——
// 5.13+ 的安装已经不带 better-sqlite3 了（见 internal/migrate/sqlite.go 注释），
// 所以记忆库只走 node:sqlite，要求客户端 5.13+。
func findNodeExe(probe *variant.Probe) (string, error) {
	if p := strings.TrimSpace(os.Getenv(NodeExeEnv)); p != "" {
		if fileExists(p) {
			return p, nil
		}
		return "", fmt.Errorf("%s 指向的文件不存在：%s", NodeExeEnv, p)
	}
	if probe == nil {
		probe = variant.DefaultProbe()
	}
	var tried []string
	for _, id := range []variant.ID{variant.CN, variant.Intl} {
		inst := probe.Detect(id, "")
		if inst.Found && inst.Executable != "" && fileExists(inst.Executable) {
			return inst.Executable, nil
		}
		tried = append(tried, string(id)+": 未找到可用安装")
	}
	return "", fmt.Errorf("找不到 WorkBuddy 客户端（记忆库借它的 Node 运行时读写 SQLite，需要 5.13+ 安装）：%s", strings.Join(tried, "；"))
}

func fileExists(p string) bool {
	if p == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// runScript 把内嵌脚本与 spec 写到 ~/.wbmux/tmp，再交给客户端主程序（Node 模式）执行。
// 返回 stdout 最后一行可解析的 JSON；脚本自身报错（{error}）会变成 error。
func runScript(probe *variant.Probe, spec any, timeout time.Duration) ([]byte, error) {
	exe, err := findNodeExe(probe)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	dir, err := config.Dir()
	if err != nil {
		return nil, err
	}
	tmp := filepath.Join(dir, "tmp")
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return nil, fmt.Errorf("创建临时目录失败: %w", err)
	}
	seq := scriptSeq.Add(1)
	base := fmt.Sprintf("memory-%d-%d", os.Getpid(), seq)
	scriptPath := filepath.Join(tmp, base+".js")
	specPath := filepath.Join(tmp, base+".json")
	defer func() {
		_ = os.Remove(scriptPath)
		_ = os.Remove(specPath)
	}()
	if err := os.WriteFile(scriptPath, script, 0o600); err != nil {
		return nil, fmt.Errorf("写出脚本失败: %w", err)
	}
	if err := os.WriteFile(specPath, raw, 0o600); err != nil {
		return nil, fmt.Errorf("写出参数失败: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, scriptPath, specPath)
	// 必须去掉宿主环境里的开关与 NODE_OPTIONS：前者会让子进程行为错乱，
	// 后者在沙箱环境的 shell 里可能指向别的 shim（见 internal/migrate 的同款处理）。
	cmd.Env = append(envWithout(os.Environ(), nodeModeEnv, "NODE_OPTIONS"), nodeModeEnv+"=1")
	hideWindow(cmd)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	runErr := cmd.Run()
	if line := lastJSONLine(stdout.Bytes()); line != nil {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(line, &e) == nil && e.Error != "" {
			return nil, errors.New(e.Error)
		}
		if runErr == nil {
			return line, nil
		}
	}
	if ctx.Err() == context.DeadlineExceeded {
		return nil, fmt.Errorf("记忆库脚本超时（%s）", timeout)
	}
	if runErr != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = runErr.Error()
		}
		return nil, fmt.Errorf("记忆库脚本执行失败：%s", head(msg, 300))
	}
	return nil, errors.New("记忆库脚本没有输出可解析的结果")
}

// lastJSONLine 从输出里取最后一行可解析的 JSON。
// Electron 在 Node 模式下可能往 stdout 打自己的告警，结论总在最后一行。
func lastJSONLine(raw []byte) []byte {
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(line, "{") {
			continue
		}
		if json.Valid([]byte(line)) {
			return []byte(line)
		}
	}
	return nil
}

// envWithout 复制环境变量并去掉指定键（Windows 下键名不区分大小写）。
func envWithout(env []string, keys ...string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		drop := false
		if i := strings.IndexByte(kv, '='); i > 0 {
			for _, k := range keys {
				if strings.EqualFold(kv[:i], k) {
					drop = true
					break
				}
			}
		}
		if !drop {
			out = append(out, kv)
		}
	}
	return out
}

func head(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
