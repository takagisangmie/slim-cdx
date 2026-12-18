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
	"sync/atomic"
	"testing"
)

func TestTieredApprovals(t *testing.T) {
	a := tester(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") })
	a.Approval = "on-request"
	a.Config.Prefixes = []Prefix{{[]string{"echo"}, "prompt"}, {[]string{"echo", "blocked"}, "forbidden"}}
	answers := []string{"s", "n external change", "e", "echo blocked", "e echo replacement", "y", "n expired"}
	a.Tools.Ask = func(q string) (string, error) {
		if len(answers) == 0 {
			t.Fatal("extra prompt", q)
		}
		if !strings.Contains(q, "Replacement") && (!strings.Contains(q, "[s] session") || !strings.Contains(q, a.Tools.Root)) {
			t.Fatal(q)
		}
		reply := answers[0]
		answers = answers[1:]
		return reply, nil
	}
	run := func(cmd string) (string, error) { return a.Local(t.Context(), "exec_command", Object{"cmd": cmd}) }
	for i := 0; i < 2; i++ {
		if _, e := run("echo ok"); e != nil {
			t.Fatal(e)
		}
	}
	if _, e := run("echo different"); e == nil || !strings.Contains(e.Error(), "external change") {
		t.Fatal(e)
	}
	if _, e := run("echo edited"); e == nil || !strings.Contains(e.Error(), "forbidden") {
		t.Fatal(e)
	}
	if out, e := run("echo again"); e != nil || !strings.Contains(out, "replacement") {
		t.Fatal(out, e)
	}
	a.ResetApprovals()
	if _, e := run("echo ok"); e == nil || !strings.Contains(e.Error(), "expired") {
		t.Fatal(e)
	}
	if len(answers) != 0 {
		t.Fatal(answers)
	}
}
func TestRepeatBreaker(t *testing.T) {
	var count atomic.Int32
	a := tester(t, func(w http.ResponseWriter, r *http.Request) {
		n := count.Add(1)
		args := `{\"path\":\"missing\",\"limit\":1}`
		if n%2 == 0 {
			args = `{\"limit\":1,\"path\":\"missing\"}`
		}
		fmt.Fprintf(w, `{"output":[{"type":"function_call","name":"read_file","call_id":"call%d","arguments":"%s"}]}`, n, args)
	})
	var stream bytes.Buffer
	a.Events = &stream
	if _, e := a.Turn(t.Context(), "try"); e == nil || !strings.Contains(e.Error(), "repeated_tool_call") || count.Load() != 13 {
		t.Fatal(e, count.Load())
	}
	for _, n := range []int{3, 5, 8, 12, 13} {
		if !strings.Contains(stream.String(), fmt.Sprintf(`"count":%d,`, n)) {
			t.Fatal(n)
		}
	}
	var rep repetition
	for i := 0; i < 20; i++ {
		if msg, stop := rep.observe(provider.Block{Name: "write_stdin", Input: Object{"session_id": 5}}); msg != "" || stop {
			t.Fatal(msg)
		}
	}
}
func TestFocusAndEmptyPanels(t *testing.T) {
	th := NewThread()
	th.Messages = []Message{provider.Text("user", "FOCUS-9 preserve this old decision")}
	for range 30 {
		th.Messages = append(th.Messages, provider.Text("assistant", strings.Repeat("z", 1000)))
	}
	th.Compact("FOCUS-9")
	if !strings.HasPrefix(th.Checkpoint, "Focus: FOCUS-9") || !strings.Contains(th.Checkpoint, "old decision") {
		t.Fatal("focus lost")
	}
	t.Setenv("CODEX_SKILLS_DIR", t.TempDir())
	g := NewTeam(t.Context())
	defer g.Close()
	if tools.JSON(g.List()) != "[]" || tools.JSON(Skills(t.TempDir())) != "[]" {
		t.Fatal("null panel")
	}
}
func TestResourceProcess(t *testing.T) {
	if os.Getenv("SLIM_RESOURCE_HELPER") != "yes" {
		return
	}
	dec := json.NewDecoder(os.Stdin)
	enc := json.NewEncoder(os.Stdout)
	for {
		var req Object
		if dec.Decode(&req) != nil {
			os.Exit(0)
		}
		result := Object{}
		switch req["method"] {
		case "initialize":
			result["capabilities"] = Object{"resources": Object{}, "tools": Object{}}
		case "notifications/initialized":
			continue
		case "tools/list":
			name := "first"
			if _, e := os.Stat("performed"); e == nil {
				name = "second"
			}
			result["tools"] = []Object{{"name": name, "inputSchema": Object{"type": "object"}}}
		case "tools/call":
			f, e := os.OpenFile("performed", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
			if e != nil {
				os.Exit(17)
			}
			f.WriteString("x")
			f.Close()
			os.Exit(0)
		case "resources/list":
			result["resources"] = []Object{{"uri": "test://note", "name": "note"}}
		case "resources/read":
			if req["params"].(Object)["uri"] != "test://note" {
				os.Exit(12)
			}
			result["contents"] = []Object{{"uri": "test://note", "text": "resource payload"}}
		default:
			os.Exit(20)
		}
		enc.Encode(Object{"jsonrpc": "2.0", "id": req["id"], "result": result})
	}
}
func TestStdioRecoverResources(t *testing.T) {
	exe, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	a := tester(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") })
	defer a.CloseMCP()
	a.Tools.Mode = "danger-full-access"
	a.Config.Stdio = map[string]StdioConfig{"demo": {Command: exe, Args: []string{"-test.run=^TestResourceProcess$"}, Env: map[string]string{"SLIM_RESOURCE_HELPER": "yes"}}}
	specs, e := a.specifications(t.Context())
	if e != nil || !strings.Contains(tools.JSON(specs), "resources/read") {
		t.Fatal(e)
	}
	for range 2 {
		_, e = a.Local(t.Context(), "mcp_call", Object{"name": "mcp__demo__first", "arguments": Object{}})
		if e == nil || !strings.Contains(e.Error(), "offline") {
			t.Fatal(e)
		}
	}
	if !strings.Contains(tools.JSON(a.MCPStatus()), "offline") {
		t.Fatal("missing offline state")
	}
	if _, e = a.specifications(t.Context()); e != nil || a.remote["mcp__demo__second"] == nil || a.remote["mcp__demo__first"] != nil {
		t.Fatal(a.remote, e)
	}
	if b, e := os.ReadFile(filepath.Join(a.Tools.Root, "performed")); e != nil || string(b) != "x" {
		t.Fatal("side effect replayed", e, string(b))
	}
	for uri, want := range map[string]string{"": "test://note", "test://note": "resource payload"} {
		if v, e := a.Resources(t.Context(), "demo", uri); e != nil || !strings.Contains(v, want) {
			t.Fatal(v, e)
		}
	}
}
