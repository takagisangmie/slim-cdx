package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"slim/internal/provider"
	"slim/prompts"
)

func TestTruncatedWriteRecovery(t *testing.T) {
	var calls atomic.Int32
	var events bytes.Buffer
	var root string
	a := tester(t, func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		if !bytes.Contains(raw, []byte(`"max_tokens":32768`)) || bytes.Count(raw, []byte(`"cache_control"`)) != 3 {
			t.Error("limit/cache missing")
		}
		switch calls.Add(1) {
		case 1:
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, `data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","name":"write_file","id":"good","input":{}}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"path\":\"good.txt\",\"content\":\"intact\"}"}}

data: {"type":"content_block_stop","index":0}

data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","name":"write_file","id":"cut","input":{}}}

data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"path\":\"bad.txt\",\"content\":\"do not write\""}}

data: {"type":"message_delta","delta":{"stop_reason":"max_tokens"},"usage":{"output_tokens":8192}}

data: {"type":"message_stop"}

`)
		case 2:
			if _, err := os.Stat(filepath.Join(root, "bad.txt")); !os.IsNotExist(err) {
				t.Error("partial tool executed")
			}
			if b, err := os.ReadFile(filepath.Join(root, "good.txt")); err != nil || string(b) != "intact" {
				t.Error("valid sibling dropped", err)
			}
			var req struct{ Messages []provider.Message }
			if err := json.Unmarshal(raw, &req); err != nil {
				t.Error(err)
				return
			}
			last := req.Messages[len(req.Messages)-1].Content
			if len(last) != 2 || last[0].IsError || !last[1].IsError || last[1].ToolUseID != "cut" || !strings.Contains(last[1].Content, "max_tokens") || !strings.Contains(last[1].Content, "1-2") || bytes.Contains(raw, []byte("do not write")) {
				t.Error(string(raw))
			}
			fmt.Fprint(w, `{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"retry","name":"write_file","input":{"path":"bad.txt","content":"recovered"}}]}`)
		case 3:
			fmt.Fprint(w, `{"stop_reason":"end_turn","content":[{"type":"text","text":"verified"}]}`)
		default:
			t.Error("unexpected request")
		}
	})
	root = a.Tools.Root
	a.Events = &events
	a.Client.Provider = "anthropic"
	out, err := a.Turn(t.Context(), "write files")
	if err != nil || out != "verified" || calls.Load() != 3 {
		t.Fatal(out, err, calls.Load())
	}
	if b, e := os.ReadFile(filepath.Join(root, "bad.txt")); e != nil || string(b) != "recovered" {
		t.Fatal(string(b), e)
	}
	if strings.Contains(events.String(), "do not write") || !strings.Contains(events.String(), `"failed":true`) {
		t.Fatal("error event or sanitization")
	}
	snapshot, e := Load(root, a.Thread.ID)
	if e != nil || !snapshot.Messages[2].Content[1].IsError {
		t.Fatal("error result not saved", e)
	}
}

func TestChatContinuationRecovers(t *testing.T) {
	var n atomic.Int32
	a := tester(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		attempt := n.Add(1)
		if bytes.Count(raw, []byte("Continue now with direct tool calls")) != int(attempt-1) {
			t.Error("wrong recovery history")
		}
		if attempt < 3 {
			fmt.Fprint(w, `{"choices":[{"message":{"content":"unfinished [GOAL_COMPLETE]"},"finish_reason":"length"}]}`)
			return
		}
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`)
	})
	a.Client.Provider = "openai"
	checks := 0
	a.Validate = func(answer string) error {
		checks++
		if answer != "ok" {
			return errors.New("incomplete answer")
		}
		return nil
	}
	got, e := a.Turn(t.Context(), "work")
	if e != nil || got != "ok" || n.Load() != 3 || checks != 1 {
		t.Fatal(got, e, n.Load(), checks)
	}
}

func TestTruncationBudgetSharedAcrossGoalTurns(t *testing.T) {
	var n atomic.Int32
	a := tester(t, func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 2 {
			fmt.Fprint(w, `{"output_text":"more\n[GOAL_CONTINUE]"}`)
			return
		}
		fmt.Fprint(w, `{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}`)
	})
	if e := a.Thread.SetGoal("demo"); e != nil {
		t.Fatal(e)
	}
	if _, e := a.Run(t.Context(), "go", true); !errors.Is(e, ErrMaxTokensTruncated) || n.Load() != 4 {
		t.Fatal(e, n.Load())
	}
	if _, e := a.Turn(t.Context(), "new input"); !errors.Is(e, ErrMaxTokensTruncated) || n.Load() != 7 {
		t.Fatal(e, n.Load())
	}
}
func TestPromptAndWritePolicy(t *testing.T) {
	if len(prompts.Base) < 1400 || len(prompts.Base) > 2048 {
		t.Fatalf("prompt is %d bytes", len(prompts.Base))
	}
	for _, name := range []string{"list_directory", "read_file", "write_file", "apply_patch", "exec_command", "parallel"} {
		if !strings.Contains(prompts.Base, name) {
			t.Error(name)
		}
	}
	a := tester(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected request") })
	a.Config.Rules = map[string][]string{"apply_patch": {"forbidden"}, "write_file": {"allow"}}
	if _, e := a.call(t.Context(), provider.Block{Name: "write_file", Input: Object{"path": "denied", "content": "bad"}}); e == nil {
		t.Fatal("edit policy bypassed")
	}
}
