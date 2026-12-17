package main

import (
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
	"slim/internal/security"
	"slim/internal/tools"
	"strings"
	"sync/atomic"
	"testing"
)

func TestProfileCLI(t *testing.T) {
	root, _, cli := standalone(t)
	put := func(p, body string) {
		if e := tools.Atomic(filepath.Join(root, p), []byte(body)); e != nil {
			t.Fatal(e)
		}
	}
	put(".git/HEAD", "ref: refs/heads/fixture")
	put("profile/.codex/config.toml", `model = "global"
approval_policy = "untrusted"
[profiles.fast]
model="profile"`)
	put(".codex/config.toml", `model = "project"
model_provider = "openai"
sandbox_mode = "read-only"
[profiles.fast]
max_tokens = 12345
[mcp_servers.docs]
url = "http://test"`)
	v := cli("", "doctor", "--profile", "fast", "-c", "max_tokens=15000", "-c", "max_tokens=30000", "-c", "approval_policy=on-failure")
	for _, s := range []string{`"max_tokens":30000`, `"model":"profile"`, `"provider":"openai"`, `"sandbox":"read-only"`, `"approval":"on-failure"`} {
		if !strings.Contains(v, s) {
			t.Fatal(s, v)
		}
	}
	v = cli("", "--profile", "fast", "doctor", "--model", "explicit", "-c", "model=config", "--max-tokens", "9000")
	if !strings.Contains(v, `"model":"explicit"`) || !strings.Contains(v, `"max_tokens":9000`) {
		t.Fatal(v)
	}
	if v = cli("", "mcp", "list", "-c", `mcp_servers.docs.url="http://override"`); !strings.Contains(v, "http://override") {
		t.Fatal(v)
	}
	for _, policy := range []string{"never", "on-failure", "untrusted", "on-request"} {
		for _, mode := range []string{"read-only", "workspace-write", "danger-full-access"} {
			if _, e := parse([]string{"--ask-for-approval", policy, "--sandbox", mode}); e != nil {
				t.Fatal(e)
			}
		}
	}
}
func TestReplParity(t *testing.T) {
	root, _, cli := standalone(t)
	if e := tools.Atomic(filepath.Join(root, "cart.txt"), []byte("reference text")); e != nil {
		t.Fatal(e)
	}
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		switch count.Add(1) {
		case 1:
			if !bytes.Contains(raw, []byte("reference text")) {
				t.Error("missing @file")
			}
			fmt.Fprint(w, `{"output":[{"type":"function_call","call_id":"p","name":"update_plan","arguments":"{\"plan\":[{\"step\":\"look\",\"status\":\"completed\"}],\"explanation\":\"checked\"}"},{"type":"function_call","call_id":"r","name":"read_file","arguments":"{\"path\":\"cart.txt\"}"},{"type":"function_call","call_id":"w","name":"write_file","arguments":"{\"path\":\"cart.txt\",\"content\":\"changed\"}"}]}`)
		case 2:
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok mo\"}\n\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"ckkey\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":8,\"input_tokens_details\":{\"cached_tokens\":6},\"output_tokens\":1}}}\n\n")
		case 3:
			if !bytes.Contains(raw, []byte("[P1]")) || !bytes.Contains(raw, []byte("reference text")) || bytes.Contains(raw, []byte("replace this")) {
				t.Error("review or rewind failed")
			}
			fmt.Fprint(w, `{"output_text":"reviewed"}`)
		default:
			t.Error("unexpected model call")
		}
	}))
	defer srv.Close()
	t.Setenv("OPENAI_BASE_URL", srv.URL)
	t.Setenv("OPENAI_API_KEY", "mockkey")
	out := cli("/model demo\n/approvals never\n/sandbox workspace-write\n/init\n/init\n!echo hello\nreplace this @cart.txt\n/status\n/cost\n/rewind 1\n/review\n/fork\n/clear\n/resume --last\n/mcp\n/skills\n/exit\n", "repl")
	for _, want := range []string{"hello", "already exists", "• read_file(cart.txt)", "• update_plan(checked", "[completed] look", "ok [REDACTED]", `"cache_hit_percent":75`, `"rewound":1`, "reviewed", `"parent":`, `"model":"demo"`} {
		if !strings.Contains(out, want) {
			t.Fatal(want, out)
		}
	}
	if count.Load() != 3 || strings.Contains(out, "mockkey") {
		t.Fatal(out)
	}
	if raw, e := os.ReadFile(filepath.Join(root, "cart.txt")); e != nil || string(raw) != "reference text" {
		t.Fatal(string(raw), e)
	}
}
func TestRewindFilesAndConflict(t *testing.T) {
	root := t.TempDir()
	a := &agent.Agent{Ephemeral: true, Tools: &tools.Tools{Root: root, Mode: "workspace-write"}, Thread: agent.NewThread()}
	if e := tools.Atomic(filepath.Join(root, "one"), []byte("original\n")); e != nil {
		t.Fatal(e)
	}
	var h history
	run := func(input string) error {
		return h.capture(a, func() error {
			a.Thread.Messages = append(a.Thread.Messages, provider.Text("user", input))
			_, e := a.Local(t.Context(), "apply_patch", tools.Object{"patch": "*** Begin Patch\n" + input + "\n*** End Patch"})
			return e
		})
	}
	if e := run("*** Update File: one\n*** Move to: two\n@@\n-original\n+edited\n*** Add File: a\n+temp"); e != nil {
		t.Fatal(e)
	}
	if e := run("*** Delete File: a\n*** Update File: two\n@@\n-edited\n+done"); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(root, "two")
	if e := tools.Atomic(path, []byte("external")); e != nil {
		t.Fatal(e)
	}
	if e := h.rewind(a, "2"); e == nil || len(a.Thread.Messages) != 2 {
		t.Fatal(e)
	}
	if e := tools.Atomic(path, []byte("done\n")); e != nil {
		t.Fatal(e)
	}
	if e := h.rewind(a, "2"); e != nil || len(a.Thread.Messages) != 0 {
		t.Fatal(e)
	}
	if raw, e := os.ReadFile(filepath.Join(root, "one")); e != nil || string(raw) != "original\n" {
		t.Fatal(string(raw), e)
	}
	for _, p := range []string{"two", "a"} {
		if _, e := os.Stat(filepath.Join(root, p)); !os.IsNotExist(e) {
			t.Fatal(e)
		}
	}
	if _, e := inlineFiles(a.Tools, "bad @../test"); e == nil {
		t.Error("reference escaped root")
	}
}
func TestReviewArgsAndRedaction(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	for _, args := range [][]string{{"review", "--base", "main", "--commit", "abc"}, {"review", "--base", "main", "--uncommitted"}, {"review", "--base"}, {"exec", "--commit", "abc"}} {
		if e := run(t.Context(), args); e == nil {
			t.Fatal(args)
		}
	}
	security.Register("unit-streaming-secret-553")
	ready, pending := security.RedactChunk("ok unit-stream")
	if ready != "ok " || pending != "unit-stream" {
		t.Fatal(ready, pending)
	}
	ready, pending = security.RedactChunk(pending + "ing-secret-553!")
	if ready != "[REDACTED]!" || pending != "" {
		t.Fatal(ready, pending)
	}
	a := &agent.Agent{Thread: agent.NewThread(), Ephemeral: true}
	var buf bytes.Buffer
	a.Events = &buf
	if v, e := a.EmptyReview(); e != nil || v != agent.NoChanges {
		t.Fatal(v, e)
	}
	for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if !json.Valid([]byte(l)) {
			t.Fatal(l)
		}
	}
}
