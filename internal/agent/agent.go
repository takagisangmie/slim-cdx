package agent

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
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
	Approval                 string
	continueGoal             bool
	costs                    *budget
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
	if a.Team != nil {
		a.Team.events.Lock()
		defer a.Team.events.Unlock()
	}
	if data == nil {
		data = Object{}
	}
	data["type"] = kind
	if a.ID != "" {
		data["agent_id"] = a.ID
	}
	data["thread_id"] = a.Thread.ID
	data["turn_id"] = a.turn
	data["timestamp"] = time.Now().UTC()
	line := security.Redact(tools.JSON(data)) + "\n"
	if a.Events != nil && (a.depth == 0 || kind == "warning" || kind == "hook.triggered" || kind == "tool.call" || kind == "tool.result" || strings.HasPrefix(kind, "subagent.")) {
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
	a.Thread.Settings = Settings{Provider: a.Client.Provider, Model: a.Model, Effort: a.Effort, Sandbox: a.Tools.Mode, Approval: a.Approval, AddDirs: append([]string{}, a.Tools.Extra...)}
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
	base := prompts.Base + "\n" + a.Extra + "\nWorkspace " + a.Tools.Root + " (" + a.Tools.Mode + ")\nAdditional directories: " + tools.JSON(a.Tools.Extra) + "\nSkills available by name via load_skill:\n" + tools.JSON(Skills(root)) + a.Thread.goalInstructions()
	if a.Tools.PlanOnly {
		base += "\nPlan mode. Investigate without edits and propose a plan in your answer."
	}
	return base + "\nHandoff notes:\n" + a.Thread.Checkpoint + "\n" + docs
}
func (a *Agent) call(ctx context.Context, b provider.Block) (string, error) {
	// Invalid input must not reach hooks, approval prompts, MCP or file tools.
	if b.InputError != "" {
		return "", errors.New(b.InputError)
	}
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

const maxContinuations = 2
const continuationPrompt = "The previous response reached max_tokens. Continue now with direct tool calls. Write only 1-2 files per call and keep reasoning brief."

var ErrMaxTokensTruncated = errors.New("max_tokens_truncated: output still truncated after two continuations without a tool call")

func (a *Agent) Turn(ctx context.Context, prompt string) (string, error) {
	remaining := maxContinuations
	return a.turnWithRecovery(ctx, prompt, &remaining)
}

func (a *Agent) turnWithRecovery(ctx context.Context, prompt string, remaining *int) (answer string, err error) {
	a.continueGoal = false
	a.turn = rand.Text()
	if a.ID == "" {
		a.ID = "root"
	}
	defer func() {
		if err != nil {
			data := Object{"error": err.Error()}
			if errors.Is(err, ErrMaxTokensTruncated) {
				data["code"] = "max_tokens_truncated"
			}
			a.emit("turn.failed", data)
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
		return max(t.Context, (len(tools.JSON(t.Messages))+len(system)+len(tools.JSON(specs)))/4)
	}
	if estimate()+len(prompt)/4 >= auto && len(t.Messages) > 0 {
		if err = a.Compact(); err != nil {
			return
		}
		system = a.system()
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
			system = a.system()
		}
		if estimate() >= full {
			return "", fmt.Errorf("effective context window exhausted (%d)", full)
		}
		req := provider.Request{MaxTokens: a.Client.MaxTokens, System: system, Model: a.Model, Effort: a.Effort, Messages: t.Messages, Tools: specs}
		if err = a.checkLimit(); err != nil {
			return
		}
		result, e := a.Client.Do(ctx, req)
		if e != nil {
			return "", e
		}
		if err = a.recordCost(req, result); err != nil {
			return
		}
		item := rand.Text()
		t.Usage[item] = result.Usage
		t.Context = result.Usage.Input + result.Usage.Output
		// Never replay an empty assistant message or an orphaned thinking
		// block as the end of an Anthropic turn.
		truncated := result.StopReason == provider.MaxTokensReason && !hasCall(result.Message)
		if truncated && strings.TrimSpace(result.Message.Plain()) == "" {
			t.Messages = append(t.Messages, provider.Text("assistant", "[Output truncated at max_tokens.]"))
		} else {
			t.Messages = append(t.Messages, result.Message)
		}
		if err = a.emit("item.completed", Object{"item_id": item, "item": result.Message, "usage": result.Usage, "stop_reason": result.StopReason}); err != nil {
			return
		}
		if truncated {
			if *remaining == 0 {
				if err = a.Save(); err != nil {
					return
				}
				return "", ErrMaxTokensTruncated
			}
			*remaining--
			if err = a.warn(Object{"code": "max_tokens_continuation", "attempt": maxContinuations - *remaining, "message": continuationPrompt}); err != nil {
				return
			}
			t.Messages = append(t.Messages, provider.Text("user", continuationPrompt))
			if err = a.Save(); err != nil {
				return
			}
			continue
		}
		outputs := Message{Role: "user"}
		for _, b := range result.Message.Content {
			if b.Type != "tool_use" {
				continue
			}
			if err = a.emit("item.started", Object{"item_id": b.ID, "tool": b.Name, "input": b.Input}); err != nil {
				return
			}
			if err = a.emit("tool.call", Object{"call_id": b.ID, "tool": b.Name, "input": b.Input}); err != nil {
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
			if err = a.emit("tool.result", Object{"call_id": b.ID, "tool": b.Name, "output": v, "failed": callerr != nil}); err != nil {
				return
			}
			outputs.Content = append(outputs.Content, provider.Block{Type: "tool_result", ToolUseID: b.ID, Content: v, IsError: callerr != nil})
			if err = a.emit("item.completed", Object{"item_id": b.ID, "output": v, "failed": callerr != nil}); err != nil {
				return
			}
		}
		if len(outputs.Content) == 0 {
			answer = security.Redact(result.Message.Plain())
			signal := ""
			if t.Goal.Status == "active" {
				signal, answer = goalSignal(answer)
			}
			a.continueGoal = signal == "continue"
			if a.Validate != nil && !a.continueGoal {
				if err = a.Validate(answer); err != nil {
					return
				}
			}
			if err = a.hook(ctx, "Stop", Object{"answer": answer}); err != nil {
				return
			}
			if signal == "completed" {
				t.Goal.Status = "completed"
			}
			if err = a.Save(); err != nil {
				return
			}
			err = a.emit("turn.completed", Object{"answer": answer, "usage": t.Total(), "goal": t.Goal, "needs_continuation": a.continueGoal})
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
		if git, e := exec.LookPath("git"); e == nil {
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
