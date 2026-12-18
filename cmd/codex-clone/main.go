package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slim/internal/agent"
	"slim/internal/overlay"
	"slim/internal/provider"
	"slim/internal/security"
	"slim/internal/tools"
	"slim/prompts"
	"strconv"
	"strings"
)

const version = "0.178.0-slim.5"

var help = "slim-cdx " + version + `
  exec|review [flags] [prompt]    prompt also accepted via stdin or -p
  [exec] resume|fork [--last|THREAD_ID] [prompt]    threads list
  --continue [prompt]  resume the last thread
  review [--uncommitted | --base BRANCH | --commit SHA] [focus]
  -i, --image PATH  attach a local image (repeatable, 5 MiB each)
  app-server        JSON-RPC 2.0 over stdin/stdout
  --profile NAME  -c key=value (repeat for additional settings)
  --goal OBJECTIVE --max-turns N --effort LEVEL
  --max-tokens N    output limit (CODEX_MAX_TOKENS, default ` + strconv.Itoa(provider.DefaultMaxTokens) + `)
  REPL: /goal OBJECTIVE|status|clear  /persistent  /status  /cost  /model
        /approvals /sandbox /diff /review /compact /plan /init /resume /fork
        /clear /mcp /skills /rewind [N] @path !cmd
        /help /history /branches /export [file] /compact [focus] /statusbar
  auth login|status|logout [--global]   skills    doctor
  mcp add NAME URL | mcp list | mcp remove NAME
  --provider responses|openai|anthropic --base-url URL --api-key KEY --model MODEL
  --worktree DIR (-w) --ephemeral --json -o FILE --output-schema JSON|PATH
  --sandbox read-only|workspace-write|danger-full-access --add-dir PATH
  --ask-for-approval untrusted|on-failure|on-request|never --dangerously-bypass-approvals-and-sandbox
No arguments starts the interactive terminal. /exit quits.`

type options struct {
	images                                               []string
	profile, base, commit                                string
	overrides                                            []string
	maxTokens                                            int
	explicit                                             map[string]bool
	goal, turns                                          string
	auth                                                 security.Auth
	root, mode, approval, output, schema, prompt, effort string
	global, ephemeral, events, last, bypass              bool
	extra, args                                          []string
}

