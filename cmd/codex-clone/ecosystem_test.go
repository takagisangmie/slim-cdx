package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slim/internal/agent"
	"slim/internal/provider"
	"slim/internal/tools"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestServerLifecycle(t *testing.T) {
	root, bin, _ := standalone(t)
	entered := make(chan struct{})
	var calls atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch calls.Add(1) {
		case 1:
			if !bytes.Contains(body, []byte("inspect")) {
				t.Error("input")
			}
			fmt.Fprint(w, `{"output":[{"type":"function_call","call_id":"deny","name":"write_file","arguments":"{\"path\":\"denied.txt\",\"content\":\"no\"}"}]}`)
		case 2:
			if !bytes.Contains(body, []byte("file writes disabled")) {
				t.Error("sandbox ignored")
			}
			fmt.Fprint(w, `{"output_text":"complete"}`)
		case 3:
			close(entered)
			select {
			case <-r.Context().Done():
			case <-time.After(8 * time.Second):
				t.Error("interrupt did not reach provider")
			}
		default:
			fmt.Fprint(w, `{"output_text":"recovered"}`)
		}
	}))
	defer model.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "app-server", "--sandbox", "read-only", "--base-url", model.URL, "--api-key", "app-unit-key")
	cmd.Dir = root
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if e := cmd.Start(); e != nil {
		t.Fatal(e)
	}
	enc, dec := json.NewEncoder(in), json.NewDecoder(out)
	send := func(id int, method string, p agent.Object) {
		t.Helper()
		if e := enc.Encode(agent.Object{"jsonrpc": "2.0", "id": id, "method": method, "params": p}); e != nil {
			t.Fatal(e)
		}
	}
	read := func() agent.Object {
		t.Helper()
		var result agent.Object
		if e := dec.Decode(&result); e != nil {
			t.Fatal(e)
		}
		if result["jsonrpc"] != "2.0" || strings.Contains(tools.JSON(result), "app-unit-key") {
			t.Fatal(result)
		}
		return result
	}
	request := func(id int, method string, p agent.Object) agent.Object {
		t.Helper()
		send(id, method, p)
		m := read()
		if m["id"] != float64(id) || m["error"] != nil {
			t.Fatal(m)
		}
		v, _ := m["result"].(agent.Object)
		return v
	}
	io.WriteString(in, "{\n")
	if read()["error"] == nil {
		t.Error("malformed frame")
	}
	request(1, "initialize", nil)
	id := tools.Str(request(2, "thread/start", nil), "threadId")
	if id == "" || !strings.Contains(tools.JSON(request(3, "thread/list", nil)), id) {
		t.Fatal(id)
	}
	params := agent.Object{"threadId": id, "idempotencyKey": "inspect-once", "input": []any{agent.Object{"type": "text", "text": "inspect"}}}
	turn := request(4, "turn/start", params)
	started, completed := 0, 0
	for {
		ev := read()
		p := ev["params"].(agent.Object)
		if p["turnId"] != turn["turnId"] || p["threadId"] != id {
			t.Fatal(ev)
		}
		switch ev["method"] {
		case "item/started":
			started++
		case "item/completed":
			completed++
		case "turn/completed":
			if p["answer"] != "complete" {
				t.Fatal(p)
			}
		default:
			t.Fatal(ev)
		}
		if ev["method"] == "turn/completed" {
			break
		}
	}
	if started != completed || started < 3 {
		t.Fatal(started, completed)
	}
	if _, e := os.Stat(filepath.Join(root, "denied.txt")); !os.IsNotExist(e) {
		t.Fatal("write escaped")
	}
	if replay := request(41, "turn/start", params); replay["turnId"] != turn["turnId"] || calls.Load() != 2 {
		t.Fatal("turn replayed", replay)
	}
	turn = request(5, "turn/start", agent.Object{"threadId": id, "prompt": "long"})
	if read()["method"] != "item/started" {
		t.Fatal("missing start")
	}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	request(6, "turn/interrupt", agent.Object{"threadId": id, "turnId": turn["turnId"]})
	if m := read(); m["method"] != "turn/completed" || !strings.Contains(tools.JSON(m), "interrupted") {
		t.Fatal(m)
	}
	request(7, "turn/start", agent.Object{"threadId": id, "input": "again"})
	for {
		m := read()
		if m["method"] == "turn/completed" {
			if !strings.Contains(tools.JSON(m), "recovered") {
				t.Fatal(m)
			}
			break
		}
	}
	request(8, "shutdown", nil)
	in.Close()
	if e := cmd.Wait(); e != nil {
		t.Fatal(e, stderr.String())
	}
}

