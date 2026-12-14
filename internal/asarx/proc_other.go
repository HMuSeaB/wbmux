//go:build !windows

package asarx

import "syscall"

func hiddenSysProcAttr() *syscall.SysProcAttr { return nil }
