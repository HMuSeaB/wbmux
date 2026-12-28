//go:build windows

package inject

import (
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

// clientImages 是可能的客户端主进程镜像名（小写比较）。
var clientImages = map[string]bool{
	"workbuddy.exe":       true,
	"workbuddy-app.exe":   true,
	"workbuddyai.exe":     true,
	"workbuddyai-app.exe": true,
}

// Win32 常量：用一次进程快照 + TCP 监听表拿端口，避免每 3 秒起 4 个
// tasklist 和一个 netstat（本机实测 >1 秒/轮）。
const (
	th32csSnapProcess      = 0x00000002
	afInet                 = 2
	tcpTableOwnerPidListen = 3
	errInsufficientBuffer  = 122
)

var (
	modKernel32                  = syscall.NewLazyDLL("kernel32.dll")
	procCreateToolhelp32Snapshot = modKernel32.NewProc("CreateToolhelp32Snapshot")
	procProcess32FirstW          = modKernel32.NewProc("Process32FirstW")
	procProcess32NextW           = modKernel32.NewProc("Process32NextW")

	modIphlpapi             = syscall.NewLazyDLL("iphlpapi.dll")
	procGetExtendedTcpTable = modIphlpapi.NewProc("GetExtendedTcpTable")
)

// processEntry32W 对应 Win32 PROCESSENTRY32W。uintptr 字段保证 32/64 位对齐一致。
type processEntry32W struct {
	Size            uint32
	Usage           uint32
	ProcessID       uint32
	DefaultHeapID   uintptr
	ModuleID        uint32
	Threads         uint32
	ParentProcessID uint32
	PriClassBase    int32
	Flags           uint32
	ExeFile         [260]uint16
}

// mibTcpRowOwnerPid 对应 Win32 MIB_TCPROW_OWNER_PID。
type mibTcpRowOwnerPid struct {
	State      uint32
	LocalAddr  uint32
	LocalPort  uint32
	RemoteAddr uint32
	RemotePort uint32
	OwningPid  uint32
}

// clientListeningPorts 返回客户端主进程正在监听的端口。
//
// 为什么要这么绕：WorkBuddy 用 --remote-debugging-port=0 启动时**不写**
// DevToolsActivePort（其他 Electron 应用如 Antigravity、Qoder 都会写），
// 但 Chromium 确实监听了随机端口。2026-11-20 实测：15462 是 CDP，
// 18488 是内部服务——只能把进程的监听端口都拿出来，让上层逐个探测。
//
// 用 WinAPI 而不是 tasklist/netstat：后者每轮要起 5 个子进程，本机
// （349 个进程、带实时防护）实测 4×tasklist≈0.95s，而 3 秒巡检每轮都要跑，
// 等于常驻占满约半个核。进程快照与 TCP 表都是内存查询，毫秒级。
func clientListeningPorts() []int {
	pids := clientPIDs()
	if len(pids) == 0 {
		return nil
	}
	listeners, ok := tcpListeningPortsByPID()
	if !ok {
		return clientListeningPortsViaNetstat(pids)
	}
	out := make([]int, 0, 2)
	for pid, port := range listeners {
		if pids[strconv.FormatUint(uint64(pid), 10)] {
			out = append(out, port)
		}
	}
	return out
}

// clientListeningPortsViaNetstat 是 WinAPI 不可用时的退路。
func clientListeningPortsViaNetstat(pids map[string]bool) []int {
	out, err := exec.Command("netstat", "-ano", "-p", "tcp").Output()
	if err != nil {
		return nil
	}
	var ports []int
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		// 形如: TCP 127.0.0.1:15462 0.0.0.0:0 LISTENING 45156
		if len(f) < 5 || f[3] != "LISTENING" || !pids[f[4]] {
			continue
		}
		idx := strings.LastIndex(f[1], ":")
		if idx < 0 {
			continue
		}
		if p, err := strconv.Atoi(f[1][idx+1:]); err == nil && p > 0 {
			ports = append(ports, p)
		}
	}
	return ports
}

