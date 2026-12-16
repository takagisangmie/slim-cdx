//go:build windows

package tools

import (
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

var kernel = syscall.NewLazyDLL("kernel32.dll")

func newJob() (syscall.Handle, error) {
	h, _, err := kernel.NewProc("CreateJobObjectW").Call(0, 0)
	if h == 0 {
		return 0, err
	}
	// JOBOBJECT_EXTENDED_LIMIT_INFORMATION, Win64 ABI.
	var info [144]byte
	binary.LittleEndian.PutUint32(info[16:], 0x2000)
	ok, _, err := kernel.NewProc("SetInformationJobObject").Call(h, 9, uintptr(unsafe.Pointer(&info)), uintptr(len(info)))
	if ok == 0 {
		syscall.CloseHandle(syscall.Handle(h))
		return 0, err
	}
	return syscall.Handle(h), nil
}
func attach(job syscall.Handle, pid int) error {
	p, e := syscall.OpenProcess(0x0100|0x0001|0x0800, false, uint32(pid))
	if e != nil {
		return e
	}
	defer syscall.CloseHandle(p)
	ok, _, e := kernel.NewProc("AssignProcessToJobObject").Call(uintptr(job), uintptr(p))
	if ok == 0 {
		return e
	}
	status, _, _ := syscall.NewLazyDLL("ntdll.dll").NewProc("NtResumeProcess").Call(uintptr(p))
	if status != 0 {
		return fmt.Errorf("resume failed NTSTATUS %x", status)
	}
	return nil
}
func shell(line string) *exec.Cmd {
	path, e := exec.LookPath("pwsh.exe")
	if e != nil {
		path = filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	}
	if _, e = os.Stat(path); e != nil {
		return exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe"), "/d", "/c", line)
	}
	source := "$ProgressPreference='SilentlyContinue'; [Console]::OutputEncoding=[Text.UTF8Encoding]::new($false); [Console]::InputEncoding=[Console]::OutputEncoding; $OutputEncoding=[Console]::OutputEncoding; " + line
	return exec.Command(path, "-NoProfile", "-NonInteractive", "-OutputFormat", "Text", "-Command", source)
}

const shellDescription = "PowerShell"

func processControl(cmd *exec.Cmd) (func() error, func(), error) {
	if strings.EqualFold(filepath.Base(cmd.Path), "powershell.exe") {
		for i, k := range cmd.Env {
			if strings.HasPrefix(strings.ToUpper(k), "PSMODULEPATH=") {
				cmd.Env = append(cmd.Env[:i], cmd.Env[i+1:]...)
				break
			}
		}
	}
	// Create suspended to avoid children escaping between process creation and job assignment.
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 4, HideWindow: true}
	job, e := newJob()
	if e != nil {
		return nil, nil, e
	}

	return func() error { return attach(job, cmd.Process.Pid) }, func() { syscall.CloseHandle(job) }, nil
}
