//go:build !windows

package tools

import (
	"os/exec"
	"syscall"
)

const shellDescription = "bash or sh"

func shell(line string) *exec.Cmd {
	if bash, err := exec.LookPath("bash"); err == nil {
		return exec.Command(bash, "--noprofile", "--norc", "-c", line)
	}
	if sh, err := exec.LookPath("sh"); err == nil {
		return exec.Command(sh, "-c", line)
	}
	return exec.Command("/bin/sh", "-c", line)
}

func processControl(cmd *exec.Cmd) (bind func() error, stop func(), err error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Setpgid runs in the child before exec. The group can outlive its
	// leader, so also kill remaining descendants when the shell exits.
	return func() error { return nil }, func() {
		if cmd.Process != nil && cmd.Process.Pid > 0 {
			pid := cmd.Process.Pid
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	}, nil
}
