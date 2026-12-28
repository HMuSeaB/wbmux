package inject

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// devToolsActivePortCandidates 是各档位可能写入 DevToolsActivePort 的目录。
//
// 用 --remote-debugging-port=0 启动时，Chromium 会把实际端口写进
// <user-data-dir>/DevToolsActivePort 的第一行。不同客户端版本与启动路径
// 用的 user-data-dir 不完全一致（有的直接是 ~/.workbuddy，有的多一层 app），
// 所以三个都试一遍——读不到就是没有，不报错。
func devToolsActivePortCandidates() []string {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	return []string{
		// 5.14+ 写在这里：user-data-dir 是 ~/.workbuddy/app，Chromium
		// 把端口文件写在 app/session/ 下（2026-12-25 实测 44126）。
		filepath.Join(home, ".workbuddy", "app", "session"),
		filepath.Join(home, ".workbuddy-ai", "app", "session"),
		filepath.Join(home, ".workbuddy"),
		filepath.Join(home, ".workbuddy", "app"),
		filepath.Join(home, ".workbuddy-ai"),
	}
}

// readDevToolsActivePort 解析 DevToolsActivePort，返回第一行的端口号。
// 文件不存在、格式不对或端口越界都返回 0（调用方按"没有"处理）。
func readDevToolsActivePort(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	line := strings.SplitN(string(b), "\n", 2)[0]
	port, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || port <= 0 || port > 65535 {
		return 0
	}
	return port
}

// DiscoverPorts 返回本轮要尝试的调试端口。
//
// 顺序：先放 --remote-debugging-port=0 留下的实际端口（新启动路径），
// 再并上固定端口 9222/9223（历史会话、或用户用 bat 带固定端口启动的客户端）。
//
// 为什么不再"写死两个端口"：固定端口被别的程序占用时只能放弃注入，
// 而 0 让 Chromium 自己挑，DevToolsActivePort 告诉我们挑了哪个——
// 双开也不会互相抢。
func DiscoverPorts() []int {
	dirs := devToolsActivePortCandidates()
	filePorts := activePortFilePorts(dirs)
	// 文件里的端口如果确实有人监听，就不必再做进程枚举（Windows 上那一步
	// 曾要起 tasklist/netstat，每 3 秒 ≈1 秒）。文件过期或端口没人听时，
	// 仍会落到 clientListeningPorts 找随机端口。
	live := make([]int, 0, len(filePorts))
	for _, p := range filePorts {
		if portReachable(p) {
			live = append(live, p)
		}
	}
	if len(live) > 0 {
		return discoverPorts(nil, live, DefaultCDPPorts)
	}
	return discoverPorts(nil, append(filePorts, clientListeningPorts()...), DefaultCDPPorts)
}

// activePortFilePorts 从各候选目录的 DevToolsActivePort 取端口（去重由调用方做）。
func activePortFilePorts(dirs []string) []int {
	var out []int
	for _, dir := range dirs {
		if p := readDevToolsActivePort(filepath.Join(dir, "DevToolsActivePort")); p > 0 {
			out = append(out, p)
		}
	}
	return out
}

// portReachable 只做一次回环 TCP 探测，判断端口是否真的在监听。
func portReachable(port int) bool {
	c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 150*time.Millisecond)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

// discoverPorts 是可测的内层：目录、额外候选、回退端口都从参数来。
//
// 三路来源按可信度排序：DevToolsActivePort 文件 → 客户端进程的监听端口
// （WorkBuddy 用 port=0 时不写文件，只能这么拿）→ 固定 9222/9223 兼容旧会话。
func discoverPorts(dirs []string, extra []int, fallback []int) []int {
	seen := make(map[int]bool, 8)
	var out []int
	add := func(p int) {
		if p > 0 && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, dir := range dirs {
		add(readDevToolsActivePort(filepath.Join(dir, "DevToolsActivePort")))
	}
	for _, p := range extra {
		add(p)
	}
	for _, p := range fallback {
		add(p)
	}
	return out
}
