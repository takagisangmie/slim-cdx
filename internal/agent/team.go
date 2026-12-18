package agent

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slim/internal/provider"
	"slim/internal/security"
	"slim/internal/tools"
	"strings"
	"sync"
	"time"
)

type member struct {
	ID, Parent, Role, Status, Output, Root string
	inbox                                  chan string
	cancel                                 context.CancelFunc
}
type Team struct {
	events sync.Mutex
	sync.Mutex
	ctx     context.Context
	stop    context.CancelFunc
	wg      sync.WaitGroup
	members map[string]*member
	changed chan struct{}
}

func NewTeam(ctx context.Context) *Team {
	c, stop := context.WithCancel(ctx)
	return &Team{ctx: c, stop: stop, members: map[string]*member{}, changed: make(chan struct{})}
}
func (g *Team) Close()  { g.stop(); g.wg.Wait() }
func (g *Team) signal() { close(g.changed); g.changed = make(chan struct{}) }
func (m *member) view() Object {
	return Object{"agent_id": m.ID, "parent": m.Parent, "role": m.Role, "status": m.Status, "output": m.Output, "worktree": m.Root}
}
func (g *Team) List() []Object {
	g.Lock()
	defer g.Unlock()
	out := []Object{}
	for _, m := range g.members {
		out = append(out, m.view())
	}
	return out
}
func isolate(ctx context.Context, src, id string) (string, error) {
	dest, e := security.Safe(src, filepath.Join(".codex-clone", "worktrees", id), true)
	if e != nil {
		return "", e
	}
	if _, e = os.Stat(filepath.Join(src, ".git")); e == nil {
		if git, e := exec.LookPath("git"); e == nil {
			cmd := exec.CommandContext(ctx, git, "-C", src, "worktree", "add", "--detach", dest, "HEAD")
			cmd.Env = security.Env()
			if b, e := cmd.CombinedOutput(); e != nil {
				return "", fmt.Errorf("worktree: %v %s", e, b)
			}
			return dest, nil
		}
	}
	e = filepath.WalkDir(src, func(p string, d os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if _, err := security.Safe(src, p, false); err != nil || d.Name() == ".build" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dest, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0700)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		data, e := os.ReadFile(p)
		if e != nil {
			return e
		}
		if e = tools.Atomic(target, data); e != nil {
			return e
		}
		if runtime.GOOS == "windows" {
			return nil
		}
		info, e := d.Info()
		if e != nil {
			return e
		}
		if info.Mode()&0111 != 0 {
			return os.Chmod(target, 0700)
		}
		return nil
	})
	return dest, e
}

var roles = map[string]string{"default": "Handle the assigned task.", "explorer": "Investigate and report evidence without edits.", "worker": "Implement the requested changes and verify them.", "awaiter": "Monitor progress and report the final result."}

