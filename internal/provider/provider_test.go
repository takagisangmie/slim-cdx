package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestEndpoint(t *testing.T) {
	for _, base := range []string{"https://example.org", "https://example.org/v1/", "https://example.org/v1/responses"} {
		if Endpoint(base, "responses") != "https://example.org/v1/responses" {
			t.Fatal(base)
		}
	}
	if Endpoint("http://test/custom/messages?x=4", "anthropic") != "http://test/custom/messages?x=4" {
		t.Fatal("custom endpoint")
	}
}
func TestEmptyFields(t *testing.T) {
	for typ, k := range map[string]string{"text": "text", "thinking": "thinking", "tool_result": "content"} {
		b, _ := json.Marshal(Block{Type: typ})
		if !strings.Contains(string(b), `"`+k+`":""`) {
			t.Fatal(string(b))
		}
	}
}
func TestProtocols(t *testing.T) {
	for _, kind := range []string{"responses", "openai", "anthropic"} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream_%t", kind, stream), func(t *testing.T) {
				calls := 0
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls++
					if r.Method != "POST" || r.URL.Path != Endpoint("", kind) {
						t.Error(r.URL)
					}
					if kind == "anthropic" {
						if r.Header.Get("x-api-key") != "mock" || r.Header.Get("anthropic-version") != "2023-06-01" {
							t.Error("headers")
						}
					} else if r.Header.Get("Authorization") != "Bearer mock" {
						t.Error("auth")
					}
					var m Object
					if e := json.NewDecoder(r.Body).Decode(&m); e != nil {
						t.Error(e)
					}
					if m["model"] != "local" || len(items(m["tools"])) != 1 {
						t.Error(m)
					}
					if calls == 2 {
						b := args(m)
						for _, k := range []string{"call_1", "tool answer", map[string]string{"responses": "function_call_output", "openai": `"role":"tool"`, "anthropic": "tool_result"}[kind]} {
							if !strings.Contains(b, k) {
								t.Error("missing", k, b)
							}
						}
					}
					if stream {
						w.Header().Set("Content-Type", "text/event-stream")
					}
					send := func(s string) {
						if stream {
							fmt.Fprintf(w, "data: %s\n\n", s)
							w.(http.Flusher).Flush()
						} else {
							fmt.Fprint(w, s)
						}
					}
					if !stream {
						if calls == 1 {
							send(map[string]string{
								"responses": `{"output":[{"type":"function_call","name":"read_file","call_id":"call_1","arguments":"{\"path\":\"a\"}"}]}`,
								"openai":    `{"choices":[{"message":{"tool_calls":[{"id":"call_1","function":{"name":"read_file","arguments":"{\"path\":\"a\"}"}}]}}]}`,
								"anthropic": `{"type":"message","content":[{"type":"tool_use","name":"read_file","id":"call_1","input":{"path":"a"}}]}`}[kind])
						} else {
							send(map[string]string{
								"responses": `{"output":[{"type":"message","content":[{"type":"output_text","text":"done"}]}],"usage":{"input_tokens":4,"output_tokens":2}}`,
								"openai":    `{"choices":[{"message":{"content":"done"}}],"usage":{"prompt_tokens":4,"completion_tokens":2}}`,
								"anthropic": `{"content":[{"type":"text","text":"done"}],"usage":{"input_tokens":4,"output_tokens":2}}`}[kind])
						}
						return
					}
					switch kind {
					case "openai":
						if calls == 1 {
							send(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"read_","arguments":"{\"path\":"}}]}}]}`)
							send(`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"file","arguments":"\"a\"}"}}]}}]}`)
						} else {
							send(`{"choices":[{"delta":{"reasoning_content":"think","content":"do"}}]}`)
							send(`{"choices":[{"delta":{"content":"ne"}}]}`)
						}
						send(`{"choices":[],"usage":{"prompt_tokens":4,"completion_tokens":2}}`)
						send("[DONE]")
					case "responses":
						if calls == 1 {
							send(`{"type":"response.output_item.added","item":{"type":"function_call","name":"read_file","call_id":"call_1","arguments":""}}`)
							send(`{"type":"response.function_call_arguments.delta","delta":"{\"path\":"}`)
							send(`{"type":"response.function_call_arguments.delta","delta":"\"a\"}"}`)
						} else {
							send(`{"type":"response.reasoning_summary_text.delta","output_index":0,"delta":"think"}`)
							send(`{"type":"response.output_text.delta","output_index":1,"delta":"done"}`)
						}
						send(`{"type":"response.completed","response":{"usage":{"input_tokens":4,"output_tokens":2}}}`)
					case "anthropic":
						send(`{"type":"message_start","message":{"usage":{"input_tokens":4}}}`)
						if calls == 1 {
							send(`{"type":"content_block_start","content_block":{"type":"tool_use","id":"call_1","name":"read_file","input":{}}}`)
							send(`{"type":"content_block_delta","delta":{"type":"input_json_delta","partial_json":"{\"path\":"}}`)
							send(`{"type":"content_block_delta","delta":{"type":"input_json_delta","partial_json":"\"a\"}"}}`)
						} else {
							send(`{"type":"content_block_start","content_block":{"type":"thinking","thinking":""}}`)
							send(`{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"think"}}`)
							send(`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"done"}}`)
						}
						send(`{"type":"message_delta","usage":{"output_tokens":2}}`)
						send(`{"type":"message_stop"}`)
					}
				}))
				defer srv.Close()
				c := Client{Provider: kind, BaseURL: srv.URL + "/v1", Key: "mock"}
				req := Request{Model: "local", System: "sys", Messages: []Message{Text("user", "hi")}, Tools: []Tool{{"read_file", "read", Object{"type": "object"}}}}
				result, e := c.Do(context.Background(), req)
				if e != nil {
					t.Fatal(e)
				}
				b := result.Message.Content[0]
				if b.Name != "read_file" || b.Input["path"] != "a" || b.ID != "call_1" {
					t.Fatal(b)
				}
				req.Messages = append(req.Messages, result.Message, Message{"user", []Block{{Type: "tool_result", ToolUseID: b.ID, Content: "tool answer"}}})
				result, e = c.Do(context.Background(), req)
				if e != nil || result.Message.Plain() != "done" || result.Usage != (Usage{Input: 4, Output: 2}) {
					t.Fatal(result, e)
				}
				if stream && result.Message.Content[0].Thinking != "think" {
					t.Fatal(result)
				}
			})
		}
	}
}
func TestRetry(t *testing.T) {
	calls := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls < 3 {
			w.WriteHeader(429)
			return
		}
		fmt.Fprint(w, `{"output_text":"ok"}`)
	}))
	defer s.Close()
	_, e := (Client{Provider: "responses", BaseURL: s.URL, MaxBackoff: time.Millisecond}).Do(context.Background(), Request{})
	if e != nil || calls != 3 {
		t.Fatal(e, calls)
	}
}
func TestIncomplete(t *testing.T) {
	if _, e := decode("openai", strings.NewReader("data: {\"choices\":[]}\n\n"), nil); e == nil {
		t.Fatal("truncated stream")
	}
}
func TestRetryWithoutStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var v Object
		json.NewDecoder(r.Body).Decode(&v)
		if v["stream"] == true {
			http.Error(w, "stream not supported", 400)
			return
		}
		if v["stream_options"] != nil {
			t.Error("stream options retained")
		}
		fmt.Fprint(w, `{"choices":[{"message":{"content":"JSON only"}}]}`)
	}))
	defer srv.Close()
	out, e := (Client{Provider: "openai", BaseURL: srv.URL}).Do(t.Context(), Request{})
	if e != nil || out.Message.Plain() != "JSON only" {
		t.Fatal(out, e)
	}
}
