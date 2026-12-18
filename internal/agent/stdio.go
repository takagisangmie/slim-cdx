package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slim/internal/security"
	"slim/internal/tools"
	"strconv"
	"strings"
	"time"
)

type StdioConfig struct {
	Command string            `json:"command"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Framing string            `json:"framing,omitempty"`
}

func (c *Config) serverSetting(rest, raw string, strict bool) error {
	name, key, ok := strings.Cut(rest, ".")
	name, e := scalar(name)
	if !ok || e != nil || name == "" {
		return fmt.Errorf("invalid MCP name")
	}
	if c.Stdio == nil {
		c.Stdio = map[string]StdioConfig{}
	}
	if c.Servers == nil {
		c.Servers = map[string]string{}
	}
	entry := c.Stdio[name]
	switch key {
	case "url":
		v, e := scalar(raw)
		if e != nil {
			return e
		}
		c.Servers[name] = v
		delete(c.Stdio, name)
		return nil
	case "command":
		entry.Command, e = scalar(raw)
		delete(c.Servers, name)
	case "args":
		entries, err := array(raw)
		if err != nil {
			return err
		}
		entry.Args = nil
		for _, s := range entries {
			arg, err := scalar(s)
			if err != nil {
				return err
			}
			entry.Args = append(entry.Args, arg)
		}
	case "framing":
		entry.Framing, e = scalar(raw)
		if entry.Framing != "jsonl" && entry.Framing != "content-length" && entry.Framing != "auto" {
			return fmt.Errorf("invalid MCP framing")
		}
	case "env":
		if !strings.HasPrefix(raw, "{") || !strings.HasSuffix(raw, "}") {
			return fmt.Errorf("expected MCP environment table")
		}
		fields, err := splitTop(raw[1:len(raw)-1], ',')
		if err != nil {
			return err
		}
		for _, field := range fields {
			k, v, ok := strings.Cut(field, "=")
			if !ok {
				return fmt.Errorf("expected environment key=value")
			}
			if err = c.serverSetting(name+".env."+strings.TrimSpace(k), strings.TrimSpace(v), true); err != nil {
				return err
			}
		}
		return nil
	default:
		k, found := strings.CutPrefix(key, "env.")
		if !found {
			if strict {
				return fmt.Errorf("unknown MCP setting %q", key)
			}
			return nil
		}
		k, err := scalar(k)
		if err != nil || k == "" || strings.ContainsAny(k, "=\x00") {
			return fmt.Errorf("invalid MCP environment name")
		}
		v, err := scalar(raw)
		if err != nil {
			return err
		}
		if entry.Env == nil {
			entry.Env = map[string]string{}
		}
		entry.Env[k] = v
	}
	if e != nil {
		return e
	}
	c.Stdio[name] = entry
	return nil
}
func (c Config) ServerList() Object {
	out := Object{}
	for name, url := range c.Servers {
		out[name] = url
	}
	for name, s := range c.Stdio {
		out[name] = Object{"command": s.Command, "transport": "stdio", "argument_count": len(s.Args)}
	}
	return out
}

const maxFrame = 4 << 20
const rpcTimeout = 30 * time.Second

type rpcFailure struct{ error }
type stdioPeer struct {
	offline bool
	proc    *tools.PipeProcess
	reader  *bufio.Reader
	framed  bool
	next    int
}

func (p *stdioPeer) line(limit int) (string, error) {
	var b strings.Builder
	for {
		part, err := p.reader.ReadSlice('\n')
		if b.Len()+len(part) > limit {
			return "", fmt.Errorf("MCP frame too large")
		}
		b.Write(part)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return strings.TrimSpace(b.String()), err
		}
	}
}
func (p *stdioPeer) read() ([]byte, error) {
	for {
		line, err := p.line(maxFrame)
		if err != nil {
			return nil, err
		}
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "{") {
			return []byte(line), nil
		}
		n := -1
		for count := 0; line != ""; count++ {
			k, v, ok := strings.Cut(line, ":")
			if !ok || count >= 16 {
				return nil, fmt.Errorf("bad MCP frame header")
			}
			if strings.EqualFold(k, "Content-Length") {
				n, err = strconv.Atoi(strings.TrimSpace(v))
				if err != nil || n < 1 || n > maxFrame {
					return nil, fmt.Errorf("invalid MCP content length")
				}
			}
			line, err = p.line(8192)
			if err != nil {
				return nil, err
			}
		}
		if n < 1 {
			return nil, fmt.Errorf("missing MCP length")
		}
		p.framed = true
		body := make([]byte, n)
		_, err = io.ReadFull(p.reader, body)
		return body, err
	}
}
func (p *stdioPeer) exchange(method string, params Object) (json.RawMessage, error) {
	req := Object{"jsonrpc": "2.0", "method": method, "params": params}
	notify := method == "notifications/initialized"
	if !notify {
		p.next++
		req["id"] = p.next
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	if p.framed {
		body = append([]byte(fmt.Sprintf("Content-Length: %d\r\n\r\n", len(body))), body...)
	} else {
		body = append(body, '\n')
	}
	if _, err = p.proc.In.Write(body); err != nil || notify {
		return nil, err
	}
	for {
		frame, err := p.read()
		if err != nil {
			return nil, err
		}
		var msg struct {
			ID, Result, Error json.RawMessage
			Method            string
		}
		if err = json.Unmarshal(frame, &msg); err != nil {
			return nil, err
		}
		if msg.Method != "" || len(msg.ID) == 0 {
			continue
		}
		if string(msg.ID) != strconv.Itoa(p.next) {
			return nil, fmt.Errorf("unexpected MCP response id")
		}
		if len(msg.Error) > 0 && string(msg.Error) != "null" {
			return nil, rpcFailure{fmt.Errorf("MCP %s failed: %s", method, clip(string(msg.Error), 1000))}
		}
		if len(msg.Result) == 0 {
			return nil, fmt.Errorf("missing MCP result")
		}
		return msg.Result, nil
	}
}
func (p *stdioPeer) disconnected() bool {
	if !p.offline && p.proc.Exited() {
		p.offline = true
		p.proc.Close()
	}
	return p.offline
}
func (p *stdioPeer) rpc(ctx context.Context, method string, params Object) (json.RawMessage, error) {
	if p.disconnected() {
		return nil, fmt.Errorf("MCP offline until next turn. No replay performed.")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, rpcTimeout)
	defer cancel()
	type result struct {
		data json.RawMessage
		err  error
	}
	ch := make(chan result, 1)
	go func() { data, e := p.exchange(method, params); ch <- result{data, e} }()
	select {
	case r := <-ch:
		var failure rpcFailure
		if r.err != nil && !errors.As(r.err, &failure) {
			p.offline = true
			p.proc.Close()
			return nil, fmt.Errorf("MCP offline until next turn. Outcome unknown, do not replay: %w", r.err)
		}
		return r.data, r.err
	case <-ctx.Done():
		p.offline = true
		p.proc.Close()
		<-ch
		return nil, ctx.Err()
	}
}
func (a *Agent) CloseMCP() {
	for _, p := range a.peers {
		p.proc.Close()
	}
	a.peers = nil
	a.servers = nil
	a.remote = nil
	a.remoteSpecs = nil
}
func (a *Agent) connect(ctx context.Context, s StdioConfig, init Object) (remote, error) {
	var r remote
	if s.Command == "" {
		return r, fmt.Errorf("missing MCP server command")
	}
	line := strings.Join(append([]string{s.Command}, s.Args...), " ")
	decision, matched, err := a.Config.CommandDecision(line)
	if err != nil {
		return r, err
	}
	if decision == "forbidden" {
		return r, fmt.Errorf("MCP command forbidden")
	}
	if (a.Tools.Mode != "danger-full-access" || decision != "allow" || a.Approval == "untrusted" && !matched) && !a.approve("Start local MCP server "+tools.JSON(append([]string{s.Command}, s.Args...))+" with user privileges?") {
		return r, fmt.Errorf("local MCP server requires approval")
	}
	for k, v := range s.Env {
		k = strings.ToUpper(k)
		if strings.Contains(k, "TOKEN") || strings.Contains(k, "KEY") || strings.Contains(k, "SECRET") || strings.Contains(k, "PASSWORD") {
			security.Register(v)
		}
	}
	auto := s.Framing == "" || s.Framing == "auto"
	for attempt := 0; attempt < 2; attempt++ {
		if ctx.Err() != nil {
			return r, ctx.Err()
		}
		proc, e := tools.StartPipe(a.Tools.Root, s.Command, s.Args, s.Env)
		if e != nil {
			return r, e
		}
		p := &stdioPeer{proc: proc, reader: bufio.NewReader(proc.Out), framed: s.Framing == "content-length" || attempt > 0}
		timeout := rpcTimeout
		if auto && attempt == 0 {
			timeout = 3 * time.Second
		}
		sub, cancel := context.WithTimeout(ctx, timeout)
		r.init, e = p.rpc(sub, "initialize", init)
		cancel()
		if e == nil {
			a.peers = append(a.peers, p)
			r.peer = p
			return r, nil
		}
		proc.Close()
		if !auto || attempt > 0 || !(errors.Is(e, context.DeadlineExceeded) || errors.Is(e, io.EOF)) {
			return r, e
		}
	}
	return r, fmt.Errorf("MCP initialization failed")
}
