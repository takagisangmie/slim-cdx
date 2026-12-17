package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slim/internal/provider"
	"slim/internal/tools"
	"strings"
	"testing"
)

func TestNativeConfigLayers(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	put(t, filepath.Join(root, ".git", "HEAD"), "ref: refs/heads/main")
	cwd := filepath.Join(root, "src")
	put(t, filepath.Join(cwd, ".codex-clone/config.json"), `{"model":"legacy","context_window":60000,"mcp":{"old":"http://old"}}`)
	put(t, filepath.Join(home, ".codex/config.toml"), `model="global"
model_provider="anthropic"
max_tokens=12_300
[profiles.fast]
model="chosen"
sandbox_mode="read-only"
[exec_policy]
forbidden=[
 ["git","push"], # never override
 "git clean",
]
`)
	put(t, filepath.Join(root, ".codex/config.toml"), `model='local' # winner
project_doc_max_bytes=200
approval_policy="on-failure"
[mcp_servers.search]
url="http://localhost:10/a#x"
[profiles.fast]
approval_policy="untrusted"
[exec_policy]
allow=["git"]
prompt=["git push", "git status"]`)
	put(t, filepath.Join(root, ".codex/rules/local.rules"), `prefix_rule(
 pattern = ["git", ["status", "reset"]],
 decision = "forbidden",
 justification = "local review"
)
prefix_rule(pattern=["go","test"],decision="allow")`)
	c, e := LoadConfig(cwd, home, "", nil)
	if e != nil || c.Model != "local" || c.Window != 60000 || c.MaxTokens != 12300 || c.ModelProvider != "anthropic" || c.DocLimit != 200 || c.Approval != "on-failure" || c.Servers["search"] != "http://localhost:10/a#x" || c.Servers["old"] != "http://old" {
		t.Fatal(c, e)
	}
	c, e = LoadConfig(cwd, home, "fast", nil)
	if e != nil || c.Model != "chosen" || c.Sandbox != "read-only" || c.Approval != "untrusted" {
		t.Fatal(c, e)
	}
	c, e = LoadConfig(cwd, home, "fast", []string{`model="first"`, "model=last", "mcp_servers.search.url=http://custom", `exec_policy.prompt=["go test"]`})
	if e != nil || c.Model != "last" || c.Servers["search"] != "http://custom" {
		t.Fatal(c, e)
	}
	for line, want := range map[string]string{"git push origin": "forbidden", "git status -s": "forbidden", "git reset": "forbidden", "git clean -f": "forbidden", "git diff": "allow", "go test ./...": "prompt", "echo harmless; git push": "forbidden"} {
		if got, matched, e := c.CommandDecision(line); e != nil || !matched || got != want {
			t.Errorf("%s: %s %v", line, got, e)
		}
	}
	for _, bad := range []string{"max_tokens=-1", "project_doc_max_bytes=bad", `exec_policy.deny=["git"]`, "missing"} {
		if _, e := LoadConfig(cwd, home, "", []string{bad}); e == nil {
			t.Fatal(bad)
		}
	}
	if _, e = LoadConfig(cwd, home, "nope", nil); e == nil {
		t.Fatal("missing profile")
	}
}
func TestInstructionSnapshot(t *testing.T) {
	root := t.TempDir()
	cwd := filepath.Join(root, "src", "x")
	put(t, filepath.Join(root, ".git/HEAD"), "ref: refs/heads/demo\n")
	put(t, filepath.Join(root, "AGENTS.override.md"), "root")
	put(t, filepath.Join(root, "AGENTS.md"), "wrong")
	put(t, filepath.Join(root, "src/AGENTS.md"), "middle")
	put(t, filepath.Join(cwd, "AGENTS.override.md"), "leaf")
	put(t, filepath.Join(cwd, "AGENTS.md"), "shadowed")
	a := &Agent{Tools: &tools.Tools{Root: cwd}, Thread: NewThread()}
	first := a.system()
	for _, s := range []string{"root\nmiddle\nleaf", "Git branch: demo", "cwd: " + cwd, "Shell: ", "OS: "} {
		if !strings.Contains(first, s) {
			t.Fatal(s, first)
		}
	}
	put(t, filepath.Join(root, ".git/HEAD"), "ref: refs/heads/changed")
	put(t, filepath.Join(cwd, "AGENTS.override.md"), "edited")
	if a.system() != first {
		t.Fatal("header drifted")
	}
	if v, cut := Instructions(root, cwd, 8); !cut || len(v) > 8 || !strings.HasSuffix(v, "edited") {
		t.Fatal(v, cut)
	}
	if v, _ := Instructions(root, filepath.Dir(root), 0); v != "" {
		t.Fatal("outside root")
	}
	out := filepath.Join(t.TempDir(), "outside")
	put(t, out, "outside")
	if e := os.Symlink(out, filepath.Join(root, "src", "AGENTS.override.md")); e == nil {
		if v, _ := Instructions(root, cwd, 0); strings.Contains(v, "outside") {
			t.Fatal(v)
		}
	}
}
func TestFirstRequestBounds(t *testing.T) {
	a := tester(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") })
	for _, n := range []int{0, -1, 1, 2} {
		a.Tools.AllowFetch = n != 0
		a.remote = map[string]*remote{}
		a.remoteSpecs = nil
		for i := 0; i < n; i++ {
			a.remoteSpecs = append(a.remoteSpecs, tools.Spec("demo", strings.Repeat("x", 5000), "a"))
		}
		specs, e := a.specifications(t.Context())
		if e != nil || len(specs) > 18 {
			t.Fatal(len(specs), e)
		}
		for _, kind := range []string{"responses", "openai", "anthropic"} {
			wire := tools.JSON(provider.Payload(kind, provider.Request{Tools: specs})["tools"])
			t.Log(kind, len(specs), len(wire))
			if len(wire) > 4800 {
				t.Error("tool budget exceeded")
			}
		}
	}
}
func TestPolicyMatrix(t *testing.T) {
	a := tester(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") })
	prompts := 0
	a.Tools.Approve = func(string) bool { prompts++; return true }
	for _, mode := range []string{"workspace-write", "read-only", "danger-full-access"} {
		a.Tools.Mode = mode
		for _, policy := range []string{"untrusted", "on-failure", "on-request", "never"} {
			a.Approval = policy
			for _, rule := range []string{"allow", "prompt", "forbidden"} {
				prompts = 0
				a.Config.Prefixes = []Prefix{{[]string{"echo"}, rule}}
				_, e := a.authorize("exec_command", Object{"cmd": "echo ok"})
				denied := rule == "forbidden" || rule == "prompt" && policy == "never"
				if (e != nil) != denied || (prompts == 1) != (rule == "prompt" && policy != "never") {
					t.Fatal(mode, policy, rule, prompts, e)
				}
			}
		}
	}
	a.Approval = "untrusted"
	a.Config.Prefixes = nil
	prompts = 0
	if _, e := a.authorize("exec_command", Object{"cmd": "go test ./..."}); e != nil || prompts != 1 {
		t.Fatal(prompts, e)
	}
	a.Approval = "never"
	a.Tools.Mode = "workspace-write"
	if _, e := a.Local(t.Context(), "exec_command", Object{"cmd": "go test ./..."}); e == nil {
		t.Fatal("shell escaped")
	}
}
func TestTurnEventsAndPlan(t *testing.T) {
	count := 0
	a := tester(t, func(w http.ResponseWriter, r *http.Request) {
		count++
		if count == 1 {
			fmt.Fprint(w, `{"output":[{"type":"function_call","call_id":"p","name":"update_plan","arguments":"{\"explanation\":\"inspect\",\"plan\":[{\"step\":\"scan\",\"status\":\"in_progress\"}]}"}],"usage":{"input_tokens":10,"input_tokens_details":{"cached_tokens":6},"output_tokens":5}}`)
		} else {
			fmt.Fprint(w, `{"output_text":"ok","usage":{"input_tokens":20,"input_tokens_details":{"cached_tokens":9},"output_tokens":2}}`)
		}
	})
	var out bytes.Buffer
	a.Events = &out
	if _, e := a.Turn(t.Context(), "inspect"); e != nil {
		t.Fatal(e)
	}
	events := map[string]int{}
	started := map[string]bool{}
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var ev Object
		if json.Unmarshal([]byte(l), &ev) != nil {
			t.Fatal(l)
		}
		name := tools.Str(ev, "type")
		events[name]++
		id := tools.Str(ev, "item_id")
		switch name {
		case "item.started":
			started[id] = true
		case "item.completed":
			if !started[id] {
				t.Fatal("orphaned event", l)
			}
			delete(started, id)
		case "plan.updated":
			if ev["explanation"] != "inspect" || !strings.Contains(l, "in_progress") {
				t.Fatal(l)
			}
		case "turn.completed":
			u := ev["usage"].(Object)
			if u["input_tokens"] != float64(30) || u["cached_input_tokens"] != float64(15) || u["output_tokens"] != float64(7) {
				t.Fatal(l)
			}
		}
	}
	for _, k := range []string{"thread.started", "turn.started", "item.started", "item.completed", "plan.updated", "turn.completed"} {
		if events[k] == 0 {
			t.Fatal(events)
		}
	}
	if len(started) != 0 {
		t.Fatal(started)
	}
}