func (a *Agent) spawn(in Object) (string, error) {
	role := tools.Str(in, "role")
	if role == "" {
		role = tools.Str(in, "agent_type")
	}
	if role == "" {
		role = "default"
	}
	if roles[role] == "" {
		return "", fmt.Errorf("unknown role")
	}
	message := tools.Str(in, "message")
	if message == "" {
		message = tools.Str(in, "task")
	}
	if message == "" {
		return "", fmt.Errorf("missing task")
	}
	fork := tools.Str(in, "fork_turns")
	if fork != "" && fork != "all" && fork != "none" {
		return "", fmt.Errorf("invalid fork_turns")
	}
	g := a.Team
	g.Lock()
	defer g.Unlock()
	if len(g.members) >= 12 || a.depth >= 3 {
		return "", fmt.Errorf("agent limit reached")
	}
	id := rand.Text()
	root := a.Tools.Root
	mode := a.Tools.Mode
	if role == "explorer" || a.Tools.PlanOnly {
		mode = "read-only"
	}
	if in["worktree"] == true || tools.Str(in, "worktree") == "isolated" || tools.Str(in, "worktree") == "new" {
		if a.Tools.Mode == "read-only" || a.Tools.PlanOnly {
			return "", fmt.Errorf("isolated worktree requires write access")
		}
		var e error
		root, e = isolate(g.ctx, root, id)
		if e != nil {
			return "", e
		}
	}
	parent := g.ctx
	if a.life != nil {
		parent = a.life
	}
	c, stop := context.WithCancel(parent)
	m := &member{ID: id, Parent: a.ID, Role: role, Root: root, Status: "running", inbox: make(chan string, 16), cancel: stop}
	child := &Agent{costs: a.budget(), Approval: "never", Events: a.Events, Warning: a.Warning, life: c, ID: id, Thread: NewThread(), Config: a.Config, Client: a.Client, Model: a.Model, Effort: a.Effort, Tools: &tools.Tools{Root: root, Mode: mode, PlanOnly: a.Tools.PlanOnly}, Team: g, Ephemeral: a.Ephemeral, Extra: roles[role], depth: a.depth + 1}
	child.Client.Delta = nil
	child.Tools.AllowFetch = a.Tools.AllowFetch
	if fork == "all" {
		child.Thread = a.Thread.Fork()
		child.Thread.Goal = Goal{}
		child.Thread.Persistent = false
		n := len(child.Thread.Messages)
		if n > 0 && child.Thread.Messages[n-1].Role == "assistant" && hasCall(child.Thread.Messages[n-1]) {
			child.Thread.Messages = child.Thread.Messages[:n-1]
		}
	}
	// The parent may move to another turn before the child finishes.
	// Capture immutable event metadata rather than reading its live fields.
	reporter := &Agent{Thread: &Thread{ID: a.Thread.ID}, Tools: &tools.Tools{Root: a.Tools.Root}, Team: g, Ephemeral: a.Ephemeral, Events: a.Events, turn: a.turn, depth: a.depth}
	lifecycle := func(kind, status string) error {
		return reporter.emit(kind, Object{"agent_id": id, "parent_id": a.ID, "child_thread_id": child.Thread.ID, "role": role, "status": status})
	}
	if err := lifecycle("subagent.started", "running"); err != nil {
		stop()
		return "", err
	}
	g.members[id] = m
	g.signal()
	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		defer child.Tools.Sessions.Close()
		defer child.CloseMCP()
		for {
			result, e := child.Turn(c, message)
			g.Lock()
			if c.Err() != nil {
				m.Status = "closed"
				lifecycle("subagent.completed", m.Status)
				g.signal()
				g.Unlock()
				return
			}
			if e != nil {
				m.Status = "failed"
				m.Output = security.Redact(e.Error())
			} else {
				m.Status = "completed"
				m.Output = result
			}
			if err := lifecycle("subagent.completed", m.Status); err != nil {
				m.Status = "failed"
				m.Output = security.Redact(err.Error())
			}
			if len(m.inbox) > 0 {
				m.Status = "running"
			}
			g.signal()
			g.Unlock()
			select {
			case <-c.Done():
				return
			case message = <-m.inbox:
				if err := lifecycle("subagent.started", "running"); err != nil {
					g.Lock()
					m.Status = "failed"
					m.Output = security.Redact(err.Error())
					g.signal()
					g.Unlock()
					return
				}
			}
		}
	}()
	return tools.JSON(m.view()), nil
}
func (a *Agent) collaborate(ctx context.Context, name string, in Object) (string, error) {
	g := a.Team
	switch name {
	case "spawn_agent":
		return a.spawn(in)
	case "list_agents":
		return tools.JSON(g.List()), nil
	}
	id := tools.Str(in, "agent_id")
	if id == "" {
		id = tools.Str(in, "target")
	}
	if id == "" {
		id = tools.Str(in, "id")
	}
	if id == "" && name != "wait_agent" {
		return "", fmt.Errorf("agent_id required")
	}
	timer := time.NewTimer(time.Duration(min(3600000, max(1, tools.Num(in, "timeout_ms", 30000)))) * time.Millisecond)
	defer timer.Stop()
	for {
		g.Lock()
		var results []Object
		matches := 0
		for _, m := range g.members {
			if m.Parent != a.ID || id != "" && m.ID != id {
				continue
			}
			matches++
			switch name {
			case "send_message":
				if m.Status == "closed" {
					g.Unlock()
					return "", fmt.Errorf("agent closed")
				}
				select {
				case m.inbox <- tools.Str(in, "message"):
					m.Status = "running"
					g.signal()
				default:
					g.Unlock()
					return "", fmt.Errorf("inbox full")
				}
			case "close_agent":
				m.cancel()
				m.Status = "closed"
				g.signal()
			}
			if m.Status != "running" || name != "wait_agent" {
				results = append(results, m.view())
			}
		}
		wait := g.changed
		g.Unlock()
		if matches == 0 {
			return "", fmt.Errorf("unknown child agent")
		}
		if len(results) > 0 {
			return tools.JSON(results), nil
		}
		select {
		case <-wait:
		case <-ctx.Done():
			return "", ctx.Err()
		case <-timer.C:
			return tools.JSON(Object{"timeout": true}), nil
		}
	}
}
func teamSpecs() []provider.Tool {
	return []provider.Tool{
		tools.Spec("spawn_agent", "Roles: default/explorer/worker/awaiter. fork_turns: all/none.", "message role? fork_turns? worktree?:boolean"),
		tools.Spec("list_agents", "List team state.", ""),
		tools.Spec("send_message", "Message a child.", "agent_id message"),
		tools.Spec("wait_agent", "Wait for any or one child.", "agent_id? timeout_ms?:integer"),
		tools.Spec("close_agent", "Cancel a child.", "agent_id")}
}
func teamTool(name string) bool {
	return strings.HasSuffix(name, "_agent") || name == "send_message" || name == "list_agents"
}
func hasCall(m Message) bool {
	for _, b := range m.Content {
		if b.Type == "tool_use" {
			return true
		}
	}
	return false
}
