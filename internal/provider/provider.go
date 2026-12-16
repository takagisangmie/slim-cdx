package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

type Object = map[string]any
type Block struct {
	Type      string `json:"type"`
	Text      string `json:"text,omitempty"`
	Thinking  string `json:"thinking,omitempty"`
	Signature string `json:"signature,omitempty"`
	ID        string `json:"id,omitempty"`
	Name      string `json:"name,omitempty"`
	Input     Object `json:"input,omitempty"`
	ToolUseID string `json:"tool_use_id,omitempty"`
	Content   string `json:"content,omitempty"`
}

func (b Block) MarshalJSON() ([]byte, error) {
	m := Object{"type": b.Type}
	switch b.Type {
	case "text":
		m["text"] = b.Text
	case "thinking":
		m["thinking"] = b.Thinking
		if b.Signature != "" {
			m["signature"] = b.Signature
		}
	case "tool_result":
		m["tool_use_id"] = b.ToolUseID
		m["content"] = b.Content
	case "tool_use":
		m["id"] = b.ID
		m["name"] = b.Name
		if b.Input == nil {
			b.Input = Object{}
		}
		m["input"] = b.Input
	default:
		return nil, fmt.Errorf("unsupported block %q", b.Type)
	}
	return json.Marshal(m)
}

type Message struct {
	Role    string  `json:"role"`
	Content []Block `json:"content"`
}

func Text(role, s string) Message { return Message{role, []Block{{Type: "text", Text: s}}} }
func (m Message) Plain() string {
	var b strings.Builder
	for _, v := range m.Content {
		if v.Type == "text" {
			b.WriteString(v.Text)
		}
	}
	return b.String()
}

type Tool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Schema      Object `json:"input_schema"`
}
type Request struct {
	Model, System, Effort string
	Messages              []Message
	Tools                 []Tool
}
type Usage struct {
	Input  int `json:"input_tokens"`
	Output int `json:"output_tokens"`
}
type Result struct {
	Message Message
	Usage   Usage
}
type Client struct {
	Provider, BaseURL, Key string
	HTTP                   *http.Client
	MaxBackoff             time.Duration
	Delta                  func(string, string)
}

