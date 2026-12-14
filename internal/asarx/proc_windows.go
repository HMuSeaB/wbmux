//go:build windows

package asarx

import "syscall"

// hiddenSysProcAttr 让 7z 子进程不弹黑窗：面板里点解包时最忌讳闪一个控制台。
func hiddenSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true}
}
