package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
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
	Key     string          `json:"idempotencyKey"`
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
	err := tracked(a, func() error { _, e := a.Run(ctx, prompt, false); return e })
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
	type receipt struct {
		hash  [32]byte
		value any
	}
	receipts := map[string]receipt{}
	var order []string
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
		key := req.Key
		for _, k := range []string{"idempotencyKey", "idempotency_key", "requestId"} {
			if key == "" {
				key = tools.Str(p, k)
			}
		}
		switch req.Method {
		case "thread/start", "thread/fork", "thread/resume", "turn/start", "turn/interrupt":
		default:
			key = ""
		}
		var hash [32]byte
		if key != "" {
			if len(key) > 256 {
				s.fail(id, -32602, "Idempotency key too long")
				continue
			}
			key = req.Method + "\x00" + key
			hash = sha256.Sum256([]byte(tools.JSON(p)))
			if old, ok := receipts[key]; ok {
				if old.hash != hash {
					s.fail(id, -32602, "Idempotency key reused with different parameters")
				} else {
					s.reply(id, old.value)
				}
				continue
			}
		}
		record := func(v any) {
			if key != "" {
				if len(order) >= 256 {
					delete(receipts, order[0])
					order = order[1:]
				}
				receipts[key] = receipt{hash, v}
				order = append(order, key)
			}
		}
		reply := func(v any) { record(v); s.reply(id, v) }
		switch req.Method {
		case "initialize":
			initialized = true
			reply(agent.Object{"serverInfo": agent.Object{"name": "slim-cdx", "version": version}, "capabilities": agent.Object{"interrupt": true, "methods": methods, "idempotencyKey": true, "notifications": []string{"item/started", "item/completed", "turn/completed"}}})
		case "model/list":
			reply(agent.Object{"data": []agent.Object{{"id": base.Model, "model": base.Model, "displayName": base.Model, "isDefault": true, "provider": base.Client.Provider}}, "nextCursor": nil})
		case "thread/start", "thread/resume", "thread/fork":
			s.mu.Lock()
			busy := s.active != nil && s.active.thread == thread
			s.mu.Unlock()
			if busy {
				s.fail(id, -32001, "Thread is busy")
				continue
			}
			a, e := s.openThread(base, req.Method, thread, tools.Str(p, "model"))
			if e != nil {
				s.fail(id, -32602, e.Error())
				continue
			}
			reply(agent.Object{"thread": agent.Object{"id": a.Thread.ID, "parent": a.Thread.Parent, "parentThreadId": a.Thread.Parent, "model": a.Model, "cwd": a.Tools.Root, "plan_only": a.Tools.PlanOnly, "messages": len(a.Thread.Messages), "sandbox": a.Tools.Mode}, "threadId": a.Thread.ID})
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
			reply(agent.Object{"turn": agent.Object{"id": turn.id, "status": "inProgress"}, "turnId": turn.id})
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
			record(agent.Object{})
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

var methods = []string{"initialize", "thread/start", "thread/list", "thread/resume", "thread/fork", "model/list", "turn/start", "turn/interrupt", "shutdown"}

func (s *appServer) openThread(base *agent.Agent, method, id, model string) (*agent.Agent, error) {
	t := base.Tools
	thread := agent.NewThread()
	mode, approval, effort := t.Mode, base.Approval, base.Effort
	if method != "thread/start" {
		if id == "" {
			return nil, fmt.Errorf("threadId required")
		}
		if live := s.agents[id]; live != nil {
			if method == "thread/resume" {
				return live, nil
			}
			thread = live.Thread
		} else {
			if base.Ephemeral {
				return nil, fmt.Errorf("unknown ephemeral thread")
			}
			saved, e := agent.Load(t.Root, id)
			if e != nil {
				return nil, e
			}
			thread = saved
		}
		if thread.Provider != "" && thread.Provider != base.Client.Provider {
			return nil, fmt.Errorf("restart app-server with the saved provider")
		}
		if model == "" {
			model = thread.Model
		}
		effort = thread.Effort
		// A persisted snapshot cannot expand the host's filesystem grants.
		rank := map[string]int{"read-only": 1, "workspace-write": 2, "danger-full-access": 3}
		if thread.Sandbox != "" && rank[thread.Sandbox] < rank[mode] {
			mode = thread.Sandbox
		}
		if approval != "never" && approval != "untrusted" && thread.Approval != "" {
			approval = thread.Approval
		}
		if e := (options{mode: mode, approval: approval}).validate(); e != nil {
			return nil, e
		}
		if method == "thread/fork" {
			thread = thread.Fork()
		}
	}
	if model == "" {
		model = base.Model
	}
	a := &agent.Agent{Tools: &tools.Tools{Root: t.Root, Mode: mode, PlanOnly: t.PlanOnly || thread.PlanOnly, Extra: t.Extra, AllowFetch: t.AllowFetch}, Client: base.Client, Model: model, Config: base.Config, Effort: effort, Approval: approval, Thread: thread, Team: agent.NewTeam(s.ctx), Ephemeral: base.Ephemeral}
	if e := a.Save(); e != nil {
		a.Team.Close()
		return nil, e
	}
	s.agents[thread.ID] = a
	return a, nil
}