func parse(args []string) (options, error) {
	v := options{explicit: map[string]bool{}, root: ".", mode: "workspace-write", approval: "on-request"}
	var tokens string
	flags := map[string]*string{"--profile": &v.profile, "--base": &v.base, "--commit": &v.commit, "--max-tokens": &tokens, "--goal": &v.goal, "--max-turns": &v.turns, "--provider": &v.auth.Provider, "--api-key": &v.auth.Key, "--base-url": &v.auth.Base, "--model": &v.auth.Model, "--worktree": &v.root, "-w": &v.root, "--sandbox": &v.mode, "--ask-for-approval": &v.approval, "-o": &v.output, "--output-schema": &v.schema, "-p": &v.prompt, "--effort": &v.effort}
	for i := 0; i < len(args); i++ {
		if len(v.args) == 4 && v.args[0] == "mcp" && v.args[1] == "add" {
			v.args = append(v.args, args[i:]...)
			break
		}
		k, s, has := strings.Cut(args[i], "=")
		if k == "--" {
			v.args = append(v.args, args[i+1:]...)
			break
		}
		if dest := flags[k]; dest != nil || k == "--add-dir" || k == "-c" || k == "-i" || k == "--image" {
			v.explicit[k] = true
			if !has {
				i++
				if i == len(args) {
					return v, fmt.Errorf("value required for %s", k)
				}
				s = args[i]
			}
			if k == "--api-key" {
				security.Register(s)
			}
			if k == "-i" || k == "--image" {
				v.images = append(v.images, s)
			} else if k == "-c" {
				v.overrides = append(v.overrides, s)
			} else if dest == nil {
				v.extra = append(v.extra, s)
			} else {
				*dest = s
			}
			continue
		}
		switch k {
		case "--uncommitted":
			v.explicit[k] = true
		case "--continue":
			v.explicit[k] = true
			v.last = true
		case "--last":
			v.last = true
		case "--json":
			v.events = true
		case "--global":
			v.global = true
		case "--ephemeral":
			v.ephemeral = true
		case "--dangerously-bypass-approvals-and-sandbox":
			v.bypass = true
		case "--help", "-h":
			v.args = []string{"help"}
			return v, nil
		case "--version", "-V":
			v.args = []string{"version"}
			return v, nil
		default:
			if strings.HasPrefix(k, "-") && k != "-" {
				return v, fmt.Errorf("unknown flag")
			}
			v.args = append(v.args, args[i])
		}
	}
	source := "--max-tokens"
	if !v.explicit[source] {
		source = "CODEX_MAX_TOKENS"
		tokens = os.Getenv(source)
	}
	v.maxTokens = provider.DefaultMaxTokens
	if v.explicit["--max-tokens"] || tokens != "" {
		n, e := strconv.Atoi(tokens)
		if e != nil || n < 1 {
			return v, fmt.Errorf("%s must be a positive integer", source)
		}
		v.maxTokens = n
	}
	if v.bypass {
		v.explicit["--sandbox"] = true
		v.explicit["--ask-for-approval"] = true
		v.mode = "danger-full-access"
		v.approval = "never"
	}
	return v, v.validate()
}
func (v options) validate() error {
	if v.mode != "danger-full-access" && v.mode != "read-only" && v.mode != "workspace-write" {
		return errors.New("invalid sandbox")
	}
	if v.approval != "untrusted" && v.approval != "on-failure" && v.approval != "on-request" && v.approval != "never" {
		return errors.New("invalid approval policy")
	}
	return nil
}
func (v *options) configure(c agent.Config) error {
	if !v.explicit["--model"] && c.Model != "" {
		v.auth.Model = c.Model
	}
	if !v.explicit["--provider"] && c.ModelProvider != "" {
		v.auth.Provider = c.ModelProvider
	}
	if !v.explicit["--ask-for-approval"] && c.Approval != "" {
		v.approval = c.Approval
	}
	if !v.explicit["--sandbox"] && c.Sandbox != "" {
		v.mode = c.Sandbox
	}
	if !v.explicit["--max-tokens"] && c.MaxTokens > 0 && (os.Getenv("CODEX_MAX_TOKENS") == "" || v.hasOverride("max_tokens")) {
		v.maxTokens = c.MaxTokens
	}
	return v.validate()
}
func (v options) hasOverride(key string) bool {
	for _, s := range v.overrides {
		k, _, _ := strings.Cut(s, "=")
		if strings.TrimSpace(k) == key {
			return true
		}
	}
	return false
}
func (v *options) restore(saved agent.Settings) error {
	if !v.explicit["--model"] && !v.hasOverride("model") && saved.Model != "" {
		v.auth.Model = saved.Model
	}
	if !v.explicit["--provider"] && !v.hasOverride("model_provider") && saved.Provider != "" {
		v.auth.Provider = saved.Provider
	}
	if !v.explicit["--effort"] {
		v.effort = saved.Effort
	}
	if !v.explicit["--sandbox"] && !v.hasOverride("sandbox_mode") && saved.Sandbox != "" {
		v.mode = saved.Sandbox
	}
	if !v.explicit["--ask-for-approval"] && !v.hasOverride("approval_policy") && saved.Approval != "" {
		v.approval = saved.Approval
	}
	if !v.explicit["--add-dir"] {
		v.extra = saved.AddDirs
	}
	return v.validate()
}
func directory(s string) (string, error) {
	p, e := filepath.Abs(s)
	if e != nil {
		return "", e
	}
	p, e = filepath.EvalSymlinks(p)
	if e != nil {
		return "", e
	}
	st, e := os.Stat(p)
	if e != nil || !st.IsDir() {
		return "", fmt.Errorf("invalid workspace %s", p)
	}
	return p, nil
}
func printJSON(v any) { fmt.Println(security.Redact(tools.JSON(v))) }
func main() {
	e := run(context.Background(), os.Args[1:])
	if e != nil {
		fmt.Fprintln(os.Stderr, security.Redact(e.Error()))
		os.Exit(1)
	}
}
func run(ctx context.Context, args []string) error {
	v, e := parse(args)
	if e != nil {
		return e
	}
	cmd := "repl"
	rest := v.args
	if v.explicit["--continue"] {
		if len(rest) > 0 && rest[0] == "exec" {
			rest = append([]string{"exec", "resume"}, rest[1:]...)
		} else if len(rest) == 0 || rest[0] != "resume" {
			rest = append([]string{"resume"}, rest...)
		}
	}
	if len(rest) > 0 {
		cmd, rest = rest[0], rest[1:]
	} else if v.prompt != "" {
		cmd = "exec"
	}
	switch cmd {
	case "help":
		fmt.Println(help)
		return nil
	case "version":
		fmt.Println(version)
		return nil
	}
	root, e := directory(v.root)
	if e != nil {
		return e
	}
	home, e := os.UserHomeDir()
	if e != nil {
		return e
	}
	cfg, e := agent.LoadConfig(root, home, v.profile, v.overrides)
	if e != nil {
		return e
	}
	if e = v.configure(cfg); e != nil {
		return e
	}
	count := 0
	for _, flag := range []string{"--base", "--commit", "--uncommitted"} {
		if v.explicit[flag] {
			count++
		}
	}
	if count > 1 || count > 0 && cmd != "review" || v.explicit["--base"] && v.base == "" || v.explicit["--commit"] && v.commit == "" {
		return errors.New("review accepts one of --uncommitted, --base BRANCH, --commit SHA")
	}
	nested := cmd == "exec" && len(rest) > 0 && (rest[0] == "resume" || rest[0] == "fork")
	if nested {
		cmd, rest = rest[0], rest[1:]
	}
	thread := agent.NewThread()
	if cmd == "resume" || cmd == "fork" {
		id := ""
		if !v.last && len(rest) > 0 {
			id, rest = rest[0], rest[1:]
		}
		thread, e = agent.Load(root, id)
		if e != nil {
			return e
		}
		if e = v.restore(thread.Settings); e != nil {
			return e
		}
		if cmd == "fork" {
			thread = thread.Fork()
		}
	}
	interactive := cmd == "repl" || cmd == "resume" && !nested && len(rest) == 0 && v.prompt == "" && v.goal == ""
	if !interactive {
		var stop context.CancelFunc
		ctx, stop = signal.NotifyContext(ctx, os.Interrupt)
		defer stop()
	}
	t := &tools.Tools{Root: root, Mode: v.mode, PlanOnly: thread.PlanOnly}
	defer t.Sessions.Close()
	for _, extra := range v.extra {
		p, e := directory(extra)
		if e != nil {
			return e
		}
		if security.ProtectedRoot(p) {
			return fmt.Errorf("protected additional directory %s", p)
		}
		t.Extra = append(t.Extra, p)
	}
	local, e := security.Safe(root, ".codex-clone/auth.json", true)
	if e != nil {
		return e
	}
	global, e := security.Safe(home, ".codex-clone/auth.json", true)
	if e != nil {
		return e
	}
	paths := []string{local, global}
	if v.global {
		paths = paths[1:]
	}
	if cmd == "auth" && len(rest) > 0 && rest[0] == "logout" {
		e = os.Remove(paths[0])
		if e != nil && !os.IsNotExist(e) {
			return e
		}
		fmt.Println("Logged out")
		return nil
	}
	auth, e := security.Resolve(v.auth, paths...)
	if e != nil {
		return e
	}
	input := bufio.NewReader(os.Stdin)
	ask := func(q string) (string, error) {
		fmt.Fprint(os.Stderr, security.Redact(q)+" ")
		s, e := input.ReadString('\n')
		if len(s) > 0 {
			e = nil
		}
		return strings.TrimSpace(s), e
	}
	if cmd == "auth" {
		if len(rest) == 0 {
			return errors.New("auth login|status|logout")
		}
		switch rest[0] {
		case "login":
			if auth.Key == "" {
				auth.Key, e = security.ReadKey(ask)
				if e != nil {
					return e
				}
				security.Register(auth.Key)
			}
			if e = security.SaveAuth(paths[0], auth); e != nil {
				return e
			}
		case "status":
		default:
			return errors.New("unknown auth command")
		}
		printJSON(auth.Status())
		return nil
	}
	runtimeConfig := cfg
	if e = runtimeConfig.ApplyEnvironment(); e != nil {
		return e
	}
	if v.explicit["--max-turns"] {
		n, err := strconv.Atoi(v.turns)
		if err != nil || n < 1 {
			return errors.New("--max-turns must be positive")
		}
		runtimeConfig.MaxGoalTurns = n
	}
	t.AllowFetch = runtimeConfig.AllowFetch
	a := &agent.Agent{Tools: t, Approval: v.approval, Config: runtimeConfig, Team: agent.NewTeam(ctx), Thread: thread, Ephemeral: v.ephemeral, Model: auth.Model, Effort: v.effort, Warning: os.Stderr, Client: provider.Client{MaxTokens: v.maxTokens, Provider: auth.Provider, BaseURL: auth.Base, Key: auth.Key}}
	defer func() { a.Team.Close() }()
	defer a.CloseMCP()
	if v.events {
		a.Events = os.Stdout
	}
	switch cmd {
	case "app-server":
		return serve(ctx, input, os.Stdout, a)
	case "doctor":
		rg, embedded := overlay.SearchBinary()
		printJSON(agent.Object{"version": version, "workspace": root, "auth": auth.Status(), "embedded_rg": embedded, "cache_dir": overlay.CacheDir(), "rg_path": rg, "sandbox": t.Mode, "approval": v.approval, "max_tokens": v.maxTokens, "project_doc_max_bytes": cfg.DocLimit})
		return nil
	case "skills":
		printJSON(agent.Skills(agent.Project(root)))
		return nil
	case "mcp":
		if len(rest) == 0 {
			return errors.New("mcp add NAME URL|COMMAND [ARGS...] | list | remove NAME")
		}
		switch {
		case rest[0] == "list":
			printJSON(cfg.ServerList())
			return nil
		case rest[0] == "add" && len(rest) >= 3:
			cfg, e = agent.ReadLegacy(root)
			if e != nil {
				return e
			}
			name, target := rest[1], rest[2]
			if name == "" || target == "" {
				return errors.New("MCP name and target required")
			}
			if strings.HasPrefix(strings.ToLower(target), "https://") || strings.HasPrefix(strings.ToLower(target), "http://") {
				if len(rest) != 3 {
					return errors.New("URL servers do not accept command arguments")
				}
				delete(cfg.Stdio, name)
				cfg.Servers[name] = target
			} else {
				if strings.Contains(target, "://") {
					return errors.New("expected HTTP(S) URL or command")
				}
				delete(cfg.Servers, name)
				cfg.Stdio[name] = agent.StdioConfig{Command: target, Args: rest[3:]}
			}
		case rest[0] == "remove" && len(rest) == 2:
			cfg, e = agent.ReadLegacy(root)
			if e != nil {
				return e
			}
			delete(cfg.Servers, rest[1])
			delete(cfg.Stdio, rest[1])
		default:
			return errors.New("invalid mcp arguments")
		}
		return cfg.Save(root)
	case "threads":
		list, e := agent.Threads(root)
		if e != nil {
			return e
		}
		for _, th := range list {
			printJSON(agent.Object{"id": th.ID, "parent": th.Parent, "updated": th.Updated, "usage": th.Total()})
		}
		return nil
	case "resume", "fork":
		if !v.events && (interactive || t.PlanOnly) && !(cmd == "fork" && len(rest) == 0 && v.prompt == "") {
			fmt.Fprintf(os.Stderr, "%s %s | %d messages | %s | %s | approval=%s | plan_only=%t | session approvals reset\n", cmd, thread.ID, len(thread.Messages), security.Redact(a.Model), t.Mode, a.Approval, t.PlanOnly)
		}
		if t.PlanOnly && v.output != "" {
			return errors.New("Plan mode prevents writing -o output")
		}
		if !nested && len(rest) == 0 && v.prompt == "" && v.goal == "" {
			if cmd == "fork" {
				if e = a.Save(); e != nil {
					return e
				}
				printJSON(agent.Object{"id": thread.ID, "parent": thread.Parent, "plan_only": t.PlanOnly, "messages": len(thread.Messages)})
				return nil
			}
			cmd = "repl"
		} else {
			cmd = "exec"
		}
	case "review":
		a.Reviewing = true
		a.Extra = prompts.Review
		t.Mode = "read-only"
	case "exec", "repl":
	default:
		return errors.New("unknown command, see --help")
	}
	if v.explicit["--goal"] {
		if e = thread.SetGoal(v.goal); e != nil {
			return e
		}
		if e = a.Save(); e != nil {
			return e
		}
	}
	stat, _ := os.Stdin.Stat()
	if cmd == "repl" || stat != nil && stat.Mode()&os.ModeCharDevice != 0 {
		t.Ask = ask
	}
	for _, path := range v.images {
		block, err := t.Image(path)
		if err != nil {
			return err
		}
		a.Images = append(a.Images, block)
	}
	if cmd == "repl" {
		return repl(ctx, a, auth, paths[0], promptReader(input, t, ask, v.events))
	}
	prompt := strings.TrimSpace(strings.Join(append([]string{v.prompt}, rest...), " "))
	piped := stat != nil && stat.Mode()&os.ModeCharDevice == 0
	if prompt == "-" || (piped && (nested || prompt == "" && cmd != "review")) {
		b, err := io.ReadAll(input)
		if err != nil {
			return err
		}
		content := strings.TrimSpace(string(b))
		if prompt == "" || prompt == "-" {
			prompt = content
		} else if content != "" {
			prompt += "\n\n<stdin>" + content + "</stdin>"
		}
	}
	if cmd == "exec" && prompt == "" && thread.Goal.Status == "active" {
		prompt = thread.Goal.Objective
	}
	emptyReview := false
	if cmd == "review" {
		diff, err := agent.CollectReview(ctx, t, v.base, v.commit)
		if err != nil {
			return a.FailedReview(err)
		}
		emptyReview = strings.TrimSpace(diff) == ""
		prompt += "\nReview these changes:\n" + diff
	}
	if prompt == "" && len(a.Images) > 0 {
		prompt = "Inspect the attached images."
	}
	if prompt == "" {
		return errors.New("prompt required")
	}
	var schema agent.Object
	if v.schema != "" {
		raw := []byte(v.schema)
		if !json.Valid(raw) {
			p, e := t.Resolve(v.schema)
			if e != nil {
				return e
			}
			raw, e = os.ReadFile(p)
			if e != nil {
				return e
			}
		}
		if e = json.Unmarshal(raw, &schema); e != nil {
			return e
		}
		a.Extra += "\nReturn only JSON matching this schema:\n" + string(raw)
	}
	if schema != nil {
		a.Validate = func(answer string) error {
			var data any
			if e := json.Unmarshal([]byte(answer), &data); e != nil {
				return fmt.Errorf("output is not JSON: %w", e)
			}
			return validate(schema, data, "$")
		}
	}
	var answer string
	if emptyReview {
		answer, e = a.EmptyReview()
	} else {
		e = tracked(a, func() error { var err error; answer, err = a.Run(ctx, prompt, cmd == "exec"); return err })
	}
	if e != nil {
		return e
	}
	if v.output != "" {
		path, e := t.Resolve(v.output)
		if e != nil {
			return e
		}
		if e = tools.Atomic(path, []byte(answer)); e != nil {
			return e
		}
	}
	if !v.events {
		fmt.Println(plain(answer))
	}
	return nil
}
func repl(ctx context.Context, a *agent.Agent, auth security.Auth, path string, ask func(string) (string, error)) error {
	color, restore := terminalColor(os.Stdout, a.Events != nil)
	defer restore()
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	defer signal.Stop(interrupts)
	if a.Events == nil {
		a.Progress = plainWriter{os.Stdout}
		a.Tools.ShowDiff = func(s string) { fmt.Print(renderDiff(security.Redact(s), color)) }
	}
	var checkpoints history
	report := func(e error) {
		if e != nil {
			fmt.Fprintln(os.Stderr, security.Redact(e.Error()))
		}
	}
	st, _ := os.Stdin.Stat()
	showStatus := st != nil && st.Mode()&os.ModeCharDevice != 0 && a.Events == nil && os.Getenv("CODEX_NO_STATUS") == ""
	report(checkpoints.load(a))
	for {
		prompt := "codex>"
		if showStatus {
			u := a.Thread.Total()
			prompt = fmt.Sprintf("[%s | %s | plan=%t | %d tokens] codex>", a.Model, a.Tools.Mode, a.Tools.PlanOnly, u.Input+u.Output)
		}
		line, e := ask(prompt)
		if e == io.EOF {
			return nil
		}
		if e != nil {
			return e
		}
		// Discard signals received at the idle prompt, before starting work.
		select {
		case <-interrupts:
			continue
		default:
		}
		k, value, _ := strings.Cut(line, " ")
		value = strings.TrimSpace(value)
		switch k {
		case "":
			continue
		case "/statusbar":
			showStatus = value == "on" || value == "" && !showStatus
			fmt.Println("Status bar", showStatus)
		case "/help":
			fmt.Println(help)
			fmt.Println(commands)
		case "/history", "/branches", "/export":
			report(panel(a, k, value))
		case "/exit":
			return nil
		case "/approvals", "/sandbox":
			v := options{approval: a.Approval, mode: a.Tools.Mode}
			if value != "" {
				if k == "/approvals" {
					v.approval = value
				} else {
					v.mode = value
				}
				if e = v.validate(); e != nil {
					report(e)
					continue
				}
				a.ResetApprovals()
				a.Interrupt(ctx)
				a.Tools.Mode, a.Approval = v.mode, v.approval
				report(a.Save())
			}
			printJSON(agent.Object{"sandbox": a.Tools.Mode, "approval": a.Approval})
		case "/mcp":
			args := strings.Fields(value)
			if len(args) == 0 {
				printJSON(a.MCPStatus())
				continue
			}
			var server, uri string
			switch {
			case args[0] == "resources" && len(args) <= 2:
				if len(args) == 2 {
					server = args[1]
				}
			case args[0] == "read" && len(args) == 3:
				server, uri = args[1], args[2]
			default:
				report(errors.New("/mcp resources [server] or /mcp read server URI. Prompts and OAuth discovery are unavailable."))
				continue
			}
			report(interruptible(ctx, interrupts, a, func(ctx context.Context) error {
				out, e := a.Resources(ctx, server, uri)
				if e == nil {
					fmt.Println(plain(security.Redact(out)))
				}
				return e
			}))
		case "/cost":
			spending, e := a.Spending()
			if e != nil {
				report(e)
			} else {
				printJSON(spending)
			}
		case "/clear", "/fork", "/resume":
			if e = changeThread(ctx, a, &auth, path, k, value); e != nil {
				report(e)
			} else {
				report(checkpoints.load(a))
			}
		case "/rewind":
			report(checkpoints.rewind(a, value))
		case "/config":
			sanitized := a.Config
			sanitized.Stdio = nil
			printJSON(sanitized)
		case "/status":
			spending, err := a.Spending()
			if err != nil {
				return err
			}
			auth.Model = a.Model
			usage := a.Thread.Total()
			hit := 100 * float64(usage.Cached) / float64(max(usage.Input, 1))
			printJSON(agent.Object{"auth": auth.Status(), "usage": usage, "cache_hit_percent": hit, "max_tokens": a.Client.MaxTokens, "thread": a.Thread.ID, "sandbox": a.Tools.Mode, "plan": a.Tools.PlanOnly, "approval": a.Approval, "add_dirs": a.Tools.Extra, "effort": a.Effort, "goal": a.Thread.Goal, "persistent": a.Thread.Persistent, "spending": spending})
		case "/goal":
			switch value {
			case "", "status":
			case "clear":
				a.Thread.Goal = agent.Goal{}
			default:
				if err := a.Thread.SetGoal(value); err != nil {
					fmt.Fprintln(os.Stderr, err)
					continue
				}
			}
			if value != "" && value != "status" {
				if e = a.Save(); e != nil {
					return e
				}
			}
			printJSON(a.Thread.Goal)
		case "/persistent":
			a.Thread.Persistent = !a.Thread.Persistent
			if e = a.Save(); e != nil {
				return e
			}
			printJSON(agent.Object{"persistent": a.Thread.Persistent})
		case "/model":
			if value != "" {
				a.Model = value
				if e = a.Save(); e != nil {
					return e
				}
			}
			fmt.Println(security.Redact(a.Model))
		case "/effort":
			if value != "" {
				a.Effort = value
				if e = a.Save(); e != nil {
					return e
				}
			}
			fmt.Println(security.Redact(a.Effort))
		case "/plan":
			a.ResetApprovals()
			a.Interrupt(ctx)
			a.Tools.PlanOnly = !a.Tools.PlanOnly
			if e = a.Save(); e != nil {
				return e
			}
			fmt.Println("Plan mode", a.Tools.PlanOnly)
		case "/compact":
			before := len(a.Thread.Messages)
			if e = a.Compact(value); e != nil {
				return e
			}
			fmt.Printf("Checkpoint saved (%d → %d messages, focus %q)\n", before, len(a.Thread.Messages), security.Redact(value))
		case "/diff":
			var diff string
			err := interruptible(ctx, interrupts, a, func(sub context.Context) error {
				var e error
				diff, e = agent.CollectReview(sub, a.Tools, "", "")
				return e
			})
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
			} else if diff == "" {
				fmt.Println(agent.NoChanges)
			} else {
				fmt.Println(renderDiff(diff, color))
			}
		case "/usage":
			printJSON(a.Thread.Total())
		case "/agents":
			printJSON(a.Team.List())
		case "/skills":
			printJSON(agent.Skills(agent.Project(a.Tools.Root)))
		case "/login":
			if value == "" {
				value, e = security.ReadKey(ask)
				if e != nil {
					return e
				}
			}
			security.Register(value)
			auth.Key = value
			a.Client.Key = value
			if e = security.SaveAuth(path, auth); e != nil {
				return e
			}
		default:
			if strings.HasPrefix(k, "//") {
				line = line[1:]
			} else if strings.HasPrefix(k, "/") && k != "/init" && k != "/review" || k == "/init" && value != "" {
				report(fmt.Errorf("Unknown command %q. Try %s or /help. Use // for literal text.", k, nearest(k)))
				continue
			}
			if showStatus {
				fmt.Fprintln(os.Stderr, "Working… Ctrl+C to interrupt.")
			}
			report(checkpoints.capture(a, func() error {
				return interruptible(ctx, interrupts, a, func(sub context.Context) error { return runInput(sub, a, line) })
			}))
		}
	}
}
