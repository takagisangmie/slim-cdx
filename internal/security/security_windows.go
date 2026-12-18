//go:build windows

package security

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

func invalidComponent(part string) bool {
	return strings.ContainsAny(part, ":~") || strings.TrimRight(part, ". ") != part
}
func isLink(st os.FileInfo) bool {
	return st.Sys().(*syscall.Win32FileAttributeData).FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

func SaveAuth(path string, c Auth) error {
	if c.Key == "" {
		return fmt.Errorf("API key required")
	}
	return WritePrivate(path, c)
}
func WritePrivate(path string, c any) error {
	t, e := syscall.OpenCurrentProcessToken()
	if e != nil {
		return e
	}
	defer t.Close()
	user, e := t.GetTokenUser()
	if e != nil {
		return e
	}
	sid, e := user.User.Sid.String()
	if e != nil {
		return e
	}
	sddl, _ := syscall.UTF16PtrFromString("D:P(A;;FA;;;" + sid + ")")
	var sd uintptr
	ok, _, e := syscall.NewLazyDLL("advapi32.dll").NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW").Call(uintptr(unsafe.Pointer(sddl)), 1, uintptr(unsafe.Pointer(&sd)), 0)
	if ok == 0 {
		return e
	}
	defer syscall.LocalFree(syscall.Handle(sd))
	if e = os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return e
	}
	tmp := path + "." + rand.Text()
	p, e := syscall.UTF16PtrFromString(tmp)
	if e != nil {
		return e
	}
	sa := syscall.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	h, e := syscall.CreateFile(p, syscall.GENERIC_WRITE, 0, &sa, syscall.CREATE_NEW, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if e != nil {
		return e
	}
	f := os.NewFile(uintptr(h), tmp)
	defer os.Remove(tmp)
	e = json.NewEncoder(f).Encode(c)
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	return os.Rename(tmp, path)
}

func ReadKey(ask func(string) (string, error)) (string, error) {
	in := syscall.Handle(os.Stdin.Fd())
	var mode uint32
	if syscall.GetConsoleMode(in, &mode) == nil {
		set := syscall.NewLazyDLL("kernel32.dll").NewProc("SetConsoleMode")
		if ok, _, err := set.Call(uintptr(in), uintptr(mode&^4)); ok == 0 {
			return "", err
		}
		defer set.Call(uintptr(in), uintptr(mode))
		defer fmt.Fprintln(os.Stderr)
	}
	return ask("API key:")
}
func PromptMode() (func(), bool) {
	in := syscall.Handle(os.Stdin.Fd())
	var old uint32
	if syscall.GetConsoleMode(in, &old) != nil {
		return nil, false
	}
	set := syscall.NewLazyDLL("kernel32.dll").NewProc("SetConsoleMode")
	const line, echo, virtualInput = 2, 4, 0x200
	if ok, _, _ := set.Call(uintptr(in), uintptr(old&^(line|echo)|virtualInput)); ok == 0 {
		return nil, false
	}
	return func() { set.Call(uintptr(in), uintptr(old)) }, true
}