func TestImageCLIAndTool(t *testing.T) {
	root, _, cli := standalone(t)
	raw := []byte("\x89PNG\r\n\x1a\nprivate-test-image")
	encoded := base64.StdEncoding.EncodeToString(raw)
	if e := os.WriteFile(filepath.Join(root, "cart.png"), raw, 0600); e != nil {
		t.Fatal(e)
	}
	for _, kind := range []string{"responses", "openai", "anthropic"} {
		var n atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			call := n.Add(1)
			if count := strings.Count(string(b), encoded); count != int(call)+1 {
				t.Error(kind, call, count)
			}
			if call == 1 {
				switch kind {
				case "responses":
					fmt.Fprint(w, `{"output":[{"type":"function_call","call_id":"1","name":"view_image","arguments":"{\"path\":\"cart.png\"}"}]}`)
				case "openai":
					fmt.Fprint(w, `{"choices":[{"message":{"tool_calls":[{"id":"1","function":{"name":"view_image","arguments":"{\"path\":\"cart.png\"}"}}]}}]}`)
				case "anthropic":
					fmt.Fprint(w, `{"content":[{"type":"tool_use","id":"1","name":"view_image","input":{"path":"cart.png"}}]}`)
				}
			} else {
				switch kind {
				case "responses":
					fmt.Fprint(w, `{"output_text":"inspected"}`)
				case "openai":
					fmt.Fprint(w, `{"choices":[{"message":{"content":"inspected"}}]}`)
				case "anthropic":
					fmt.Fprint(w, `{"content":[{"type":"text","text":"inspected"}]}`)
				}
			}
		}))
		out := cli("", "exec", "--provider", kind, "--api-key", "test-photo-key", "--base-url", srv.URL, "-i", "cart.png", "--image=cart.png", "--json", "inspect")
		srv.Close()
		if n.Load() != 2 || !strings.Contains(out, "inspected") || strings.Contains(out, encoded) || strings.Contains(out, "\x1b") {
			t.Fatal(kind, out)
		}
	}
	filepath.WalkDir(filepath.Join(root, ".codex-clone"), func(p string, d os.DirEntry, e error) error {
		if e != nil {
			t.Fatal(e)
		}
		if !d.IsDir() {
			b, _ := os.ReadFile(p)
			if bytes.Contains(b, []byte(encoded)) {
				t.Error("image in", p)
			}
		}
		return nil
	})
	var images []provider.Block
	line, e := inlineFiles(&tools.Tools{Root: root}, "see @cart.png", &images)
	if e != nil || len(images) != 1 || strings.Contains(line, encoded) {
		t.Fatal(e, line)
	}
}
func TestSchemaCorrection(t *testing.T) {
	root, bin, cli := standalone(t)
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		n := count.Add(1)
		if n%2 == 0 && !bytes.Contains(b, []byte("Correct only")) {
			t.Error("missing correction")
		}
		if n == 2 {
			fmt.Fprint(w, `{"output_text":"{\"id\":3}"}`)
		} else {
			fmt.Fprint(w, `{"output_text":"{\"id\":\"wrong\"}"}`)
		}
	}))
	defer srv.Close()
	args := []string{"exec", "--base-url", srv.URL, "--api-key", "unit-schema-key", "--json", "--output-schema", `{"type":"object","required":["id"],"properties":{"id":{"type":"integer"}}}`, "test"}
	if out := cli("", args...); count.Load() != 2 || !strings.Contains(out, "schema_retry") || !strings.Contains(out, "turn.completed") {
		t.Fatal(out)
	}
	cmd := exec.CommandContext(t.Context(), bin, append(args, "-o", "failed.json")...)
	cmd.Dir = root
	raw, e := cmd.CombinedOutput()
	if e == nil || count.Load() != 4 || !bytes.Contains(raw, []byte("turn.failed")) || !bytes.Contains(raw, []byte("after one correction")) {
		t.Fatal(string(raw), e)
	}
	if _, e := os.Stat(filepath.Join(root, "failed.json")); !os.IsNotExist(e) {
		t.Fatal(e)
	}
}
func TestMCPAddCommand(t *testing.T) {
	root, _, cli := standalone(t)
	cli("", "mcp", "add", "tiny", "local-helper", "--stdio", "--port", "0")
	if out := cli("", "mcp", "list"); !strings.Contains(out, "local-helper") || !strings.Contains(out, "stdio") {
		t.Fatal(out)
	}
	c, e := agent.ReadLegacy(root)
	if e != nil || len(c.Stdio["tiny"].Args) != 3 {
		t.Fatal(c, e)
	}
	cli("", "mcp", "remove", "tiny")
	if out := cli("", "mcp", "list"); out != "{}" {
		t.Fatal(out)
	}
}
func TestTerminalDiffAndInterrupt(t *testing.T) {
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("NO_COLOR", "1")
	if useColor(true, false) {
		t.Fatal("ignored NO_COLOR")
	}
	os.Unsetenv("NO_COLOR")
	if useColor(false, false) || useColor(true, true) || !useColor(true, false) {
		t.Fatal("tty detection")
	}
	a := &agent.Agent{Tools: &tools.Tools{Root: t.TempDir(), Mode: "workspace-write"}, Thread: agent.NewThread(), Ephemeral: true}
	var diff string
	a.Tools.ShowDiff = func(v string) { diff = v }
	if e := os.WriteFile(filepath.Join(a.Tools.Root, "f"), []byte("old\n"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := a.Tools.Patch("*** Begin Patch\n*** Update File: f\n@@\n-old\n+new\n*** End Patch"); e != nil {
		t.Fatal(e)
	}
	color := renderDiff(diff, true)
	for _, want := range []string{"\x1b[36m@@", "\x1b[31m-old", "\x1b[32m+new"} {
		if !strings.Contains(color, want) {
			t.Fatal(color)
		}
	}
	if strings.Contains(renderDiff(diff, false), "\x1b") {
		t.Fatal("ANSI leak")
	}
	signals := make(chan os.Signal, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	e := interruptible(ctx, signals, a, func(sub context.Context) error {
		signals <- os.Interrupt
		<-sub.Done()
		return sub.Err()
	})
	if e == nil || ctx.Err() != nil {
		t.Fatal(e)
	}
	if e = interruptible(ctx, signals, a, func(sub context.Context) error { return sub.Err() }); e != nil {
		t.Fatal(e)
	}
}
func TestCtrlCStopsShell(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	signals := make(chan os.Signal, 1)
	a := &agent.Agent{Tools: &tools.Tools{Root: t.TempDir(), Mode: "danger-full-access"}, Thread: agent.NewThread(), Ephemeral: true}
	defer a.Tools.Sessions.Close()
	cmd := "sleep 60"
	if runtime.GOOS == "windows" {
		cmd = "Start-Sleep -Seconds 60"
	}
	var id int
	err := interruptible(ctx, signals, a, func(sub context.Context) error {
		var e error
		id, e = a.Tools.Sessions.Start(sub, cmd, a.Tools.Root)
		if e != nil {
			t.Fatal(e)
		}
		signals <- os.Interrupt
		_, e = a.Tools.Poll(sub, id, "", 60000, 100)
		return e
	})
	if err == nil || ctx.Err() != nil {
		t.Fatal("interrupt failed", err)
	}
	if _, e := a.Tools.Poll(ctx, id, "", 0, 10); e == nil {
		t.Fatal("command still registered")
	}
	if result, e := a.Local(ctx, "exec_command", agent.Object{"cmd": "echo resumed", "yield_time_ms": 10000}); e != nil || !strings.Contains(result, "resumed") {
		t.Fatal(result, e)
	}
}
