//go:build linux

package clientproc

// Linux 版客户端进程探测与终止。
//
// 此前非 Windows 一律走桩实现：Inspect 永远报"没在运行"、Terminate
// 直接报错。后果是 Linux 上「重启客户端」关不掉旧实例，新启动又被
// Electron 单实例锁接管到旧窗口——表现就是 Issue #29 的"切了国际版，
// 打开还是国内版"。这里按 /proc 做真实探测：主进程的 exe 基名精确
// 匹配，且命令行不带 --type=（渲染/GPU 等子进程都带）。

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Status 包含某个镜像的进程运行状态与 PID 列表。
type Status struct {
	Running bool  `json:"running"`
	PIDs    []int `json:"pids,omitempty"`
}

var inspectHook func(execName string) (Status, bool)

// SetInspectHookForTest 注册测试专用的进程探测钩子，返回清理函数。
func SetInspectHookForTest(hook func(execName string) (Status, bool)) func() {
	prev := inspectHook
	inspectHook = hook
	return func() { inspectHook = prev }
}

// procRoot 可注入，便于测试用假 /proc。
var procRoot = "/proc"

// normalizeName 把调用方传来的名字（多半是 Windows 名，如 WorkBuddy、
// WorkBuddyAI.exe）映射成 Linux 可执行名（workbuddy、workbuddy-ai）。
// 已经是 Linux 名的原样小写返回。
func normalizeName(execName string) string {
	name := strings.ToLower(filepath.Base(strings.TrimSpace(execName)))
	name = strings.TrimSuffix(name, ".exe")
	switch name {
	case "workbuddyai":
		return "workbuddy-ai"
	default:
		return name
	}
}

// Inspect 查询某个可执行名在 Linux 上的主进程运行状态与 PID 列表。
func Inspect(execName string) Status {
	name := normalizeName(execName)
	if inspectHook != nil {
		if st, ok := inspectHook(name); ok {
			return st
		}
	}
	pids := mainPIDs(name)
	return Status{Running: len(pids) > 0, PIDs: pids}
}

// mainPIDs 列出 exe 基名精确等于 name 的主进程 PID。
//
// 精确相等而不是前缀：workbuddy 与 workbuddy-ai 只差词尾，前缀匹配
// 会把另一个客户端也列进来。子进程（--type=renderer 等）与主进程
// 同名，靠命令行排除——关主进程时它们会自己跟着退。
func mainPIDs(name string) []int {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil
	}
	self := os.Getpid()
	var pids []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 || pid == self {
			continue
		}
		dir := filepath.Join(procRoot, e.Name())
		exe, err := os.Readlink(filepath.Join(dir, "exe"))
		if err != nil {
			continue
		}
		// 已删除但仍在运行的二进制，readlink 结果带 " (deleted)" 后缀。
		exe = strings.TrimSuffix(exe, " (deleted)")
		if filepath.Base(exe) != name {
			continue
		}
		cmdline, _ := os.ReadFile(filepath.Join(dir, "cmdline"))
		if strings.Contains(string(cmdline), "--type=") {
			continue
		}
		pids = append(pids, pid)
	}
	return pids
}

// Terminate 关掉某个客户端的主进程（先 SIGTERM 后 SIGKILL）。
// 返回"确实关掉了几个"；一个都没关到也算成功。
func Terminate(execName string) (int, error) {
	return terminateByNames([]string{execName})
}

// TerminateAny 关掉正在运行的任意一个客户端，语义见 Windows 版注释。
func TerminateAny(execNames ...string) (int, error) {
	return terminateByNames(execNames)
}

func terminateByNames(candidates []string) (int, error) {
	seen := map[int]bool{}
	var pids []int
	for _, raw := range candidates {
		for _, pid := range mainPIDs(normalizeName(raw)) {
			if !seen[pid] {
				seen[pid] = true
				pids = append(pids, pid)
			}
		}
	}
	if len(pids) == 0 {
		return 0, nil
	}

	// 第一轮 SIGTERM：请它自己退，给会话落盘留时间。
	for _, pid := range pids {
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}
	if waitGone(pids, 6*time.Second) {
		return len(pids), nil
	}

	// 第二轮 SIGKILL：会丢未落盘内容，放最后。
	for _, pid := range aliveOf(pids) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	if waitGone(pids, 5*time.Second) {
		return len(pids), nil
	}
	return len(pids), fmt.Errorf("还有 %d 个进程没关掉（可能权限不足）", len(aliveOf(pids)))
}

func aliveOf(pids []int) []int {
	var out []int
	for _, pid := range pids {
		// kill(pid, 0) 不发信号，只探活；EPERM 说明进程在但不归我们管。
		err := syscall.Kill(pid, 0)
		if err == nil || err == syscall.EPERM {
			out = append(out, pid)
		}
	}
	return out
}

func waitGone(pids []int, window time.Duration) bool {
	deadline := time.Now().Add(window)
	for {
		if len(aliveOf(pids)) == 0 {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(200 * time.Millisecond)
	}
}
