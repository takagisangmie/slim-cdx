package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slim/internal/agent"
	"slim/internal/security"
	"slim/internal/tools"
	"sort"
	"strings"
	"sync"
)

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  agent.Object    `json:"params"`
}
type appServer struct {
	ctx    context.Context
	out    io.Writer
	mu     sync.Mutex
	agents map[string]*agent.Agent
	active *liveTurn
}
type liveTurn struct {
	server     *appServer
	thread, id string
	cancel     context.CancelFunc
	done       chan struct{}
	final      agent.Object
}

func (s *appServer) send(v agent.Object) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sendLocked(v)
}
func (s *appServer) sendLocked(v agent.Object) {
	v["jsonrpc"] = "2.0"
	fmt.Fprintln(s.out, security.Redact(tools.JSON(v)))
}
func (s *appServer) reply(id json.RawMessage, result any) {
	if id != nil {
		s.send(agent.Object{"id": id, "result": result})
	}
}
func (s *appServer) fail(id json.RawMessage, code int, msg string) {
	s.send(agent.Object{"id": id, "error": agent.Object{"code": code, "message": msg}})
}
func (t *liveTurn) Write(b []byte) (int, error) {
	var ev agent.Object
	if err := json.Unmarshal(b, &ev); err != nil {
		return 0, err
	}
	ev["threadId"] = t.thread
	ev["turnId"] = t.id
	switch ev["type"] {
	case "item.started", "item.completed":
		if item, ok := ev["item"].(agent.Object); ok {
			item["id"] = ev["item_id"]
		}
		if ev["item"] == nil {
			ev["item"] = agent.Object{"id": ev["item_id"], "tool": ev["tool"], "input": ev["input"], "output": ev["output"], "failed": ev["failed"]}
		}
		t.server.send(agent.Object{"method": strings.Replace(tools.Str(ev, "type"), ".", "/", 1), "params": ev})
	case "turn.completed":
		t.final = ev
	}
	return len(b), nil
}
func (t *liveTurn) run(ctx context.Context, a *agent.Agent, prompt string) {
	s := t.server
	defer close(t.done)
	stop := context.AfterFunc(s.ctx, t.cancel)
	defer stop()
	a.Events = t
	a.NextTurnID = t.id
	_, err := a.Run(ctx, prompt, false)
	status := "completed"
	if errors.Is(err, context.Canceled) || ctx.Err() != nil {
		status = "interrupted"
		a.Interrupt(s.ctx)
	} else if err != nil {
		status = "failed"
	}
	params := t.final
	if params == nil {
		params = agent.Object{}
	}
	params["threadId"] = t.thread
	params["turnId"] = t.id
	params["turn"] = agent.Object{"id": t.id, "status": status}
	if err != nil {
		params["error"] = err.Error()
	}
	s.mu.Lock()
	s.active = nil
	s.sendLocked(agent.Object{"method": "turn/completed", "params": params})
	s.mu.Unlock()
}

