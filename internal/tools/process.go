package tools

import (
	"io"
	"os"
	"os/exec"
	"slim/internal/security"
	"strings"
	"sync"
)

// PipeProcess uses the same Job Object or Unix process group as exec_command,
// with a direct argv and a dedicated stdout channel for protocol traffic.
type PipeProcess struct {
	In   io.WriteCloser
	Out  *os.File
	kill func()
	done chan struct{}
	once sync.Once
}

func (p *PipeProcess) Exited() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}
func (p *PipeProcess) Close() {
	p.once.Do(func() { p.kill(); p.In.Close(); p.Out.Close() })
	<-p.done
}
func StartPipe(root, program string, args []string, env map[string]string) (*PipeProcess, error) {
	cmd := exec.Command(program, args...)
	cmd.Dir = root
	cmd.Env = security.Env()
	for k, v := range env {
		if strings.EqualFold(k, "OPENAI_API_KEY") || strings.EqualFold(k, "ANTHROPIC_API_KEY") || strings.EqualFold(k, "DEEPSEEK_API_KEY") {
			continue
		}
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	bind, stop, e := processControl(cmd)
	if e != nil {
		return nil, e
	}
	p := &PipeProcess{kill: sync.OnceFunc(stop), done: make(chan struct{})}
	p.In, e = cmd.StdinPipe()
	if e != nil {
		p.kill()
		return nil, e
	}
	r, w, e := os.Pipe()
	if e != nil {
		p.kill()
		p.In.Close()
		return nil, e
	}
	p.Out = r
	cmd.Stdout = w
	e = cmd.Start()
	w.Close()
	if e == nil {
		e = bind()
		if e != nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}
	if e != nil {
		p.kill()
		p.In.Close()
		r.Close()
		return nil, e
	}
	go func() { cmd.Wait(); p.kill(); close(p.done) }()
	return p, nil
}
