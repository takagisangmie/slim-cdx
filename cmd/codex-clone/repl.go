package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slim/internal/agent"
	"slim/internal/provider"
	"slim/internal/security"
	"slim/internal/tools"
	"slim/prompts"
	"strconv"
	"strings"
)

type checkpoint struct {
	Thread      *agent.Thread
	Files       tools.Changes
	Plan        []any
	Explanation string
}
type history []checkpoint

func (h *history) capture(a *agent.Agent, run func() error) error {
	snapshot := a.Thread.Fork()
	snapshot.ID, snapshot.Parent = a.Thread.ID, a.Thread.Parent
	files := tools.Changes{}
	c := checkpoint{snapshot, files, a.Tools.Plan, a.Tools.Explanation}
	a.Tools.Tracking = files
	defer func() { a.Tools.Tracking = nil }()
	e := run()
	if len(files) > 0 || len(snapshot.Messages) != len(a.Thread.Messages) || snapshot.Checkpoint != a.Thread.Checkpoint {
		*h = append(*h, c)
		if len(*h) > 20 {
			*h = append(history{}, (*h)[len(*h)-20:]...)
		}
		if err := a.Save(); err != nil {
			return errors.Join(e, err)
		}
		if err := h.persist(a); err != nil {
			return errors.Join(e, err)
		}
	}
	return e
}
func (h *history) rewind(a *agent.Agent, value string) error {
	if len(*h) == 0 {
		return errors.New("No checkpoints to rewind in this thread.")
	}
	n := 1
	if value != "" {
		n, _ = strconv.Atoi(value)
	}
	if n <= 0 || n > len(*h) {
		return fmt.Errorf("rewind needs 1 to %d available checkpoints", len(*h))
	}
	start := len(*h) - n
	c := (*h)[start]
	var files []tools.Changes
	for _, step := range (*h)[start:] {
		files = append(files, step.Files)
	}
	if err := a.Tools.Rewind(files); err != nil {
		return err
	}
	a.Thread = c.Thread
	a.Tools.Plan = c.Plan
	a.Tools.Explanation = c.Explanation
	*h = (*h)[:start]
	if err := a.Save(); err != nil {
		return err
	}
	if e := h.persist(a); e != nil {
		return e
	}
	printJSON(agent.Object{"rewound": n, "thread": a.Thread.ID})
	return nil
}
func inlineFiles(t *tools.Tools, line string, attachments ...*[]provider.Block) (string, error) {
	var extra strings.Builder
	seen := map[string]bool{}
	refs, err := references(line)
	if err != nil {
		return "", err
	}
	for _, name := range refs {
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		switch strings.ToLower(filepath.Ext(name)) {
		case ".png", ".jpg", ".jpeg", ".gif", ".webp":
			if len(attachments) == 0 {
				return "", fmt.Errorf("image input unavailable")
			}
			block, e := t.Image(name)
			if e != nil {
				return "", e
			}
			*attachments[0] = append(*attachments[0], block)
			continue
		}
		path, err := t.Resolve(name)
		if err != nil {
			return "", err
		}
		st, err := os.Stat(path)
		if err != nil {
			return "", err
		}
		if !st.Mode().IsRegular() || st.Size()+int64(extra.Len()) > 128<<10 {
			return "", fmt.Errorf("@file needs regular text files totaling at most 128 KiB")
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		if strings.ContainsRune(string(b), 0) {
			return "", fmt.Errorf("binary reference: %s", name)
		}
		fmt.Fprintf(&extra, "\n\nFile %q:\n%s", name, security.Redact(string(b)))
	}
	return line + extra.String(), nil
}
func runInput(ctx context.Context, a *agent.Agent, line string) error {
	if command, ok := strings.CutPrefix(line, "!"); ok {
		out, e := a.Local(ctx, "exec_command", agent.Object{"cmd": strings.TrimSpace(command), "yield_time_ms": 10000})
		if e == nil {
			fmt.Println(security.Redact(out))
		}
		return e
	}
	if line == "/init" {
		path, e := a.Tools.Resolve("AGENTS.md")
		if e != nil {
			return e
		}
		if _, e = os.Lstat(path); !os.IsNotExist(e) {
			return fmt.Errorf("AGENTS.md already exists or cannot be accessed")
		}
		out, e := a.Local(ctx, "apply_patch", agent.Object{"patch": "*** Begin Patch\n*** Add File: AGENTS.md\n+# Project guidance\n+\n+## Layout\n+List source and test directories here.\n+\n+## Verification\n+Document setup, build, and focused test commands here.\n+\n+## Editing\n+Follow local conventions and preserve unrelated changes.\n*** End Patch"})
		if e == nil {
			fmt.Print(out)
		}
		return e
	}
	if line == "/review" || strings.HasPrefix(line, "/review ") {
		args := strings.Fields(line)
		v, e := parse(args[1:])
		if e != nil {
			return e
		}
		if v.base != "" && v.commit != "" || v.explicit["--uncommitted"] && (v.base != "" || v.commit != "") {
			return fmt.Errorf("choose a single review target")
		}
		diff, e := agent.CollectReview(ctx, a.Tools, v.base, v.commit)
		if e != nil {
			return e
		}
		if diff == "" {
			fmt.Println(agent.NoChanges)
			return nil
		}
		mode, extra := a.Tools.Mode, a.Extra
		a.Tools.Mode = "read-only"
		a.Extra = prompts.Review
		a.Reviewing = true
		answer, e := a.Run(ctx, strings.Join(v.args, " ")+"\nReview these changes:\n"+diff, false)
		a.Reviewing = false
		a.Tools.Mode = mode
		a.Extra = extra
		if e == nil && a.Events == nil {
			fmt.Println(plain(answer))
		}
		if e == nil {
			e = a.Save()
		}
		return e
	}
	var images []provider.Block
	prompt, e := inlineFiles(a.Tools, line, &images)
	if e != nil {
		return e
	}
	a.Images = append(a.Images, images...)
	_, e = a.Run(ctx, prompt, a.Thread.Persistent)
	return e
}
func changeThread(ctx context.Context, a *agent.Agent, auth *security.Auth, path, k, value string) error {
	thread := agent.NewThread()
	thread.PlanOnly = a.Tools.PlanOnly
	switch k {
	case "/resume", "/fork":
		if k == "/fork" && value == "" {
			thread = a.Thread
		} else {
			saved, e := agent.Load(a.Tools.Root, value)
			if e != nil {
				return e
			}
			thread = saved
			v := options{mode: a.Tools.Mode, approval: a.Approval}
			if e = v.restore(thread.Settings); e != nil {
				return e
			}
			for _, p := range v.extra {
				dir, e := directory(p)
				if e != nil || !filepath.IsAbs(p) || security.ProtectedRoot(dir) || dir != p {
					return fmt.Errorf("invalid saved directory: %s", p)
				}
			}
			if v.auth.Provider != auth.Provider && v.auth.Provider != "" {
				home, _ := os.UserHomeDir()
				global, e := security.Safe(home, ".codex-clone/auth.json", true)
				if e != nil {
					return e
				}
				resolved, e := security.Resolve(v.auth, path, global)
				if e != nil {
					return e
				}
				*auth = resolved
				a.Client.Provider, a.Client.Key, a.Client.BaseURL = resolved.Provider, resolved.Key, resolved.Base
			}
			if v.auth.Model != "" {
				a.Model = v.auth.Model
			}
			a.Tools.Mode, a.Approval, a.Effort, a.Tools.Extra = v.mode, v.approval, v.effort, v.extra
		}
		if k == "/fork" {
			thread = thread.Fork()
		}
	}
	thread.PlanOnly = thread.PlanOnly || a.Tools.PlanOnly
	a.Switch(ctx, thread)
	if e := a.Save(); e != nil {
		return e
	}
	printJSON(agent.Object{"thread": thread.ID, "parent": thread.Parent, "plan_only": thread.PlanOnly, "model": a.Model, "sandbox": a.Tools.Mode, "messages": len(thread.Messages)})
	return nil
}

type plainWriter struct{ io.Writer }

func (w plainWriter) Write(p []byte) (int, error) {
	_, err := io.WriteString(w.Writer, plain(string(p)))
	if err != nil {
		return 0, err
	}
	return len(p), nil
}
func plain(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\x1b", ""), "\u009b", "")
}

func useColor(tty, jsonMode bool) bool {
	_, disabled := os.LookupEnv("NO_COLOR")
	return tty && !jsonMode && !disabled && os.Getenv("TERM") != "dumb"
}
func terminalColor(out *os.File, jsonMode bool) (bool, func()) {
	st, e := out.Stat()
	if !useColor(e == nil && st.Mode()&os.ModeCharDevice != 0, jsonMode) {
		return false, func() {}
	}
	return enableANSI(out)
}

func renderDiff(diff string, color bool) string {
	diff = plain(diff)
	if !color {
		return diff
	}
	lines := strings.Split(diff, "\n")
	for i, line := range lines {
		code := ""
		switch {
		case strings.HasPrefix(line, "@@"):
			code = "36"
		case strings.HasPrefix(line, "+"):
			code = "32"
		case strings.HasPrefix(line, "-"):
			code = "31"
		}
		if code != "" {
			lines[i] = "\x1b[" + code + "m" + line + "\x1b[0m"
		}
	}
	return strings.Join(lines, "\n")
}

// Successful turns leave background command contexts alive. Ctrl+C cancels
// just the current operation, then drains its workers before the next prompt.
func interruptible(parent context.Context, interrupts <-chan os.Signal, a *agent.Agent, run func(context.Context) error) error {
	sub, cancel := context.WithCancel(context.WithoutCancel(parent))
	stop := context.AfterFunc(parent, cancel)
	defer stop()
	done := make(chan struct{})
	joined := make(chan struct{})
	go func() {
		defer close(joined)
		select {
		case <-interrupts:
			cancel()
		case <-done:
		}
	}()
	err := run(sub)
	close(done)
	<-joined
	if sub.Err() != nil {
		a.Interrupt(parent)
		return errors.New("Interrupted. Ready for another prompt.")
	}
	return err
}
func panel(a *agent.Agent, k, value string) error {
	switch k {
	case "/branches":
		all, e := agent.Threads(a.Tools.Root)
		if e != nil {
			return e
		}
		rows := []agent.Object{}
		for _, v := range all {
			rows = append(rows, agent.Object{"id": v.ID, "parent": v.Parent, "current": v.ID == a.Thread.ID, "messages": len(v.Messages), "plan_only": v.PlanOnly, "updated": v.Updated})
		}
		printJSON(rows)
	case "/history", "/export":
		var transcript strings.Builder
		fmt.Fprintf(&transcript, "# Thread %s\n", a.Thread.ID)
		if a.Thread.Checkpoint != "" {
			fmt.Fprintln(&transcript, a.Thread.Checkpoint)
		}
		for _, m := range a.Thread.Messages {
			if text := m.Plain(); text != "" {
				fmt.Fprintf(&transcript, "\n## %s\n%s\n", m.Role, text)
			}
		}
		text := plain(security.Redact(transcript.String()))
		if k == "/history" {
			fmt.Print(text)
			return nil
		}
		if a.Tools.PlanOnly || a.Tools.Mode == "read-only" {
			return fmt.Errorf("export disabled in read-only mode")
		}
		if value == "" {
			value = "thread-" + a.Thread.ID + ".md"
		}
		p, e := a.Tools.Writable(strings.Trim(value, "\"'"))
		if e != nil {
			return e
		}
		f, e := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return e
		}
		_, e = f.WriteString(text)
		e = errors.Join(e, f.Close())
		if e == nil {
			fmt.Println("Exported", security.Redact(p))
		}
		return e
	}
	return nil
}