// clientPIDs 取所有客户端主进程的 PID。
//
// 5.14 起主程序改名 WorkBuddy-app.exe（根目录 WorkBuddy.exe 只剩启动器/托盘
// 宿主），CDP 端口开在主程序上，所以两个镜像名都要收。只用来过滤监听表，
// 拿不全也不影响正确性（少几个候选而已）。
func clientPIDs() map[string]bool {
	if pids, ok := clientPIDsBySnapshot(); ok {
		return pids
	}
	return clientPIDsViaTasklist()
}

// clientPIDsBySnapshot 用 CreateToolhelp32Snapshot 一次拿全进程名，耗时毫秒级。
func clientPIDsBySnapshot() (map[string]bool, bool) {
	snap, _, _ := procCreateToolhelp32Snapshot.Call(th32csSnapProcess, 0)
	if snap == 0 || snap == ^uintptr(0) {
		return nil, false
	}
	defer syscall.CloseHandle(syscall.Handle(snap))

	var e processEntry32W
	e.Size = uint32(unsafe.Sizeof(e))
	pids := make(map[string]bool, 16)
	r, _, _ := procProcess32FirstW.Call(snap, uintptr(unsafe.Pointer(&e)))
	for r != 0 {
		if clientImages[strings.ToLower(syscall.UTF16ToString(e.ExeFile[:]))] {
			pids[strconv.FormatUint(uint64(e.ProcessID), 10)] = true
		}
		r, _, _ = procProcess32NextW.Call(snap, uintptr(unsafe.Pointer(&e)))
	}
	return pids, true
}

// clientPIDsViaTasklist 是 CreateToolhelp32Snapshot 失败时的退路。
func clientPIDsViaTasklist() map[string]bool {
	pids := make(map[string]bool, 16)
	for _, image := range []string{"WorkBuddy.exe", "WorkBuddy-app.exe", "WorkBuddyAI.exe", "WorkBuddyAI-app.exe"} {
		out, err := exec.Command("tasklist", "/FI", "IMAGENAME eq "+image, "/FO", "CSV", "/NH").Output()
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(out), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "信息") || strings.HasPrefix(line, "INFO") {
				continue
			}
			f := strings.SplitN(line, `","`, 3)
			if len(f) < 2 {
				continue
			}
			pid := strings.Trim(f[1], `"`)
			if pid != "" {
				pids[pid] = true
			}
		}
	}
	return pids
}

// tcpListeningPortsByPID 用 GetExtendedTcpTable 返回 pid → 监听端口（IPv4）。
func tcpListeningPortsByPID() (map[uint32]int, bool) {
	var size uint32
	r, _, _ := procGetExtendedTcpTable.Call(0, uintptr(unsafe.Pointer(&size)), 0, afInet, tcpTableOwnerPidListen, 0)
	if r != errInsufficientBuffer || size == 0 {
		return nil, false
	}
	buf := make([]byte, size)
	r, _, _ = procGetExtendedTcpTable.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), 0, afInet, tcpTableOwnerPidListen, 0)
	if r != 0 {
		return nil, false
	}
	if len(buf) < 4 {
		return nil, false
	}
	num := *(*uint32)(unsafe.Pointer(&buf[0]))
	rowSize := unsafe.Sizeof(mibTcpRowOwnerPid{})
	if uint64(4)+uint64(num)*uint64(rowSize) > uint64(len(buf)) {
		num = uint32((uint64(len(buf)) - 4) / uint64(rowSize))
	}
	out := make(map[uint32]int, num)
	base := unsafe.Pointer(&buf[0])
	for i := uint32(0); i < num; i++ {
		row := (*mibTcpRowOwnerPid)(unsafe.Add(base, 4+uintptr(i)*rowSize))
		// dwLocalPort 的低 16 位是网络字节序端口（如 0x00000624 → 0x2406）。
		p16 := uint16(row.LocalPort)
		port := int(p16>>8 | p16<<8)
		if port > 0 {
			out[row.OwningPid] = port
		}
	}
	return out, true
}
