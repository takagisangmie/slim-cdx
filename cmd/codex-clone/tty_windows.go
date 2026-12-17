//go:build windows

package main

import (
	"os"
	"syscall"
)

func enableANSI(out *os.File) (bool, func()) {
	var mode uint32
	h := syscall.Handle(out.Fd())
	if syscall.GetConsoleMode(h, &mode) != nil {
		return false, func() {}
	}
	set := syscall.NewLazyDLL("kernel32.dll").NewProc("SetConsoleMode")
	const virtualTerminal = 4
	if mode&virtualTerminal != 0 {
		return true, func() {}
	}
	ok, _, _ := set.Call(uintptr(h), uintptr(mode|virtualTerminal))
	if ok == 0 {
		return false, func() {}
	}
	return true, func() { set.Call(uintptr(h), uintptr(mode)) }
}
