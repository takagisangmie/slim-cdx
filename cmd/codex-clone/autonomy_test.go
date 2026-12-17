package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slim/internal/agent"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCLIResumeForkAutonomy(t *testing.T) {
	root, _, cli := standalone(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, e := io.ReadAll(r.Body)
		if e != nil {
			t.Error(e)
		}
		var data agent.Object
		if e = json.Unmarshal(body, &data); e != nil {
			t.Error(e)
		}
		n := calls.Add(1)
		switch n {
		case 1, 2:
			if r.URL.Path != "/v1/responses" || data["model"] != "saved-model" || data["reasoning"].(agent.Object)["effort"] != "high" {
				t.Errorf("settings mismatch %s %s", r.URL.Path, body)
			}
			if !strings.Contains(data["instructions"].(string), "initial objective") {
				t.Error("objective not injected")
			}
			if n == 1 {
				last := data["input"].([]any)
				if last[len(last)-1].(agent.Object)["content"] != "resume prompt\n\n<stdin>from pipe</stdin>" {
					t.Error(last)
				}
				fmt.Fprint(w, `{"output_text":"progress\n[GOAL_CONTINUE]","usage":{"input_tokens":700}}`)
			} else {
				fmt.Fprint(w, `{"output_text":"ready\n[GOAL_COMPLETE]","usage":{"input_tokens":150}}`)
			}
		case 3:
			if r.URL.Path != "/v1/chat/completions" || data["model"] != "override" || data["reasoning_effort"] != "low" {
				t.Errorf("explicit override failed: %s", body)
			}
			messages := data["messages"].([]any)
			if messages[len(messages)-1].(agent.Object)["content"] != "fork prompt\n\n<stdin>second pipe</stdin>" {
				t.Error(messages)
			}
			fmt.Fprint(w, `{"choices":[{"message":{"content":"fork complete"}}],"usage":{"prompt_tokens":10}}`)
		default:
			t.Error("unexpected call", n)
		}
	}))
	defer server.Close()
	t.Setenv("OPENAI_BASE_URL", server.URL)
	t.Setenv("OPENAI_API_KEY", "private-example-879")
	t.Setenv("CODEX_SPENDING_LIMIT_USD", "0.001")
	extra := t.TempDir()
	replacement := t.TempDir()
	out := cli("/goal initial objective\n/goal forbidden replacement\n/goal status\n/persistent\n/status\n/exit\n", "--provider", "responses", "--model", "saved-model", "--effort", "high", "--sandbox", "read-only", "--ask-for-approval", "never", "--add-dir", extra)
	if !strings.Contains(out, "finish the active goal") || !strings.Contains(out, `"persistent":true`) || !strings.Contains(out, `"limit_usd":0.001`) {
		t.Fatal(out)
	}
	thread, e := agent.Load(root, "")
	if e != nil {
		t.Fatal(e)
	}
	if thread.Goal.Objective != "initial objective" || thread.Goal.Status != "active" || !thread.Persistent {
		t.Fatal(thread)
	}
	t.Setenv("CODEX_PROVIDER", "anthropic")
	t.Setenv("OPENAI_MODEL", "wrong")
	out = cli("from pipe\n", "exec", "resume", "--last", "--json", "resume prompt")
	if calls.Load() != 2 || strings.Count(out, `"type":"warning"`) != 2 || !strings.Contains(out, `"threshold_percent":85`) || !strings.Contains(out, `"answer":"ready"`) {
		t.Fatal(out)
	}
	for _, line := range strings.Split(out, "\n") {
		if !json.Valid([]byte(line)) {
			t.Fatal(line)
		}
	}
	verify := func(th *agent.Thread, model, protocol, effort, mode, approval, path string) {
		t.Helper()
		dir, err := directory(path)
		if err != nil {
			t.Fatal(err)
		}
		if th.Model != model || th.Provider != protocol || th.Effort != effort || th.Sandbox != mode || th.Approval != approval || len(th.AddDirs) != 1 || th.AddDirs[0] != dir {
			t.Fatal(th.Settings)
		}
	}
	parent, err := agent.Load(root, thread.ID)
	if err != nil {
		t.Fatal(err)
	}
	verify(parent, "saved-model", "responses", "high", "read-only", "never", extra)
	if parent.Goal.Status != "completed" {
		t.Fatal(parent.Goal)
	}
	out = cli("/status\n/goal clear\n/goal status\n/persistent\n/exit\n", "resume", thread.ID)
	if !strings.Contains(out, `"percent":85`) || !strings.Contains(out, `"objective":""`) || !strings.Contains(out, `"persistent":false`) {
		t.Fatal(out)
	}
	var branch struct{ ID string }
	if e = json.Unmarshal([]byte(cli("", "fork", thread.ID)), &branch); e != nil {
		t.Fatal(e)
	}
	copy, e := agent.Load(root, branch.ID)
	if e != nil {
		t.Fatal(e)
	}
	verify(copy, "saved-model", "responses", "high", "read-only", "never", extra)
	out = cli("second pipe", "exec", "fork", thread.ID, "-p", "fork prompt", "--provider", "openai", "--model", "override", "--effort", "low", "--sandbox", "workspace-write", "--ask-for-approval", "on-request", "--add-dir", replacement)
	if out != "fork complete" {
		t.Fatal(out)
	}
	all, err := agent.Threads(root)
	if err != nil || len(all) != 3 {
		t.Fatal(all, err)
	}
	for _, th := range all {
		if th.ID != thread.ID && th.ID != branch.ID {
			verify(th, "override", "openai", "low", "workspace-write", "on-request", replacement)
			if th.Parent != thread.ID {
				t.Fatal(th.Parent)
			}
		}
		p := filepath.Join(root, ".codex-clone", "threads", th.ID, "snapshot.json")
		raw, e := os.ReadFile(p)
		if e != nil || strings.Contains(string(raw), "private-example-879") {
			t.Fatal("snapshot", e)
		}
	}
}

func TestCLIGoalOnlyAndTurnCap(t *testing.T) {
	_, _, cli := standalone(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"output_text":"next\n[GOAL_CONTINUE]"}`)
	}))
	defer srv.Close()
	t.Setenv("OPENAI_BASE_URL", srv.URL)
	out := cli("", "exec", "--goal", "keep working", "--max-turns", "2", "--json")
	if calls.Load() != 2 || !strings.Contains(out, `"code":"goal_turn_limit"`) {
		t.Fatal(calls.Load(), out)
	}
	out = cli("/persistent\nstart\n/exit\n", "resume", "--last", "--max-turns", "2")
	if calls.Load() != 4 || !strings.Contains(out, "goal still active") {
		t.Fatal(calls.Load(), out)
	}
}
