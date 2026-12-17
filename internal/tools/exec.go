package tools

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slim/internal/security"
	"strings"
	"sync"
	"time"
)

func ShellName() string { return filepath.Base(shell("").Path) }

type session struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	stdin io.WriteCloser
	done  chan struct{}
	exit  int
	stop  func()
	once  sync.Once
}

func (s *session) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}
func (s *session) kill() { s.once.Do(func() { s.stop(); s.stdin.Close() }) }

type Sessions struct {
	mu     sync.Mutex
	next   int
	live   map[int]*session
	closed bool
}

func (pool *Sessions) Reset() {
	pool.Close()
	pool.mu.Lock()
	pool.closed = false
	pool.mu.Unlock()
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
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	bind, stop, e := processControl(cmd)
	if e != nil {
		return 0, e
	}
	s := &session{done: make(chan struct{}), stop: stop}
	s.stdin, e = cmd.StdinPipe()
	if e != nil {
		stop()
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
	if e = bind(); e != nil {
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
