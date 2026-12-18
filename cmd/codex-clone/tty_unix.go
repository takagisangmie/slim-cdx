//go:build !windows

package main

import (
	"os"
	"syscall"
	"unsafe"
)

func enableANSI(out *os.File) (bool, func()) {
	var size [4]uint16
	_, _, err := syscall.Syscall(syscall.SYS_IOCTL, out.Fd(), syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&size)))
	return err == 0, func() {}
}
func pendingPaste(int) bool { return false }
