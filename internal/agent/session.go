package agent

import (
	"context"
	"fmt"
	"slim/internal/provider"
	"slim/internal/security"
	"slim/internal/tools"
	"strings"
)

func branch(root string) string {
	p, e := security.Safe(root, ".git/HEAD", true)
	if e != nil {
		return "unknown"
	}
	b, e := preview(p, 512)
	if e != nil {
		return "unknown"
	}
	return strings.TrimPrefix(strings.TrimSpace(string(b)), "ref: refs/heads/")
}

func (a *Agent) specifications(ctx context.Context) ([]provider.Tool, error) {
	specs := append(a.Tools.Specs(), tools.Spec("load_skill", "Read skill instructions.", "name"))
	if a.Team != nil {
		specs = append(specs, teamSpecs()...)
	}
	reconnect := false
	online := a.peers[:0]
	for _, peer := range a.peers {
		if peer.disconnected() {
			reconnect = true
		} else {
			online = append(online, peer)
		}
	}
	a.peers = online
	if a.remote == nil || reconnect {
		rem, e := a.discover(ctx)
		if e != nil {
			a.CloseMCP()
			return nil, e
		}
		a.remoteSpecs = rem
	}
	resources := false
	for _, r := range a.servers {
		resources = resources || r.resources
	}
	if len(a.remoteSpecs) == 0 && !resources {
		return specs, nil
	}
	if len(a.remoteSpecs) == 1 && !resources {
		all := append(specs, a.remoteSpecs...)
		if len(tools.JSON(provider.Payload("openai", provider.Request{Tools: all})["tools"])) <= 4800 {
			return all, nil
		}
	}
	return append(specs, tools.Spec("mcp_call", "Omit name: catalog. resources/list or resources/read: server,uri.", "name? arguments?:object")), nil
}
func (a *Agent) progress(b provider.Block, out string) {
	if a.Progress == nil {
		return
	}
	arg := tools.Str(b.Input, "path")
	switch b.Name {
	case "exec_command":
		arg = tools.Str(b.Input, "cmd")
	case "search_files":
		arg = tools.Str(b.Input, "pattern")
	case "write_stdin":
		arg = fmt.Sprint(b.Input["session_id"])
	case "apply_patch":
		arg = strings.TrimSpace(out)
		arg = strings.TrimPrefix(arg, "Update ")
	case "update_plan":
		if strings.HasPrefix(out, "Tool error:") {
			arg = out
			break
		}
		arg = a.Tools.Explanation
		for _, item := range a.Tools.Plan {
			step, _ := item.(Object)
			status := tools.Str(step, "status")
			mark := map[string]string{"completed": "✔", "in_progress": "▶", "pending": "○"}[status]
			arg += "\n  " + mark + " [" + status + "] " + tools.Str(step, "step")
		}
	}
	fmt.Fprintln(a.Progress, security.Redact("• "+b.Name+"("+arg+")"))
}

// Switch threads without carrying over a worker, shell, or billing session.
func (a *Agent) Switch(ctx context.Context, thread *Thread) {
	a.ResetApprovals()
	a.Images = nil
	a.CloseMCP()
	a.Tools.Sessions.Reset()
	if a.Team != nil {
		a.Team.Close()
		a.Team = NewTeam(ctx)
	}
	a.Tools.Plan = nil
	a.Tools.Explanation = ""
	a.Tools.PlanOnly = thread.PlanOnly
	a.costs = nil
	a.Thread = thread
	a.header = ""
	a.remote = nil
	a.remoteSpecs = nil
}

func (a *Agent) request(ctx context.Context, req provider.Request) (provider.Result, error) {
	c := a.Client
	if a.Progress == nil || a.Events != nil || a.Reviewing {
		return c.Do(ctx, req)
	}
	pending := ""
	streamed := false
	c.Delta = func(kind, text string) {
		if kind != "text" || text == "" {
			return
		}
		streamed = true
		var ready string
		ready, pending = security.RedactChunk(pending + text)
		fmt.Fprint(a.Progress, ready)
	}
	result, err := c.Do(ctx, req)
	if streamed {
		fmt.Fprintln(a.Progress, security.Redact(pending))
	} else if text := result.Message.Plain(); text != "" {
		fmt.Fprintln(a.Progress, security.Redact(text))
	}
	return result, err
}

// Interrupt discards process handles and partial tool exchanges but keeps
// the selected thread, its settings and completed messages.
func (a *Agent) Interrupt(ctx context.Context) {
	a.CloseMCP()
	a.Tools.Sessions.Reset()
	if a.Team != nil {
		a.Team.Close()
		a.Team = NewTeam(ctx)
	}
	msgs := a.Thread.Messages
	if len(msgs) > 0 && msgs[len(msgs)-1].Role == "assistant" && hasCall(msgs[len(msgs)-1]) {
		a.Thread.Messages = msgs[:len(msgs)-1]
	}
}
