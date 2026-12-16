//go:build !windows

package security

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

func invalidComponent(string) bool { return false }
func isLink(st os.FileInfo) bool   { return st.Mode()&os.ModeSymlink != 0 }

func SaveAuth(path string, c Auth) error {
	if c.Key == "" {
		return errors.New("API key required")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("invalid credential directory %s", dir)
	}
	// Tighten a pre-existing application directory without changing unrelated parents.
	if filepath.Base(dir) == ".codex-clone" && st.Mode().Perm() != 0700 {
		if err = os.Chmod(dir, 0700); err != nil {
			return err
		}
	}
	f, err := os.CreateTemp(dir, ".auth-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(0600); err == nil {
		err = json.NewEncoder(f).Encode(c)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

func terminalMode(fd, op uintptr, mode *syscall.Termios) error {
	for {
		_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, op, uintptr(unsafe.Pointer(mode)))
		if errno == 0 {
			return nil
		}
		if errno != syscall.EINTR {
			return errno
		}
	}
}

// ReadKey keeps the caller's buffered reader, including for piped input.
func ReadKey(ask func(string) (string, error)) (key string, err error) {
	fd := os.Stdin.Fd()
	var original syscall.Termios
	switch e := terminalMode(fd, readTermios, &original); e {
	case syscall.ENOTTY: // A pipe or redirected file has no echo.
	case nil:
		hidden := original
		hidden.Lflag &^= syscall.ECHO | syscall.ECHONL
		if e = terminalMode(fd, writeTermios, &hidden); e != nil {
			return "", e
		}
		defer func() {
			if e := terminalMode(fd, writeTermios, &original); e != nil && err == nil {
				key = ""
				err = e
			}
			fmt.Fprintln(os.Stderr)
		}()
	default:
		return "", e
	}
	return ask("API key:")
}