func Endpoint(base, kind string) string {
	u, e := url.Parse(base)
	if e != nil {
		return base
	}
	p := strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(p, "/responses") && !strings.HasSuffix(p, "/messages") && !strings.HasSuffix(p, "/chat/completions") {
		if !strings.HasSuffix(p, "/v1") {
			p += "/v1"
		}
		p += map[string]string{"responses": "/responses", "openai": "/chat/completions", "anthropic": "/messages"}[kind]
	}
	u.Path = p
	return u.String()
}
func args(m Object) string {
	if m == nil {
		return "{}"
	}
	b, _ := json.Marshal(m)
	return string(b)
}
func Payload(kind string, r Request) Object {
	p := Object{"model": r.Model, "stream": true}
	if kind == "anthropic" {
		p["system"] = r.System
		p["messages"] = r.Messages
		p["max_tokens"] = 8192
		if len(r.Tools) > 0 {
			p["tools"] = r.Tools
		}
		return p
	}
	var tools []Object
	for _, t := range r.Tools {
		f := Object{"name": t.Name, "description": t.Description, "parameters": t.Schema}
		if kind == "responses" {
			f["type"] = "function"
			tools = append(tools, f)
		} else {
			tools = append(tools, Object{"type": "function", "function": f})
		}
	}
	if len(tools) > 0 {
		p["tools"] = tools
	}
	input := []Object{}
	if kind == "responses" {
		p["instructions"] = r.System
		p["store"] = false
		if r.Effort != "" {
			p["reasoning"] = Object{"effort": r.Effort}
		}
		for _, m := range r.Messages {
			for _, b := range m.Content {
				switch b.Type {
				case "text":
					input = append(input, Object{"type": "message", "role": m.Role, "content": b.Text})
				case "tool_use":
					input = append(input, Object{"type": "function_call", "call_id": b.ID, "name": b.Name, "arguments": args(b.Input)})
				case "tool_result":
					input = append(input, Object{"type": "function_call_output", "call_id": b.ToolUseID, "output": b.Content})
				}
			}
		}
		p["input"] = input
		return p
	}
	if r.Effort != "" {
		p["reasoning_effort"] = r.Effort
	}
	p["stream_options"] = Object{"include_usage": true}
	input = append(input, Object{"role": "system", "content": r.System})
	for _, m := range r.Messages {
		msg := Object{"role": m.Role, "content": m.Plain()}
		var calls []Object
		results := false
		for _, b := range m.Content {
			switch b.Type {
			case "thinking":
				msg["reasoning_content"] = b.Thinking
			case "tool_use":
				calls = append(calls, Object{"id": b.ID, "type": "function", "function": Object{"name": b.Name, "arguments": args(b.Input)}})
			case "tool_result":
				results = true
				input = append(input, Object{"role": "tool", "tool_call_id": b.ToolUseID, "content": b.Content})
			}
		}
		if len(calls) > 0 {
			msg["tool_calls"] = calls
		}
		if !results || m.Plain() != "" {
			input = append(input, msg)
		}
	}
	p["messages"] = input
	return p
}
func (c Client) Do(ctx context.Context, r Request) (Result, error) {
	var zero Result
	if c.Provider != "responses" && c.Provider != "openai" && c.Provider != "anthropic" {
		return zero, errors.New("unknown provider")
	}
	payload := Payload(c.Provider, r)
	data, e := json.Marshal(payload)
	if e != nil {
		return zero, e
	}
	h := c.HTTP
	if h == nil {
		h = &http.Client{Timeout: 5 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	capDelay := c.MaxBackoff
	if capDelay <= 0 {
		capDelay = time.Minute
	}
	for attempt := 0; ; attempt++ {
		req, e := http.NewRequestWithContext(ctx, "POST", Endpoint(c.BaseURL, c.Provider), bytes.NewReader(data))
		if e != nil {
			return zero, e
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream, application/json")
		if c.Provider == "anthropic" {
			req.Header.Set("anthropic-version", "2023-06-01")
			req.Header.Set("x-api-key", c.Key)
		} else {
			req.Header.Set("Authorization", "Bearer "+c.Key)
		}
		res, e := h.Do(req)
		if e == nil {
			if res.StatusCode/100 == 2 {
				defer res.Body.Close()
				return decode(c.Provider, res.Body, c.Delta)
			}
			b, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
			res.Body.Close()
			if (res.StatusCode == 400 || res.StatusCode == 422) && payload["stream"] == true && strings.Contains(strings.ToLower(string(b)), "stream") {
				payload["stream"] = false
				delete(payload, "stream_options")
				data, e = json.Marshal(payload)
				if e != nil {
					return zero, e
				}
				continue
			}
			e = fmt.Errorf("provider HTTP %d: %s", res.StatusCode, b)
			if res.StatusCode != 408 && res.StatusCode != 429 && res.StatusCode < 500 {
				return zero, e
			}
		}
		if attempt >= 3 {
			return zero, e
		}
		select {
		case <-ctx.Done():
			return zero, ctx.Err()
		case <-time.After(min(capDelay, time.Second<<attempt)):
		}
	}
}
func object(x any) Object { m, _ := x.(Object); return m }
func items(x any) []any   { v, _ := x.([]any); return v }
func str(x any) string    { v, _ := x.(string); return v }
func num(x any) int       { v, _ := x.(float64); return int(v) }

type part struct {
	Block
	raw string
}
type stream struct {
	parts map[int]*part
	usage Usage
	delta func(string, string)
	done  bool
}

func (s *stream) at(i int) *part {
	if s.parts[i] == nil {
		s.parts[i] = &part{}
	}
	return s.parts[i]
}
func (s *stream) add(i int, kind, v string) {
	b := s.at(i)
	b.Type = kind
	if kind == "text" {
		b.Text += v
	} else {
		b.Thinking += v
	}
	if s.delta != nil && v != "" {
		s.delta(kind, v)
	}
}
func (s *stream) usageOf(v any) {
	u := object(v)
	s.usage.Input = max(s.usage.Input, num(u["input_tokens"]), num(u["prompt_tokens"]))
	s.usage.Output = max(s.usage.Output, num(u["output_tokens"]), num(u["completion_tokens"]))
}
func (s *stream) item(i int, m Object) {
	switch str(m["type"]) {
	case "function_call":
		b := s.at(i)
		b.Type = "tool_use"
		b.Name = str(m["name"])
		b.ID = str(m["call_id"])
		if b.ID == "" {
			b.ID = str(m["id"])
		}
		if a := str(m["arguments"]); a != "" {
			b.raw = a
		}
	case "message", "reasoning":
		if b := s.parts[i]; b != nil && (b.Text != "" || b.Thinking != "") {
			return
		}
		for _, v := range items(m["content"]) {
			if t := object(v); t["type"] == "output_text" {
				s.add(i, "text", str(t["text"]))
			}
		}
		for _, v := range items(m["summary"]) {
			s.add(i, "thinking", str(object(v)["text"]))
		}
	}
}
func (s *stream) event(kind string, m Object, full bool) error {
	typ := str(m["type"])
	i := num(m["index"])
	s.usageOf(m["usage"])
	if m["error"] != nil || typ == "error" || typ == "response.failed" || typ == "response.incomplete" || m["status"] == "failed" || m["status"] == "incomplete" {
		return fmt.Errorf("provider failed: %s", args(m))
	}
	switch kind {
	case "responses":
		i = num(m["output_index"])
		switch typ {
		case "response.output_text.delta":
			s.add(i, "text", str(m["delta"]))
		case "response.reasoning_summary_text.delta":
			s.add(i, "thinking", str(m["delta"]))
		case "response.output_item.added", "response.output_item.done":
			s.item(i, object(m["item"]))
		case "response.function_call_arguments.delta":
			s.at(i).raw += str(m["delta"])
		case "response.function_call_arguments.done":
			if v := str(m["arguments"]); v != "" {
				s.at(i).raw = v
			}
		case "response.completed":
			s.done = true
			return s.event(kind, object(m["response"]), true)
		default:
			if full {
				for j, v := range items(m["output"]) {
					s.item(j, object(v))
				}
				if len(s.parts) == 0 && m["output_text"] != nil {
					s.add(0, "text", str(m["output_text"]))
				}
			}
		}
	case "openai":
		for _, v := range items(m["choices"]) {
			ch := object(v)
			if num(ch["index"]) != 0 {
				continue
			}
			d := object(ch["delta"])
			if full {
				d = object(ch["message"])
			}
			if d["content"] != nil {
				s.add(1, "text", str(d["content"]))
			}
			if d["reasoning_content"] != nil {
				s.add(0, "thinking", str(d["reasoning_content"]))
			}
			for j, x := range items(d["tool_calls"]) {
				call := object(x)
				if call["index"] != nil {
					j = num(call["index"])
				}
				b := s.at(j + 2)
				b.Type = "tool_use"
				b.ID += str(call["id"])
				f := object(call["function"])
				b.Name += str(f["name"])
				b.raw += str(f["arguments"])
			}
			if ch["finish_reason"] != nil {
				s.done = true
			}
		}
	case "anthropic":
		switch typ {
		case "message_start":
			s.usageOf(object(m["message"])["usage"])
		case "content_block_start":
			return s.anthropic(i, m["content_block"])
		case "content_block_delta":
			d := object(m["delta"])
			switch d["type"] {
			case "input_json_delta":
				s.at(i).raw += str(d["partial_json"])
			case "text_delta":
				s.add(i, "text", str(d["text"]))
			case "thinking_delta":
				s.add(i, "thinking", str(d["thinking"]))
			case "signature_delta":
				s.at(i).Signature += str(d["signature"])
			}
		case "message_stop":
			s.done = true
		default:
			if full {
				for j, v := range items(m["content"]) {
					if e := s.anthropic(j, v); e != nil {
						return e
					}
				}
			}
		}
	}
	return nil
}
func (s *stream) anthropic(i int, v any) error {
	b, _ := json.Marshal(v)
	return json.Unmarshal(b, &s.at(i).Block)
}
func decode(kind string, r io.Reader, delta func(string, string)) (Result, error) {
	var out Result
	out.Message.Role = "assistant"
	s := stream{parts: map[int]*part{}, delta: delta}
	rd := bufio.NewReader(r)
	for {
		b, e := rd.Peek(1)
		if e != nil {
			return out, e
		}
		if !strings.ContainsRune(" \r\t\n", rune(b[0])) {
			break
		}
		rd.Discard(1)
	}
	b, _ := rd.Peek(1)
	if b[0] == '{' {
		var m Object
		if e := json.NewDecoder(rd).Decode(&m); e != nil {
			return out, e
		}
		if e := s.event(kind, m, true); e != nil {
			return out, e
		}
	} else {
		sc := bufio.NewScanner(rd)
		sc.Buffer(make([]byte, 65536), 16<<20)
		var finished bool
		var event string
		var data []string
		flush := func() error {
			raw := strings.Join(data, "\n")
			data = nil
			t := event
			event = ""
			if raw == "" {
				return nil
			}
			if raw == "[DONE]" {
				finished = true
				s.done = true
				return nil
			}
			var m Object
			if e := json.Unmarshal([]byte(raw), &m); e != nil {
				return e
			}
			if m["type"] == nil {
				m["type"] = t
			}
			return s.event(kind, m, false)
		}
	streamLines:
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				if e := flush(); e != nil {
					return out, e
				}
				if s.done && (kind != "openai" || finished) {
					break streamLines
				}
			case strings.HasPrefix(line, "event:"):
				event = strings.TrimSpace(line[6:])
			case strings.HasPrefix(line, "data:"):
				if len(data) > 0 && json.Valid([]byte(strings.Join(data, "\n"))) {
					if e := flush(); e != nil {
						return out, e
					}
				}
				data = append(data, strings.TrimSpace(line[5:]))
			}
		}
		if e := sc.Err(); e != nil {
			return out, e
		}
		if e := flush(); e != nil {
			return out, e
		}
		if !s.done {
			return out, io.ErrUnexpectedEOF
		}
	}
	for _, i := range slices.Sorted(maps.Keys(s.parts)) {
		p := s.parts[i]
		if p.Type == "tool_use" {
			if p.Name == "" || p.ID == "" {
				return out, errors.New("incomplete tool call")
			}
			if p.raw != "" {
				if e := json.Unmarshal([]byte(p.raw), &p.Input); e != nil {
					return out, e
				}
			}
		}
		if p.Type != "" {
			out.Message.Content = append(out.Message.Content, p.Block)
		}
	}
	if len(out.Message.Content) == 0 {
		return out, errors.New("empty provider response")
	}
	out.Usage = s.usage
	return out, nil
}
