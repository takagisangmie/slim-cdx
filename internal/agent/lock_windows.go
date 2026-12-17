//go:build windows

package agent

import (
	"os"
	"syscall"
	"time"
)

// Share mode zero holds an exclusive lock until the handle is closed.
func lockSpending(path string) (*os.File, error) {
	name, e := syscall.UTF16PtrFromString(path)
	if e != nil {
		return nil, e
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		h, e := syscall.CreateFile(name, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
		if e == nil {
			return os.NewFile(uintptr(h), path), nil
		}
		if e != syscall.Errno(32) || time.Now().After(deadline) {
			return nil, e
		}
		time.Sleep(5 * time.Millisecond)
	}
}
