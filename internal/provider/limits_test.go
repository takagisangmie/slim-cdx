package provider

import (
	"bytes"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestHTTPClientTimeout(t *testing.T) {
	if got := (Client{}).httpClient().Timeout; got != 600*time.Second {
		t.Fatalf("default timeout = %v, want 600s", got)
	}
	custom := &http.Client{Timeout: 30 * time.Second}
	if got := (Client{HTTP: custom}).httpClient(); got != custom || got.Timeout != 30*time.Second {
		t.Fatal("custom HTTP client or timeout was overridden")
	}
}

func TestOutputLimits(t *testing.T) {
	for kind, key := range map[string]string{"openai": "max_tokens", "anthropic": "max_tokens", "responses": "max_output_tokens"} {
		for n, want := range map[int]int{0: 32768, 24576: 24576} {
			p := Payload(kind, Request{MaxTokens: n})
			if p[key] != want {
				t.Fatalf("%s %s=%v, want %d", kind, key, p[key], want)
			}
			if kind == "responses" && p["max_tokens"] != nil {
				t.Fatal("unexpected chat field")
			}
		}
	}
}

func TestAnthropicCacheMovesWithoutMutation(t *testing.T) {
	schema := Object{"type": "object", "properties": Object{"path": Object{"type": "string"}}}
	req := Request{Model: "example", System: "stable prefix", Tools: []Tool{{"a", "first", schema}, {"b", "last", schema}},
		Messages: []Message{Text("user", "first"), Text("assistant", "answer"), {"user", []Block{
			{Type: "text", Text: "message"}, {Type: "tool_result", ToolUseID: "call", Content: "", IsError: true}, {Type: "thinking", Thinking: "never cache"},
		}}, Text("assistant", "tail")}}
	var first Object
	for pass := 0; pass < 3; pass++ {
		before, _ := json.Marshal(req)
		payload := Payload("anthropic", req)
		b, e := json.Marshal(payload)
		if e != nil {
			t.Fatal(e)
		}
		after, _ := json.Marshal(req)
		if !bytes.Equal(before, after) || bytes.Contains(after, []byte("cache_control")) {
			t.Fatal("mutated caller", string(after))
		}
		var wire Object
		if e = json.Unmarshal(b, &wire); e != nil {
			t.Fatal(e)
		}
		if pass == 0 {
			first = wire
		} else if !reflect.DeepEqual(first["system"], wire["system"]) || !reflect.DeepEqual(first["tools"], wire["tools"]) {
			t.Fatal("prefix changed")
		}
		check := func(o Object, marked bool) {
			t.Helper()
			if marked {
				if !reflect.DeepEqual(o["cache_control"], ephemeral()) {
					t.Fatal("missing breakpoint", o)
				}
			} else if _, ok := o["cache_control"]; ok {
				t.Fatal("stale breakpoint", o)
			}
		}
		sys := object(items(wire["system"])[0])
		check(sys, true)
		if sys["text"] != req.System || sys["type"] != "text" {
			t.Fatal(sys)
		}
		tools := items(wire["tools"])
		check(object(tools[0]), false)
		check(object(tools[1]), true)
		want := 3
		if pass == 2 {
			want = 2
		}
		if count := bytes.Count(b, []byte(`"cache_control"`)); count != want {
			t.Fatal(count, string(b))
		}
		for i, m := range items(wire["messages"]) {
			for j, v := range items(object(m)["content"]) {
				block := object(v)
				check(block, pass == 0 && i == 2 && j == 1 || pass == 1 && i == 4 && j == 0)
				if block["type"] == "tool_result" && (block["is_error"] != true || block["content"] != "") {
					t.Fatal(block)
				}
			}
		}
		for _, other := range []string{"openai", "responses"} {
			if strings.Contains(args(Payload(other, req)), "cache_control") {
				t.Fatal("cross-protocol leak")
			}
		}
		if pass == 0 {
			req.Messages = append(req.Messages, Text("user", "next"))
		} else {
			req.Messages = append(req.Messages, Message{"user", []Block{{Type: "thinking"}}})
		}
	}
	if strings.Contains(args(Payload("anthropic", Request{})), "cache_control") {
		t.Fatal("empty prefix marked")
	}
}

func TestTruncatedArguments(t *testing.T) {
	cases := map[string]struct{ kind, body string }{
		"anthropic-json": {"anthropic", `{"stop_reason":"max_tokens","content":[{"type":"tool_use","name":"write_file","id":"a","input":"{\"path\":\"secret-fragment\",\"content\":"}]}`},
		"anthropic-stream": {"anthropic", `event: content_block_start
data: {"index":0,"content_block":{"type":"tool_use","name":"write_file","id":"a","input":{}}}

event: content_block_delta
data: {"index":0,"delta":{"type":"input_json_delta","partial_json":"{\"path\":\"secret-fragment\","}}

event: message_delta
data: {"delta":{"stop_reason":"max_tokens"},"usage":{"output_tokens":8192}}

event: message_stop
data: {}
`},
		"chat-json": {"openai", `{"choices":[{"finish_reason":"length","message":{"tool_calls":[{"id":"a","function":{"name":"write_file","arguments":"{\"path\":\"secret-fragment\","}}]}}]}`},
		"chat-stream": {"openai", `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"write_file","arguments":"{\"path\":"}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"secret-fragment"}}]},"finish_reason":"length"}]}

data: [DONE]
`},
		"responses-json": {"responses", `{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[{"type":"function_call","call_id":"a","name":"write_file","arguments":"{\"path\":"}]}`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			result, e := decode(tc.kind, strings.NewReader(tc.body), nil)
			if e != nil || result.StopReason != "max_tokens" || len(result.Message.Content) != 1 {
				t.Fatal(result, e)
			}
			b := result.Message.Content[0]
			if b.ID != "a" || b.Name != "write_file" || !strings.Contains(b.InputError, "max_tokens") || !strings.Contains(b.InputError, "1-2") || b.Input == nil || len(b.Input) != 0 {
				t.Fatal(b)
			}
			data, e := json.Marshal(result.Message)
			if e != nil || !json.Valid(data) || bytes.Contains(data, []byte("secret-fragment")) {
				t.Fatal(string(data), e)
			}
		})
	}
}
func TestStopReasonWithoutContent(t *testing.T) {
	for kind, raw := range map[string]string{
		"openai":    `{"choices":[{"finish_reason":"length","message":{}}]}`,
		"anthropic": `{"content":[],"stop_reason":"max_tokens"}`,
		"responses": "data: " + `{"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}}` + "\n\n",
	} {
		result, e := decode(kind, strings.NewReader(raw), nil)
		if e != nil || result.StopReason != "max_tokens" {
			t.Fatal(kind, result, e)
		}
	}
	if _, e := decode("responses", strings.NewReader(`{"status":"incomplete","incomplete_details":{"reason":"other"}}`), nil); e == nil {
		t.Fatal("unrelated failure swallowed")
	}
	if _, e := decode("anthropic", strings.NewReader(`{"stop_reason":"end_turn","content":[]}`), nil); e == nil {
		t.Fatal("empty success")
	}
}
func TestCompleteEmptyCallBeforeCut(t *testing.T) {
	result, e := decode("anthropic", strings.NewReader(`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"ok","name":"list_directory","input":{}}}

data: {"type":"content_block_stop","index":0}

data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"cut","name":"write_file","input":{}}}

data: {"type":"message_delta","delta":{"stop_reason":"max_tokens"}}

data: {"type":"message_stop"}

`), nil)
	if e != nil || len(result.Message.Content) != 2 || result.Message.Content[0].InputError != "" || result.Message.Content[1].InputError == "" {
		t.Fatal(result, e)
	}
}
func TestLongThinkingDeltas(t *testing.T) {
	var s stream
	s.parts = map[int]*part{}
	if e := s.anthropic(0, Object{"type": "thinking", "thinking": "prefix"}); e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 11500; i++ {
		s.add(0, "thinking", "step")
	}
	if s.at(0).Thinking != "prefix"+strings.Repeat("step", 11500) {
		t.Fatal("thinking deltas lost or duplicated")
	}
}
