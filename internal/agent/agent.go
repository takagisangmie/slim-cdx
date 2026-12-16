package agent

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slim/internal/provider"
	"slim/internal/security"
	"slim/internal/tools"
	"slim/prompts"
	"strings"
	"time"
)

type Agent struct {
	life                     context.Context
	Validate                 func(string) error
	ID, Model, Effort, Extra string
	Client                   provider.Client
	Thread                   *Thread
	Tools                    *tools.Tools
	Team                     *Team
	Config                   Config
	Ephemeral                bool
	Events                   io.Writer
	Warning                  io.Writer
	depth                    int
	remote                   map[string]*remote
	turn                     string
}

func (a *Agent) approve(q string) bool { return a.Tools.Approve != nil && a.Tools.Approve(q) }
func (a *Agent) emit(kind string, data Object) error {
	if data == nil {
		data = Object{}
	}
	data["type"] = kind
	data["thread_id"] = a.Thread.ID
	data["turn_id"] = a.turn
	data["timestamp"] = time.Now().UTC()
	line := security.Redact(tools.JSON(data)) + "\n"
	if a.Events != nil {
		if _, e := io.WriteString(a.Events, line); e != nil {
			return e
		}
	}
	if a.Ephemeral {
		return nil
	}
	path, e := ThreadPath(a.Tools.Root, a.Thread.ID, "events.jsonl")
	if e != nil {
		return e
	}
	if e = os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return e
	}
	f, e := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	defer f.Close()
	_, e = io.WriteString(f, line)
	return e
}
func (a *Agent) Save() error {
	if a.Ephemeral {
		return nil
	}
	return a.Thread.Save(a.Tools.Root)
}
func (a *Agent) Compact() error {
	a.Thread.Compact()
	if e := a.emit("thread.compacted", Object{"checkpoint": a.Thread.Checkpoint}); e != nil {
		return e
	}
	return a.Save()
}
func (a *Agent) system() string {
	root := Project(a.Tools.Root)
	docs, cut := Instructions(root, a.Tools.Root, a.Config.DocLimit)
	if cut {
		if a.Warning != nil {
			fmt.Fprintln(a.Warning, "Project instructions truncated to byte budget")
		}
		a.emit("warning", Object{"message": "Project instructions truncated"})
	}
	base := prompts.Base + "\n" + a.Extra + "\nWorkspace " + a.Tools.Root + " (" + a.Tools.Mode + ")\n" + docs + "\nSkills available by name via load_skill:\n" + tools.JSON(Skills(root))
	if a.Tools.PlanOnly {
		base += "\nPlan mode. Investigate without edits and propose a plan in your answer."
	}
	return base
}
func (a *Agent) call(ctx context.Context, b provider.Block) (string, error) {
	decision, e := a.Config.Decision(b.Name)
	if e != nil {
		return "", e
	}
	if decision == "forbidden" || decision != "allow" && !a.approve(decision+" "+b.Name+" "+tools.JSON(b.Input)) {
		return "", fmt.Errorf("tool denied by %s policy", decision)
	}
	if e = a.hook(ctx, "PreToolUse", Object{"name": b.Name, "input": b.Input}); e != nil {
		return "", e
	}
	var result string
	switch {
	case b.Name == "load_skill":
		e = fmt.Errorf("unknown skill")
		for _, sk := range Skills(Project(a.Tools.Root)) {
			if sk.Name == tools.Str(b.Input, "name") {
				var data []byte
				data, e = os.ReadFile(sk.Path)
				result = string(data)
				break
			}
		}
	case teamTool(b.Name):
		result, e = a.collaborate(ctx, b.Name, b.Input)
	case a.remote[b.Name] != nil:
		if a.Tools.PlanOnly || a.Tools.Mode == "read-only" {
			return "", fmt.Errorf("remote calls disabled in read-only mode")
		}
		r := a.remote[b.Name]
		var data json.RawMessage
		data, e = r.rpc(ctx, "tools/call", Object{"name": r.name, "arguments": b.Input})
		result = string(data)
	default:
		result, e = a.Tools.Run(ctx, b.Name, b.Input)
	}
	post := Object{"name": b.Name, "result": result}
	if e != nil {
		post["error"] = e.Error()
	}
	if err := a.hook(ctx, "PostToolUse", post); err != nil {
		return "", err
	}
	return result, e
}
func (a *Agent) Turn(ctx context.Context, prompt string) (answer string, err error) {
	a.turn = rand.Text()
	if a.ID == "" {
		a.ID = "root"
	}
	defer func() {
		if err != nil {
			a.emit("turn.failed", Object{"error": err.Error()})
		}
	}()
	if err = a.emit("thread.started", Object{"parent": a.Thread.Parent}); err != nil {
		return
	}
	if err = a.emit("turn.started", Object{"prompt": prompt}); err != nil {
		return
	}
	if err = a.hook(ctx, "UserPromptSubmit", Object{"prompt": prompt}); err != nil {
		return
	}
	specs := append(a.Tools.Specs(), tools.Spec("load_skill", "Read the full instructions for an available skill.", "name"))
	if a.Team != nil {
		specs = append(specs, teamSpecs()...)
	}
	rem, e := a.discover(ctx)
	if e != nil {
		return "", e
	}
	specs = append(specs, rem...)
	system := a.system()
	t := a.Thread
	auto, full := Windows(a.Config.Window)
	estimate := func() int {
		return max(t.Context, (len(tools.JSON(t.Messages))+len(system)+len(t.Checkpoint)+len(tools.JSON(specs)))/4)
	}
	if estimate()+len(prompt)/4 >= auto && len(t.Messages) > 0 {
		if err = a.Compact(); err != nil {
			return
		}
	}
	t.Messages = append(t.Messages, provider.Text("user", prompt))
	for step := 0; step < 64; step++ {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if step > 0 && estimate() >= auto {
			if err = a.Compact(); err != nil {
				return
			}
		}
		if estimate() >= full {
			return "", fmt.Errorf("effective context window exhausted (%d)", full)
		}
		req := provider.Request{System: system + "\nHandoff notes:\n" + t.Checkpoint, Model: a.Model, Effort: a.Effort, Messages: t.Messages, Tools: specs}
		result, e := a.Client.Do(ctx, req)
		if e != nil {
			return "", e
		}
		item := rand.Text()
		t.Usage[item] = result.Usage
		t.Context = result.Usage.Input + result.Usage.Output
		t.Messages = append(t.Messages, result.Message)
		if err = a.emit("item.completed", Object{"item_id": item, "item": result.Message, "usage": result.Usage}); err != nil {
			return
		}
		outputs := Message{Role: "user"}
		for _, b := range result.Message.Content {
			if b.Type != "tool_use" {
				continue
			}
			if err = a.emit("item.started", Object{"item_id": b.ID, "tool": b.Name, "input": b.Input}); err != nil {
				return
			}
			v, callerr := a.call(ctx, b)
			if callerr != nil {
				v = "Tool error: " + callerr.Error()
			}
			v = security.Redact(v)
			if len(v) > 120000 {
				v = clip(v, 120000) + "\n[truncated, narrow the request]"
			}
			outputs.Content = append(outputs.Content, provider.Block{Type: "tool_result", ToolUseID: b.ID, Content: v})
			if err = a.emit("item.completed", Object{"item_id": b.ID, "output": v, "failed": callerr != nil}); err != nil {
				return
			}
		}
		if len(outputs.Content) == 0 {
			answer = security.Redact(result.Message.Plain())
			if a.Validate != nil {
				if err = a.Validate(answer); err != nil {
					return
				}
			}
			if err = a.hook(ctx, "Stop", Object{"answer": answer}); err != nil {
				return
			}
			if err = a.Save(); err != nil {
				return
			}
			err = a.emit("turn.completed", Object{"answer": answer, "usage": t.Total()})
			return
		}
		t.Messages = append(t.Messages, outputs)
		if err = a.Save(); err != nil {
			return
		}
	}
	return "", fmt.Errorf("turn exceeded 64 model calls")
}
func Review(ctx context.Context, t *tools.Tools) string {
	if _, e := os.Stat(filepath.Join(t.Root, ".git")); e == nil {
		if git, e := exec.LookPath("git.exe"); e == nil {
			cmd := exec.CommandContext(ctx, git, "-C", t.Root, "diff", "--no-ext-diff", "--no-textconv", "HEAD", "--", ".", ":(exclude).codex-clone/**", ":(exclude).env*")
			cmd.Env = security.Env()
			if b, e := cmd.Output(); e == nil && len(b) > 0 {
				return clip(string(b), 60000)
			}
		}
	}
	var out strings.Builder
	filepath.WalkDir(t.Root, func(p string, d os.DirEntry, e error) error {
		if e != nil {
			return nil
		}
		if _, e = t.Resolve(p); e != nil || d.Name() == ".build" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() {
			st, e := d.Info()
			if e == nil && st.Size() < 256000 {
				b, e := os.ReadFile(p)
				if e == nil && !strings.ContainsRune(string(b), 0) {
					rel, _ := filepath.Rel(t.Root, p)
					out.WriteString("\n" + rel + "\n" + clip(string(b), 12000))
				}
			}
		}
		if out.Len() >= 60000 {
			return filepath.SkipAll
		}
		return nil
	})
	return security.Redact(out.String())
}
