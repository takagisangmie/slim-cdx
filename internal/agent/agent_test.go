package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slim/internal/provider"
	"slim/internal/security"
	"slim/internal/tools"
	"strings"
	"sync/atomic"
	"testing"
)

func put(t *testing.T, path, data string) {
	t.Helper()
	if e := tools.Atomic(path, []byte(data)); e != nil {
		t.Fatal(e)
	}
}
func TestInstructions(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "sub")
	put(t, filepath.Join(d, "AGENTS.md"), "first")
	put(t, filepath.Join(p, "AGENTS.md"), "wrong")
	put(t, filepath.Join(p, "AGENTS.override.md"), "last")
	v, cut := Instructions(d, p, 0)
	if cut || v != "first\nlast" {
		t.Fatal(v, cut)
	}
	put(t, filepath.Join(p, "AGENTS.override.md"), strings.Repeat("a", 40000))
	v, cut = Instructions(d, p, 0)
	if !cut || len(v) != 32768 {
		t.Fatal(len(v), cut)
	}
}
func TestWatermarks(t *testing.T) {
	auto, full := Windows(272000)
	if auto != 244800 || full != 258400 {
		t.Fatal(auto, full)
	}
}
func TestThreadForkUsage(t *testing.T) {
	root := t.TempDir()
	v := NewThread()
	v.Messages = []Message{provider.Text("user", "example")}
	v.Usage["id"] = provider.Usage{Input: 15}
	if e := v.Save(root); e != nil {
		t.Fatal(e)
	}
	child := v.Fork()
	child.Usage["id"] = provider.Usage{Input: 15}
	child.Usage["new"] = provider.Usage{Input: 2}
	child.Compact()
	if e := child.Save(root); e != nil {
		t.Fatal(e)
	}
	loaded, e := Load(root, child.ID)
	if e != nil || loaded.Parent != v.ID || loaded.Total().Input != 17 || v.Total().Input != 15 || loaded.Checkpoint == "" {
		t.Fatal(loaded, e)
	}
	if list, e := Threads(root); e != nil || len(list) != 2 {
		t.Fatal(list, e)
	}
	if _, e = Load(root, "../../x"); e == nil {
		t.Fatal("invalid id")
	}
}
func TestSkills(t *testing.T) {
	d := t.TempDir()
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	t.Setenv("CODEX_SKILLS_DIR", "")
	for k, p := range map[string]string{"x": filepath.Join(d, ".agents", "skills"), "y": filepath.Join(d, ".codex", "skills"), "z": filepath.Join(home, ".agents", "skills")} {
		put(t, filepath.Join(p, k, "SKILL.md"), "---\nname: "+k+"\ndescription: short\n---\nbody not in catalog")
	}
	if s := Skills(d); len(s) != 3 || s[0].Description != "short" {
		t.Fatal(s)
	}
	t.Setenv("CODEX_SKILLS_DIR", filepath.Join(d, ".codex", "skills"))
	if s := Skills(d); len(s) != 1 || s[0].Name != "y" {
		t.Fatal(s)
	}
}
func tester(t *testing.T, f http.HandlerFunc) *Agent {
	t.Helper()
	s := httptest.NewServer(f)
	t.Cleanup(s.Close)
	root := t.TempDir()
	t.Setenv("CODEX_SKILLS_DIR", filepath.Join(root, "skills"))
	a := &Agent{ID: "root", Thread: NewThread(), Tools: &tools.Tools{Root: root, Mode: "workspace-write"}, Client: provider.Client{Provider: "responses", BaseURL: s.URL, Key: "mock"}, Model: "mock", Team: NewTeam(t.Context())}
	t.Cleanup(a.Tools.Sessions.Close)
	t.Cleanup(a.Team.Close)
	return a
}
func TestLoopAndRedaction(t *testing.T) {
	const secret = "demo-private-key-555"
	security.Register(secret)
	var count atomic.Int32
	a := tester(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if !bytes.Contains(b, []byte("history")) {
			t.Error("checkpoint missing")
		}
		if count.Add(1) == 1 {
			fmt.Fprint(w, `{"output":[{"type":"function_call","name":"read_file","call_id":"read1","arguments":"{\"path\":\"a\"}"}]}`)
			return
		}
		if !bytes.Contains(b, []byte("content from disk")) {
			t.Error("missing read result")
		}
		fmt.Fprintf(w, `{"output_text":"done %s"}`, secret)
	})
	put(t, filepath.Join(a.Tools.Root, "a"), "content from disk")
	a.Thread.Messages = []Message{provider.Text("user", "history")}
	a.Thread.Context = 244800
	var events bytes.Buffer
	a.Events = &events
	answer, e := a.Turn(t.Context(), "show "+secret)
	if e != nil || answer != "done [REDACTED]" {
		t.Fatal(answer, e)
	}
	if !strings.Contains(events.String(), "thread.compacted") || strings.Contains(events.String(), secret) {
		t.Fatal("events")
	}
	for _, file := range []string{"events.jsonl", "snapshot.json"} {
		p, _ := ThreadPath(a.Tools.Root, a.Thread.ID, file)
		b, e := os.ReadFile(p)
		if e != nil || bytes.Contains(b, []byte(secret)) {
			t.Fatal(file, e)
		}
	}
}
func TestTeam(t *testing.T) {
	a := tester(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"output_text":"child done"}`) })
	put(t, filepath.Join(a.Tools.Root, "a"), "test")
	for _, role := range []string{"default", "explorer", "worker", "awaiter"} {
		t.Run(role, func(t *testing.T) {
			msg, e := a.spawn(Object{"role": role, "message": "test", "fork_turns": "all", "worktree": role == "worker"})
			if e != nil {
				t.Fatal(e)
			}
			var info Object
			json.Unmarshal([]byte(msg), &info)
			if role == "worker" {
				dest := tools.Str(info, "worktree")
				if dest == a.Tools.Root {
					t.Fatal("shared")
				}
				if _, e := os.Stat(filepath.Join(dest, "a")); e != nil {
					t.Fatal(e)
				}
			}
			info["timeout_ms"] = 5000
			for _, op := range []string{"wait_agent", "send_message", "wait_agent", "close_agent"} {
				info["message"] = "follow up"
				out, e := a.collaborate(t.Context(), op, info)
				if e != nil || op == "wait_agent" && !strings.Contains(out, "child done") {
					t.Fatal(op, out, e)
				}
			}
		})
	}
	if len(a.Team.List()) != 4 {
		t.Fatal("list")
	}
}
func TestHooksAndMCP(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data Object
		json.NewDecoder(r.Body).Decode(&data)
		if data["event"] != nil {
			calls.Add(1)
			fmt.Fprint(w, "{}")
			return
		}
		switch data["method"] {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "m")
			fmt.Fprint(w, `{"result":{}}`)
		case "notifications/initialized":
			w.WriteHeader(202)
		case "tools/list":
			fmt.Fprint(w, `{"result":{"tools":[{"name":"lookup","inputSchema":{"type":"object"}}]}}`)
		case "tools/call":
			if r.Header.Get("Mcp-Session-Id") != "m" {
				t.Error("session")
			}
			fmt.Fprint(w, `{"result":{"content":[{"type":"text","text":"found"}]}}`)
		default:
			t.Error(data)
		}
	}))
	defer srv.Close()
	a := tester(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if bytes.Contains(b, []byte("found")) {
			fmt.Fprint(w, `{"output_text":"ok"}`)
		} else {
			fmt.Fprint(w, `{"output":[{"type":"function_call","call_id":"1","name":"mcp__demo__lookup","arguments":"{}"}]}`)
		}
	})
	a.Config.Servers = map[string]string{"demo": srv.URL}
	a.Config.Hooks = map[string][]Hook{}
	for _, name := range []string{"UserPromptSubmit", "PreToolUse", "PostToolUse", "Stop"} {
		a.Config.Hooks[name] = []Hook{{URL: srv.URL}}
	}
	if out, e := a.Turn(t.Context(), "search"); e != nil || out != "ok" || calls.Load() != 4 {
		t.Fatal(out, e, calls.Load())
	}
}
func TestCommandHook(t *testing.T) {
	a := tester(t, func(w http.ResponseWriter, r *http.Request) {})
	a.Tools.Mode = "danger-full-access"
	command := `$v=[Console]::In.ReadToEnd() | ConvertFrom-Json; if ($v.event -eq 'Stop') { [Console]::WriteLine('{"decision":"block","reason":"hook test"}') }`
	if runtime.GOOS != "windows" {
		command = `IFS= read -r payload; case "$payload" in *'"event":"Stop"'*) printf '%s\n' '{"decision":"block","reason":"hook test"}';; esac`
	}
	a.Config.Hooks = map[string][]Hook{"Stop": {{Command: command}}}
	if e := a.hook(t.Context(), "Stop", Object{}); e == nil || !strings.Contains(e.Error(), "hook test") {
		t.Fatal(e)
	}
}
func TestCurrentTurnHandoff(t *testing.T) {
	v := NewThread()
	v.Messages = []Message{provider.Text("user", "goal"), {Role: "assistant", Content: []provider.Block{{Type: "tool_use", ID: "a"}}}, {Role: "user", Content: []provider.Block{{Type: "tool_result", ToolUseID: "a", Content: "previous"}}}, {Role: "assistant", Content: []provider.Block{{Type: "tool_use", ID: "b"}}}, {Role: "user", Content: []provider.Block{{Type: "tool_result", ToolUseID: "b", Content: "latest"}}}}
	v.Compact()
	if !strings.Contains(v.Checkpoint, "previous") || len(v.Messages) != 3 || v.Messages[0].Plain() != "goal" || v.Messages[2].Content[0].ToolUseID != "b" {
		t.Fatal(v)
	}
}
func TestRulesApplied(t *testing.T) {
	a := tester(t, func(w http.ResponseWriter, r *http.Request) {})
	a.Config.Managed = map[string][]string{"list_directory": {"forbidden"}}
	a.Config.Rules = map[string][]string{"*": {"allow"}}
	if _, e := a.call(t.Context(), provider.Block{Name: "list_directory"}); e == nil {
		t.Fatal("denied rule ignored")
	}
	a.Config.Managed = map[string][]string{"*": {"prompt-user"}}
	if _, e := a.call(t.Context(), provider.Block{Name: "list_directory"}); e == nil {
		t.Fatal("approval not enforced")
	}
	a.Tools.Approve = func(string) bool { return true }
	if _, e := a.call(t.Context(), provider.Block{Name: "list_directory"}); e != nil {
		t.Fatal(e)
	}
}
