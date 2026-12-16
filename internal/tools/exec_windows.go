package tools

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slim/internal/security"
	"strings"
	"sync"
	"syscall"
	"time"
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

type session struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	stdin io.WriteCloser
	done  chan struct{}
	exit  int
	job   syscall.Handle
	once  sync.Once
}

func (s *session) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}
func (s *session) kill() { s.once.Do(func() { syscall.CloseHandle(s.job); s.stdin.Close() }) }

type Sessions struct {
	mu     sync.Mutex
	next   int
	live   map[int]*session
	closed bool
}

func (pool *Sessions) Close() {
	pool.mu.Lock()
	defer pool.mu.Unlock()
	pool.closed = true
	for _, s := range pool.live {
		s.kill()
		<-s.done
	}
	pool.live = nil
}
func (pool *Sessions) Start(ctx context.Context, line, dir string) (int, error) {
	cmd := shell(line)
	cmd.Dir = dir
	cmd.Env = security.Env()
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
		return 0, e
	}
	s := &session{done: make(chan struct{}), job: job}
	s.stdin, e = cmd.StdinPipe()
	if e != nil {
		syscall.CloseHandle(job)
		return 0, e
	}
	rd, wr, e := os.Pipe()
	if e != nil {
		s.kill()
		return 0, e
	}
	cmd.Stdout = wr
	cmd.Stderr = wr
	if e = cmd.Start(); e != nil {
		s.kill()
		rd.Close()
		wr.Close()
		return 0, e
	}
	wr.Close()
	if e = attach(job, cmd.Process.Pid); e != nil {
		cmd.Process.Kill()
		cmd.Wait()
		s.kill()
		rd.Close()
		return 0, e
	}
	drained := make(chan struct{})
	go func() { io.Copy(s, rd); rd.Close(); close(drained) }()
	go func() { cmd.Wait(); s.kill(); <-drained; s.exit = cmd.ProcessState.ExitCode(); close(s.done) }()
	go func() {
		select {
		case <-ctx.Done():
			s.kill()
		case <-s.done:
		}
	}()
	pool.mu.Lock()
	defer pool.mu.Unlock()
	if pool.closed {
		s.kill()
		return 0, fmt.Errorf("sessions closed")
	}
	if pool.live == nil {
		pool.live = map[int]*session{}
	}
	pool.next++
	pool.live[pool.next] = s
	return pool.next, nil
}

// FinishInput sends a complete hook document, including EOF for readers
// that consume stdin as a stream rather than a single line.
func (pool *Sessions) FinishInput(id int, data string) error {
	pool.mu.Lock()
	s := pool.live[id]
	pool.mu.Unlock()
	if s == nil {
		return fmt.Errorf("unknown session %d", id)
	}
	_, err := io.WriteString(s.stdin, data)
	s.stdin.Close()
	return err
}
func (t *Tools) Poll(ctx context.Context, id int, input string, ms, tokens int) (Object, error) {
	pool := &t.Sessions
	pool.mu.Lock()
	s := pool.live[id]
	pool.mu.Unlock()
	if s == nil {
		return nil, fmt.Errorf("unknown session %d", id)
	}
	if input != "" {
		if _, e := io.WriteString(s.stdin, input); e != nil {
			return nil, e
		}
	}
	result := Object{}
	select {
	case <-ctx.Done():
		s.kill()
		return nil, ctx.Err()
	case <-s.done:
		result["exit_code"] = s.exit
		pool.mu.Lock()
		delete(pool.live, id)
		pool.mu.Unlock()
	case <-time.After(time.Duration(min(max(ms, 0), 300000)) * time.Millisecond):
		result["session_id"] = id
	}
	s.mu.Lock()
	out := security.Redact(s.buf.String())
	s.buf.Reset()
	s.mu.Unlock()
	if tokens <= 0 {
		tokens = 4096
	}
	runes := []rune(out)
	limit := 4 * min(tokens, 1000000)
	if len(runes) > limit {
		path, e := security.Safe(t.Root, ".codex-clone/output", true)
		if e != nil {
			return nil, e
		}
		if e = os.MkdirAll(path, 0700); e != nil {
			return nil, e
		}
		f, e := os.CreateTemp(path, "exec-*.txt")
		if e != nil {
			return nil, e
		}
		_, e = f.WriteString(out)
		ce := f.Close()
		if e != nil {
			return nil, e
		}
		if ce != nil {
			return nil, ce
		}
		rel, _ := filepath.Rel(t.Root, f.Name())
		result["output_file"] = filepath.ToSlash(rel)
		result["truncated"] = true
		out = string(runes[:limit])
	}
	result["output"] = strings.ToValidUTF8(out, "�")
	return result, nil
}
