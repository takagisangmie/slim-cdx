package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slim/internal/agent"
	"slim/internal/provider"
	"slim/internal/tools"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
)

func TestBracketedPaste(t *testing.T) {
	for _, sep := range []string{"\r", "\n", "\r\n"} {
		r := bufio.NewReader(iotest.OneByteReader(strings.NewReader("prefix \x1b[200~first" + sep + "second\tthree\x1b[201~!\rnext\r")))
		got, e := readPrompt(r, io.Discard, nil)
		if e != nil || got != "prefix first\nsecond\tthree!" {
			t.Fatalf("%q %v", got, e)
		}
		if got, e = readPrompt(r, io.Discard, nil); got != "next" || e != nil {
			t.Fatal(got, e)
		}
	}
	if _, e := readPrompt(bufio.NewReader(strings.NewReader("\x1b[200~bad\r")), io.Discard, nil); e == nil {
		t.Fatal("partial paste accepted")
	}
}
func TestQuotedReferencesAndTab(t *testing.T) {
	x := &tools.Tools{Root: t.TempDir()}
	for path, data := range map[string]string{"中文 文件.txt": "hello", "a b.png": "\x89PNG\r\n\x1a\npayload", "more words.txt": "more"} {
		if e := tools.Atomic(filepath.Join(x.Root, path), []byte(data)); e != nil {
			t.Fatal(e)
		}
	}
	var images []provider.Block
	text, e := inlineFiles(x, `see @"中文 文件.txt"，@"a b.png"! @'more words.txt' @“中文 文件.txt”`, &images)
	if e != nil || len(images) != 1 || strings.Count(text, "hello") != 1 || !strings.Contains(text, "\nmore") {
		t.Fatal(text, e, len(images))
	}
	refs, e := references(`@"c:\test\file\" here.txt" @dir\ name.txt, email@invalid`)
	if e != nil || len(refs) != 2 || refs[0] != `c:\test\file" here.txt` || refs[1] != "dir name.txt" {
		t.Fatal(refs, e)
	}
	if _, e = references(`@"unfinished`); e == nil {
		t.Fatal("unterminated reference")
	}
	for in, want := range map[string]string{"/mod": "/model", "see @中": `see @"中文 文件.txt"`, "@a": `@"a b.png"`} {
		if got := complete(x, in); got != want {
			t.Fatal(in, got)
		}
	}
}
func TestPlanResumeAndLocalCommands(t *testing.T) {
	root, _, cli := standalone(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if calls.Add(1) == 1 {
			if !bytes.Contains(b, []byte("Plan mode")) {
				t.Error("plan not in system")
			}
			fmt.Fprint(w, `{"output":[{"type":"function_call","call_id":"fail","name":"write_file","arguments":"{\"path\":\"bad\",\"content\":\"no\"}"}]}`)
		} else {
			fmt.Fprint(w, `{"output_text":"ok"}`)
		}
	}))
	defer srv.Close()
	t.Setenv("OPENAI_BASE_URL", srv.URL)
	t.Setenv("OPENAI_API_KEY", "local-fake-5481")
	out := cli("/help\n/hsitory\n/branches\n/skills\n/agents\n/rewind\n/plan\n/exit\n", "repl")
	for _, want := range []string{"/history", "Try /history", "No checkpoints", "Plan mode true", "[]"} {
		if !strings.Contains(out, want) {
			t.Fatal(want, out)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("local command leaked to model")
	}
	th, e := agent.Load(root, "")
	if e != nil || !th.PlanOnly {
		t.Fatal(th, e)
	}
	out = cli("/status\n/init\n/exit\n", "--continue")
	if !strings.Contains(out, "plan_only=true") || !strings.Contains(out, `"plan":true`) {
		t.Fatal(out)
	}
	out = cli("", "exec", "--continue", "--dangerously-bypass-approvals-and-sandbox", "edit")
	if !strings.Contains(out, "plan_only=true") || calls.Load() != 2 {
		t.Fatal(out)
	}
	out = cli("", "fork", th.ID)
	if !strings.Contains(out, `"plan_only":true`) {
		t.Fatal(out)
	}
	for _, name := range []string{"bad", "AGENTS.md"} {
		if _, e := os.Stat(filepath.Join(root, name)); !os.IsNotExist(e) {
			t.Fatal(name, e)
		}
	}
	out = cli("/plan\n/init\n/exit\n", "resume", "--last")
	if !strings.Contains(out, "Plan mode false") {
		t.Fatal(out)
	}
	if _, e = os.Stat(filepath.Join(root, "AGENTS.md")); e != nil {
		t.Fatal(e)
	}
	out = cli("/rewind\n/rewind\n/history\n/export log.md\n/branches\n/exit\n", "resume", "--last")
	if !strings.Contains(out, `"rewound":1`) || !strings.Contains(out, "No checkpoints") {
		t.Fatal(out)
	}
	if _, e = os.Stat(filepath.Join(root, "AGENTS.md")); !os.IsNotExist(e) {
		t.Fatal("file not rewound")
	}
	if b, e := os.ReadFile(filepath.Join(root, "log.md")); e != nil || !bytes.Contains(b, []byte("edit")) {
		t.Fatal(string(b), e)
	}
}
func TestServerResumeForkAndKeys(t *testing.T) {
	root := t.TempDir()
	base := &agent.Agent{Tools: &tools.Tools{Root: root, Mode: "workspace-write"}, Model: "local", Approval: "never"}
	request := func(lines ...string) []agent.Object {
		t.Helper()
		var out bytes.Buffer
		in := `{"jsonrpc":"2.0","method":"initialize","id":0}` + "\n" + strings.Join(lines, "\n")
		if e := serve(t.Context(), strings.NewReader(in), &out, base); e != nil {
			t.Fatal(e)
		}
		var rows []agent.Object
		for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
			var r agent.Object
			if e := json.Unmarshal([]byte(line), &r); e != nil {
				t.Fatal(e)
			}
			rows = append(rows, r)
		}
		return rows
	}
	start := `{"jsonrpc":"2.0","method":"thread/start","id":1,"params":{"idempotencyKey":"key"}}`
	results := request(start, start, strings.Replace(start, `"key"`, `"key","model":"other"`, 1))
	id := tools.Str(results[1]["result"].(agent.Object), "threadId")
	if id == "" || !strings.Contains(tools.JSON(results[2]), id) || results[3]["error"] == nil {
		t.Fatal(results)
	}
	th, e := agent.Load(root, id)
	if e != nil {
		t.Fatal(e)
	}
	th.PlanOnly = true
	th.Messages = []provider.Message{provider.Text("user", "prior")}
	if e = th.Save(root); e != nil {
		t.Fatal(e)
	}
	resume := fmt.Sprintf(`{"jsonrpc":"2.0","method":"thread/resume","id":2,"params":{"threadId":%q}}`, id)
	fork := strings.Replace(resume, "thread/resume", "thread/fork", 1)
	results = request(resume, fork, `{"jsonrpc":"2.0","method":"model/list","id":4}`)
	for _, method := range methods {
		if !strings.Contains(tools.JSON(results[0]), method) {
			t.Fatal(method)
		}
	}
	if !strings.Contains(tools.JSON(results[1]), `"plan_only":true`) || !strings.Contains(tools.JSON(results[3]), "local") {
		t.Fatal(results)
	}
	child, e := agent.Load(root, tools.Str(results[2]["result"].(agent.Object), "threadId"))
	if e != nil || !child.PlanOnly || child.Parent != id || len(child.Messages) != 1 {
		t.Fatal(child, e)
	}
}
func TestPersistedRewindMessageAndBytes(t *testing.T) {
	root := t.TempDir()
	a := &agent.Agent{Tools: &tools.Tools{Root: root, Mode: "workspace-write"}, Thread: agent.NewThread()}
	p := filepath.Join(root, "doc")
	if e := tools.Atomic(p, []byte("before\r\nlast")); e != nil {
		t.Fatal(e)
	}
	for _, value := range []string{"middle", "after"} {
		if e := tracked(a, func() error {
			a.Thread.Messages = append(a.Thread.Messages, provider.Text("user", value))
			_, e := a.Local(t.Context(), "write_file", agent.Object{"path": "doc", "content": value})
			return e
		}); e != nil {
			t.Fatal(e)
		}
	}
	var h history
	if e := h.load(a); e != nil {
		t.Fatal(e)
	}
	if e := h.rewind(a, "2"); e != nil || len(a.Thread.Messages) != 0 {
		t.Fatal(e, a.Thread.Messages)
	}
	if b, e := os.ReadFile(p); e != nil || string(b) != "before\r\nlast" {
		t.Fatal(string(b), e)
	}
	if e := h.load(a); e != nil || len(h) != 0 {
		t.Fatal(e, len(h))
	}
}
