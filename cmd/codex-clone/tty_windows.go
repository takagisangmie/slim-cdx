//go:build windows

package main

import (
	"os"
	"syscall"
	"time"
	"unsafe"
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
func pendingPaste(buffered int) bool {
	if buffered > 0 {
		return true
	}
	// A CR may land exactly at a ReadConsole buffer boundary.
	time.Sleep(15 * time.Millisecond)
	var records [64]struct {
		kind, pad               uint16
		down                    uint32
		repeat, key, scan, char uint16
		state                   uint32
	}
	var n uint32
	peek := syscall.NewLazyDLL("kernel32.dll").NewProc("PeekConsoleInputW")
	ok, _, _ := peek.Call(os.Stdin.Fd(), uintptr(unsafe.Pointer(&records[0])), uintptr(len(records)), uintptr(unsafe.Pointer(&n)))
	if ok != 0 {
		for _, rec := range records[:n] {
			if rec.kind == 1 && rec.down != 0 && rec.char >= 32 {
				return true
			}
		}
	}
	return false
}
