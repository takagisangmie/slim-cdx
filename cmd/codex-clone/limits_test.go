package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestMaxTokensOptions(t *testing.T) {
	t.Setenv("CODEX_MAX_TOKENS", "")
	if v, e := parse([]string{"exec"}); e != nil || v.maxTokens != 32768 {
		t.Fatal(v.maxTokens, e)
	}
	t.Setenv("CODEX_MAX_TOKENS", "20480")
	if v, e := parse(nil); e != nil || v.maxTokens != 20480 {
		t.Fatal(v.maxTokens, e)
	}
	for _, bad := range []string{"0", "-9", "1.5", "abc", "9999999999999999999999999"} {
		t.Setenv("CODEX_MAX_TOKENS", bad)
		if _, e := parse(nil); e == nil || !strings.Contains(e.Error(), "CODEX_MAX_TOKENS") {
			t.Error("env", bad, e)
		}
		if _, e := parse([]string{"--max-tokens", bad}); e == nil || !strings.Contains(e.Error(), "--max-tokens") {
			t.Error("flag", bad, e)
		}
		if v, e := parse([]string{"--max-tokens=12000"}); e != nil || v.maxTokens != 12000 {
			t.Error("precedence", e)
		}
	}
	for _, arg := range []string{"--max-tokens", "--max-tokens="} {
		if _, e := parse([]string{arg}); e == nil {
			t.Error(arg)
		}
	}
}
func TestCLITruncationExit(t *testing.T) {
	root, bin, cli := standalone(t)
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := n.Add(1)
		var data map[string]any
		if e := json.NewDecoder(r.Body).Decode(&data); e != nil {
			t.Error(e)
		}
		want := float64(24576)
		if i == 1 {
			want = 20480
		}
		if data["max_tokens"] != want {
			t.Error("max_tokens", data["max_tokens"], want)
		}
		if i == 1 {
			fmt.Fprint(w, `{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`)
			return
		}
		if i > 4 {
			t.Error("unbounded recovery")
			http.Error(w, "unexpected", 400)
			return
		}
		if i > 2 {
			b, _ := json.Marshal(data["messages"])
			if !bytes.Contains(b, []byte("1-2 files")) || !bytes.Contains(b, []byte("direct tool calls")) {
				t.Error("missing continuation guidance")
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"reasoning only"}}

data: {"type":"message_delta","delta":{"stop_reason":"max_tokens"},"usage":{"output_tokens":8192}}

data: {"type":"message_stop"}

`)
	}))
	defer srv.Close()
	t.Setenv("CODEX_PROVIDER", "anthropic")
	t.Setenv("ANTHROPIC_BASE_URL", srv.URL)
	t.Setenv("ANTHROPIC_API_KEY", "local-truncation-test")
	t.Setenv("CODEX_MAX_TOKENS", "20480")
	if out := cli("", "exec", "--ephemeral", "hello"); out != "ok" {
		t.Fatal(out)
	}
	cmd := exec.CommandContext(t.Context(), bin, "exec", "--max-tokens", "24576", "--json", "-o", "answer.txt", "write code")
	cmd.Dir = root
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	e := cmd.Run()
	if e == nil || cmd.ProcessState.ExitCode() != 1 || n.Load() != 4 || !strings.Contains(stderr.String(), "max_tokens_truncated") {
		t.Fatal(e, n.Load(), stderr.String())
	}
	if _, e := os.Stat(filepath.Join(root, "answer.txt")); !os.IsNotExist(e) {
		t.Error("wrote fake answer", e)
	}
	count := 0
	for _, line := range bytes.Split(bytes.TrimSpace(stdout.Bytes()), []byte("\n")) {
		var event map[string]any
		if err := json.Unmarshal(line, &event); err != nil {
			t.Fatal(err)
		}
		if event["type"] == "turn.completed" {
			t.Fatal("false completion")
		}
		if event["type"] == "warning" && event["code"] == "max_tokens_continuation" {
			count++
		}
	}
	if count != 2 || !strings.Contains(stdout.String(), `"code":"max_tokens_truncated"`) {
		t.Fatal(stdout.String())
	}
}
