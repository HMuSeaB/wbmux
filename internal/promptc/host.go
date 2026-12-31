package promptc

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/HMuSeaB/wbmux/internal/config"
)

// Managed 是一个由 wbmux 拉起的 promptc serve 子进程。
//
// 只在「用户没自己起过 promptc」时创建：Lookup() 已经能探到活着的服务
// （~/.promptc/run.json + /api/health）就不托管，避免双开抢 run.json。
type Managed struct {
	cmd     *exec.Cmd
	logFile *os.File
	done    chan struct{}
	once    sync.Once
}

// logDir 决定托管日志 promptc-serve.log 放哪；默认 wbmux 自己的设置目录。
var logDir = func() (string, error) {
	return config.Dir()
}

// EnsureRunning：没有存活的 promptc 且 dir 下有 scripts/promptc.mjs 时，
// 用 node 拉起 `serve --port 0`，日志追加到 ~/.wbmux/promptc-serve.log。
//
// 返回 nil 表示不需要或无法托管（dir 为空、脚本不存在、已有活服务、node
// 启动失败）——这些情况都不该阻碍 wbmux 启动。
func EnsureRunning(dir string) *Managed {
	if dir == "" {
		return nil
	}
	if Lookup() != "" {
		return nil
	}
	script := filepath.Join(dir, "scripts", "promptc.mjs")
	if st, err := os.Stat(script); err != nil || st.IsDir() {
		return nil
	}

	var lf *os.File
	if logDirPath, err := logDir(); err == nil && logDirPath != "" {
		_ = os.MkdirAll(logDirPath, 0o755)
		lf, _ = os.OpenFile(filepath.Join(logDirPath, "promptc-serve.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	}

	cmd := exec.Command("node", script, "serve", "--port", "0")
	cmd.Dir = dir
	if lf != nil {
		cmd.Stdout = lf
		cmd.Stderr = lf
	}
	if err := cmd.Start(); err != nil {
		if lf != nil {
			_ = lf.Close()
		}
		return nil
	}

	m := &Managed{cmd: cmd, logFile: lf, done: make(chan struct{})}
	// 回收子进程，避免僵尸；退出码不关心（日志里有）。
	go func() {
		_ = cmd.Wait()
		if lf != nil {
			_ = lf.Close()
		}
		close(m.done)
	}()
	return m
}

// Done 在托管的子进程退出后关闭（测试与诊断用）。
func (m *Managed) Done() <-chan struct{} {
	if m == nil {
		return nil
	}
	return m.done
}

// Stop 结束托管进程，并清掉它留下的 run.json（pid 匹配才删）。
//
// 被 Kill 的 node 进程不会走 serve 的退出清理，不删的话文件虽已探活失败，
// 但会在 ~/.promptc 里越留越让人困惑；等进程真正退出后再删，避免误删
// 新进程刚写下的 run.json。幂等。
func (m *Managed) Stop() {
	if m == nil || m.cmd == nil || m.cmd.Process == nil {
		return
	}
	m.once.Do(func() {
		pid := m.cmd.Process.Pid
		_ = m.cmd.Process.Kill()
		select {
		case <-m.done:
		case <-time.After(1500 * time.Millisecond):
		}
		if p, err := runFile(); err == nil && p != "" {
			if raw, err := os.ReadFile(p); err == nil {
				var in info
				if json.Unmarshal(raw, &in) == nil && in.PID == pid {
					_ = os.Remove(p)
				}
			}
		}
	})
}

// closed 报告 channel 是否已关闭（非阻塞）。
func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// KeepRunning 在 ctx 存活期间维持 promptc 数据面：
//
//   - 立即检查一次，没有活着的 promptc 且 dir 有效就拉起（EnsureRunning）；
//   - 之后每 interval（默认 5 秒）复查：用户手动起的 promptc 不动；
//     自己拉起的那个若意外退出（被误杀、崩溃）就补拉一个；
//   - ctx 取消时停掉自己拉起的那个（用户手动起的永远不碰）。
//
// logf 可为 nil；只在真的拉起新进程时调用一次，避免每轮刷日志。
func KeepRunning(ctx context.Context, dir string, interval time.Duration, logf func(string, ...any)) {
	if dir == "" {
		return
	}
	if interval <= 0 {
		interval = 5 * time.Second
	}
	log := logf
	if log == nil {
		log = func(string, ...any) {}
	}
	var cur *Managed
	defer func() {
		if cur != nil {
			cur.Stop()
		}
	}()

	started := false
	for {
		if cur == nil || closed(cur.Done()) {
			cur = nil
			if m := EnsureRunning(dir); m != nil {
				cur = m
				if !started {
					log("已托管 promptc serve（dir=%s）", dir)
					started = true
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}