func inputText(p agent.Object) string {
	if v := tools.Str(p, "prompt"); v != "" {
		return v
	}
	if v := tools.Str(p, "input"); v != "" {
		return v
	}
	var lines []string
	inputs, _ := p["input"].([]any)
	for _, item := range inputs {
		v, _ := item.(agent.Object)
		if v["type"] == "text" {
			lines = append(lines, tools.Str(v, "text"))
		}
	}
	return strings.Join(lines, "\n")
}
func (s *appServer) stop() {
	s.mu.Lock()
	active := s.active
	s.mu.Unlock()
	if active != nil {
		active.cancel()
		<-active.done
	}
	for _, a := range s.agents {
		a.Team.Close()
		a.CloseMCP()
		a.Tools.Sessions.Close()
	}
}
func serve(ctx context.Context, r io.Reader, w io.Writer, base *agent.Agent) error {
	s := &appServer{ctx: ctx, out: w, agents: map[string]*agent.Agent{}}
	defer s.stop()
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 4096), 4<<20)
	initialized := false
	for scanner.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var req rpcRequest
		if !json.Valid(scanner.Bytes()) {
			s.fail(nil, -32700, "Parse error")
			continue
		}
		if json.Unmarshal(scanner.Bytes(), &req) != nil || req.Method == "" || req.JSONRPC != "2.0" {
			s.fail(nil, -32600, "Invalid Request")
			continue
		}
		id, p := req.ID, req.Params
		if id == nil && req.Method != "shutdown" {
			continue
		}
		if !initialized && req.Method != "initialize" && req.Method != "shutdown" {
			s.fail(id, -32002, "Initialize first")
			continue
		}
		thread := tools.Str(p, "threadId")
		if thread == "" {
			thread = tools.Str(p, "thread_id")
		}
		switch req.Method {
		case "initialize":
			initialized = true
			s.reply(id, agent.Object{"serverInfo": agent.Object{"name": "slim-cdx", "version": version}, "capabilities": agent.Object{"interrupt": true}})
		case "thread/start":
			model := tools.Str(p, "model")
			if model == "" {
				model = base.Model
			}
			t := base.Tools
			a := &agent.Agent{Tools: &tools.Tools{Root: t.Root, Mode: t.Mode, Extra: t.Extra, AllowFetch: t.AllowFetch}, Client: base.Client, Model: model, Config: base.Config, Effort: base.Effort, Approval: base.Approval, Thread: agent.NewThread(), Team: agent.NewTeam(ctx), Ephemeral: base.Ephemeral}
			if e := a.Save(); e != nil {
				a.Team.Close()
				s.fail(id, -32603, e.Error())
				continue
			}
			s.agents[a.Thread.ID] = a
			s.reply(id, agent.Object{"thread": agent.Object{"id": a.Thread.ID, "model": a.Model, "cwd": t.Root}, "threadId": a.Thread.ID})
		case "thread/list":
			ids := map[string]bool{}
			if !base.Ephemeral {
				all, e := agent.Threads(base.Tools.Root)
				if e != nil {
					s.fail(id, -32603, e.Error())
					continue
				}
				for _, v := range all {
					ids[v.ID] = true
				}
			}
			for key := range s.agents {
				ids[key] = true
			}
			keys := make([]string, 0, len(ids))
			for key := range ids {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			data := []agent.Object{}
			for _, key := range keys {
				data = append(data, agent.Object{"id": key})
			}
			s.reply(id, agent.Object{"data": data, "nextCursor": nil})
		case "turn/start":
			a := s.agents[thread]
			prompt := inputText(p)
			if a == nil || strings.TrimSpace(prompt) == "" {
				s.fail(id, -32602, "Expected a live threadId and text input")
				continue
			}
			s.mu.Lock()
			if s.active != nil {
				s.mu.Unlock()
				s.fail(id, -32001, "Another turn is active")
				continue
			}
			sub, cancel := context.WithCancel(context.WithoutCancel(ctx))
			turn := &liveTurn{server: s, thread: thread, id: rand.Text(), cancel: cancel, done: make(chan struct{})}
			s.active = turn
			s.mu.Unlock()
			s.reply(id, agent.Object{"turn": agent.Object{"id": turn.id, "status": "inProgress"}, "turnId": turn.id})
			go turn.run(sub, a, prompt)
		case "turn/interrupt":
			s.mu.Lock()
			active := s.active
			turnID := tools.Str(p, "turnId")
			if turnID == "" {
				turnID = tools.Str(p, "turn_id")
			}
			if active == nil || thread != "" && active.thread != thread || turnID != "" && active.id != turnID {
				s.mu.Unlock()
				s.fail(id, -32602, "No matching active turn")
				continue
			}
			active.cancel()
			s.sendLocked(agent.Object{"id": id, "result": agent.Object{}})
			s.mu.Unlock()
		case "shutdown":
			s.stop()
			s.agents = nil
			s.reply(id, nil)
			return nil
		default:
			s.fail(id, -32601, "Method not found")
		}
	}
	return scanner.Err()
}
