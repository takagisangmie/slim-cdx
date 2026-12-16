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
	"strings"
	"syscall"
)

const version = "0.177.4-slim.1"
const help = `slim-cdx 0.177.4-slim.1
  exec|review [flags] [prompt]    prompt also accepted via stdin or -p
  resume (--last|THREAD_ID) [prompt]    fork [THREAD_ID]    threads list
  auth login|status|logout [--global]   skills    doctor
  mcp add NAME URL | mcp list | mcp remove NAME
  --provider responses|openai|anthropic --base-url URL --api-key KEY --model MODEL
  --worktree DIR (-w) --ephemeral --json -o FILE --output-schema JSON|PATH
  --sandbox read-only|workspace-write|danger-full-access --add-dir PATH
  --ask-for-approval on-request|never --dangerously-bypass-approvals-and-sandbox
No arguments starts the interactive terminal. /exit quits.`

type options struct {
	auth                                                 security.Auth
	root, mode, approval, output, schema, prompt, effort string
	global, ephemeral, events, last, bypass              bool
	extra, args                                          []string
}

func parse(args []string) (options, error) {
	v := options{root: ".", mode: "workspace-write", approval: "on-request"}
	flags := map[string]*string{"--provider": &v.auth.Provider, "--api-key": &v.auth.Key, "--base-url": &v.auth.Base, "--model": &v.auth.Model, "--worktree": &v.root, "-w": &v.root, "--sandbox": &v.mode, "--ask-for-approval": &v.approval, "-o": &v.output, "--output-schema": &v.schema, "-p": &v.prompt, "--effort": &v.effort}
	for i := 0; i < len(args); i++ {
		k, s, has := strings.Cut(args[i], "=")
		if k == "--" {
			v.args = append(v.args, args[i+1:]...)
			break
		}
		if dest := flags[k]; dest != nil || k == "--add-dir" {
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
			if dest == nil {
				v.extra = append(v.extra, s)
			} else {
				*dest = s
			}
			continue
		}
		switch k {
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
	if v.bypass {
		v.mode = "danger-full-access"
		v.approval = "never"
	}
	if v.mode != "danger-full-access" && v.mode != "read-only" && v.mode != "workspace-write" {
		return v, errors.New("invalid sandbox")
	}
	if v.approval != "on-request" && v.approval != "never" {
		return v, errors.New("invalid approval policy")
	}
	return v, nil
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
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	e := run(ctx, os.Args[1:])
	stop()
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
	t := &tools.Tools{Root: root, Mode: v.mode}
	defer t.Sessions.Close()
	for _, extra := range v.extra {
		p, e := directory(extra)
		if e != nil {
			return e
		}
		t.Extra = append(t.Extra, p)
	}
	home, e := os.UserHomeDir()
	if e != nil {
		return e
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
				auth.Key, e = readKey(ask)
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
	cfg, e := agent.ReadConfig(root)
	if e != nil {
		return e
	}
	a := &agent.Agent{Tools: t, Config: cfg, Team: agent.NewTeam(ctx), Thread: agent.NewThread(), Ephemeral: v.ephemeral, Model: auth.Model, Effort: v.effort, Warning: os.Stderr, Client: provider.Client{Provider: auth.Provider, BaseURL: auth.Base, Key: auth.Key}}
	defer a.Team.Close()
	if v.events {
		a.Events = os.Stdout
	}
	switch cmd {
	case "doctor":
		exe, _ := os.Executable()
		rg, err := overlay.Extract(exe, os.Getenv("LOCALAPPDATA"))
		printJSON(agent.Object{"version": version, "workspace": root, "auth": auth.Status(), "embedded_rg": err == nil, "rg_path": rg, "sandbox": t.Mode})
		return nil
	case "skills":
		printJSON(agent.Skills(agent.Project(root)))
		return nil
	case "mcp":
		if len(rest) == 0 {
			return errors.New("mcp add NAME URL | list | remove NAME")
		}
		switch {
		case rest[0] == "list":
			printJSON(cfg.Servers)
			return nil
		case rest[0] == "add" && len(rest) == 3:
			cfg.Servers[rest[1]] = rest[2]
		case rest[0] == "remove" && len(rest) == 2:
			delete(cfg.Servers, rest[1])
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
		id := ""
		if !v.last && len(rest) > 0 {
			id, rest = rest[0], rest[1:]
		}
		a.Thread, e = agent.Load(root, id)
		if e != nil {
			return e
		}
		if cmd == "fork" {
			a.Thread = a.Thread.Fork()
			if e = a.Save(); e != nil {
				return e
			}
			printJSON(agent.Object{"id": a.Thread.ID, "parent": a.Thread.Parent})
			return nil
		}
		if len(rest) == 0 && v.prompt == "" {
			cmd = "repl"
		}
	case "review":
		a.Extra = prompts.Review
		t.Mode = "read-only"
	case "exec", "repl":
	default:
		return errors.New("unknown command, see --help")
	}
	stat, _ := os.Stdin.Stat()
	if cmd == "repl" || stat != nil && stat.Mode()&os.ModeCharDevice != 0 {
		t.Ask = ask
		if v.approval == "on-request" {
			t.Approve = func(q string) bool { s, e := ask(q + " [y/N]"); return e == nil && (s == "y" || s == "yes") }
		}
	}
	if cmd == "repl" {
		return repl(ctx, a, auth, paths[0], ask)
	}
	prompt := strings.TrimSpace(strings.Join(append([]string{v.prompt}, rest...), " "))
	if prompt == "-" || prompt == "" && cmd != "review" {
		b, e := io.ReadAll(input)
		if e != nil {
			return e
		}
		prompt = strings.TrimSpace(string(b))
	}
	if cmd == "review" {
		prompt += "\nReview this workspace:\n" + agent.Review(ctx, t)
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
	answer, e := a.Turn(ctx, prompt)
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
		fmt.Println(answer)
	}
	return nil
}
func repl(ctx context.Context, a *agent.Agent, auth security.Auth, path string, ask func(string) (string, error)) error {
	for {
		line, e := ask("codex>")
		if e == io.EOF {
			return nil
		}
		if e != nil {
			return e
		}
		k, value, _ := strings.Cut(line, " ")
		value = strings.TrimSpace(value)
		switch k {
		case "":
			continue
		case "/exit":
			return nil
		case "/config":
			printJSON(a.Config)
		case "/status":
			auth.Model = a.Model
			printJSON(agent.Object{"auth": auth.Status(), "thread": a.Thread.ID, "sandbox": a.Tools.Mode, "plan": a.Tools.PlanOnly})
		case "/model":
			if value != "" {
				a.Model = value
			}
			fmt.Println(security.Redact(a.Model))
		case "/effort":
			if value != "" {
				a.Effort = value
			}
			fmt.Println(security.Redact(a.Effort))
		case "/plan":
			a.Tools.PlanOnly = !a.Tools.PlanOnly
			fmt.Println("Plan mode", a.Tools.PlanOnly)
		case "/compact":
			if e = a.Compact(); e != nil {
				return e
			}
			fmt.Println("Checkpoint saved")
		case "/diff":
			fmt.Println(agent.Review(ctx, a.Tools))
		case "/usage":
			printJSON(a.Thread.Total())
		case "/agents":
			printJSON(a.Team.List())
		case "/skills":
			printJSON(agent.Skills(agent.Project(a.Tools.Root)))
		case "/login":
			if value == "" {
				value, e = readKey(ask)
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
			answer, e := a.Turn(ctx, line)
			if e != nil {
				fmt.Fprintln(os.Stderr, security.Redact(e.Error()))
			} else if a.Events == nil {
				fmt.Println(answer)
			}
		}
	}
}
func readKey(ask func(string) (string, error)) (string, error) {
	in := syscall.Handle(os.Stdin.Fd())
	var mode uint32
	if syscall.GetConsoleMode(in, &mode) == nil {
		set := syscall.NewLazyDLL("kernel32.dll").NewProc("SetConsoleMode")
		if ok, _, err := set.Call(uintptr(in), uintptr(mode&^4)); ok == 0 {
			return "", err
		}
		defer set.Call(uintptr(in), uintptr(mode))
		defer fmt.Fprintln(os.Stderr)
	}
	return ask("API key:")
}
