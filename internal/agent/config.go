package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slim/internal/provider"
	"slim/internal/security"
	"slim/internal/tools"
	"sort"
	"strconv"
	"strings"
	"time"
)

type Hook struct {
	Command string `json:"command,omitempty"`
	URL     string `json:"url,omitempty"`
}
type Config struct {
	AllowFetch    bool                   `json:"allow_fetch_url,omitempty"`
	Stdio         map[string]StdioConfig `json:"mcp_stdio,omitempty"`
	Model         string                 `json:"model,omitempty"`
	ModelProvider string                 `json:"model_provider,omitempty"`
	Approval      string                 `json:"approval_policy,omitempty"`
	Sandbox       string                 `json:"sandbox_mode,omitempty"`
	MaxTokens     int                    `json:"max_tokens,omitempty"`
	Prefixes      []Prefix               `json:"-"`
	MaxGoalTurns  int                    `json:"max_goal_turns,omitempty"`
	MonthlyLimit  float64                `json:"monthly_spending_limit_usd,omitempty"`
	SessionLimit  float64                `json:"session_spending_limit_usd,omitempty"`
	InputPrice    float64                `json:"input_usd_per_million,omitempty"`
	OutputPrice   float64                `json:"output_usd_per_million,omitempty"`
	Window        int                    `json:"context_window,omitempty"`
	DocLimit      int                    `json:"project_doc_max_bytes,omitempty"`
	Hooks         map[string][]Hook      `json:"hooks,omitempty"`
	Servers       map[string]string      `json:"mcp,omitempty"`
	Rules         map[string][]string    `json:"rules,omitempty"`
	Managed       map[string][]string    `json:"managed_rules,omitempty"`
}

func ReadLegacy(root string) (Config, error) {
	var c Config
	p, e := security.Safe(root, ".codex-clone/config.json", true)
	if e != nil {
		return c, e
	}
	b, e := os.ReadFile(p)
	if e == nil {
		e = json.Unmarshal(b, &c)
	} else if os.IsNotExist(e) {
		e = nil
	}
	if e != nil {
		return c, e
	}
	if c.MonthlyLimit < 0 || c.SessionLimit < 0 || c.InputPrice < 0 || c.OutputPrice < 0 || c.MaxGoalTurns < 0 {
		return c, fmt.Errorf("limits and prices must be non-negative")
	}
	if c.Stdio == nil {
		c.Stdio = map[string]StdioConfig{}
	}
	if c.Servers == nil {
		c.Servers = map[string]string{}
	}
	for _, g := range []map[string][]string{c.Rules, c.Managed} {
		for name := range g {
			if _, e = c.Decision(name); e != nil {
				return c, e
			}
		}
	}
	return c, nil
}

// Apply process overrides only to the running agent, never to a config rewrite.
func (c *Config) ApplyEnvironment() error {
	if raw := os.Getenv("CODEX_SPENDING_LIMIT_USD"); raw != "" {
		v, e := strconv.ParseFloat(raw, 64)
		if e != nil || v < 0 || math.IsInf(v, 0) || math.IsNaN(v) {
			return fmt.Errorf("invalid CODEX_SPENDING_LIMIT_USD")
		}
		c.MonthlyLimit = v
	}
	return nil
}
func (c Config) Save(root string) error {
	p, e := security.Safe(root, filepath.Join(".codex-clone", "config.json"), true)
	if e != nil {
		return e
	}
	return tools.Atomic(p, []byte(tools.JSON(c)))
}
func (c Config) Decision(name string) (string, error) {
	group := func(r map[string][]string) []string {
		decisions := append([]string{}, r["*"]...)
		// Existing restrictions on file edits also cover complete-file writes.
		if name == "write_file" {
			decisions = append(decisions, r["apply_patch"]...)
		}
		return append(decisions, r[name]...)
	}
	return security.Merge(group(c.Rules), group(c.Managed))
}
func post(ctx context.Context, url, session string, data Object) ([]byte, string, error) {
	c := http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, e := http.NewRequestWithContext(ctx, "POST", url, strings.NewReader(security.Redact(tools.JSON(data))))
	if e != nil {
		return nil, "", e
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if session != "" {
		req.Header.Set("Mcp-Session-Id", session)
	}
	res, e := c.Do(req)
	if e != nil {
		return nil, "", e
	}
	defer res.Body.Close()
	b, e := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if e != nil {
		return nil, "", e
	}
	if res.StatusCode/100 != 2 {
		return nil, "", fmt.Errorf("HTTP %d: %s", res.StatusCode, b)
	}
	if bytes.HasPrefix(b, []byte("event:")) || bytes.HasPrefix(b, []byte("data:")) {
		for _, l := range bytes.Split(b, []byte("\n")) {
			if bytes.HasPrefix(l, []byte("data:")) {
				b = bytes.TrimSpace(l[5:])
				break
			}
		}
	}
	return b, res.Header.Get("Mcp-Session-Id"), nil
}
func (a *Agent) hook(ctx context.Context, event string, payload Object) error {
	if a.Tools.PlanOnly {
		return nil
	}
	for _, h := range a.Config.Hooks[event] {
		kind := "http"
		if h.Command != "" {
			kind = "command"
		}
		if e := a.emit("hook.triggered", Object{"event": event, "kind": kind}); e != nil {
			return e
		}
		data := Object{"event": event, "thread_id": a.Thread.ID, "payload": payload}
		var out []byte
		if h.Command != "" {
			decision, matched, err := a.Config.CommandDecision(h.Command)
			if err != nil {
				return err
			}
			if decision == "forbidden" {
				return fmt.Errorf("%s hook forbidden by exec policy", event)
			}
			if (a.Tools.Mode != "danger-full-access" || decision != "allow" || a.Approval == "untrusted" && !matched) && !a.approve("Run unrestricted hook "+h.Command) {
				return fmt.Errorf("command hook requires approval")
			}
			sub, cancel := context.WithTimeout(ctx, 30*time.Second)
			id, e := a.Tools.Sessions.Start(sub, h.Command, a.Tools.Root)
			if e != nil {
				cancel()
				return e
			}
			if e = a.Tools.Sessions.FinishInput(id, security.Redact(tools.JSON(data))+"\n"); e != nil {
				cancel()
				return e
			}
			res, e := a.Tools.Poll(sub, id, "", 30000, 65536)
			cancel()
			if e != nil {
				return e
			}
			if res["exit_code"] != 0 {
				return fmt.Errorf("%s hook failed: %v", event, res["output"])
			}
			out = []byte(tools.Str(res, "output"))
		} else if h.URL != "" {
			var e error
			out, _, e = post(ctx, h.URL, "", data)
			if e != nil {
				return e
			}
		}
		var v Object
		if json.Unmarshal(out, &v) == nil && (v["continue"] == false || v["decision"] == "block") {
			return fmt.Errorf("%s hook blocked: %s", event, tools.Str(v, "reason"))
		}
	}
	return nil
}

type remote struct {
	init               json.RawMessage
	resources          bool
	specs              []provider.Tool
	url, session, name string
	peer               *stdioPeer
}

func (r *remote) rpc(ctx context.Context, method string, params Object) (json.RawMessage, error) {
	if r.peer != nil {
		return r.peer.rpc(ctx, method, params)
	}
	v := Object{"jsonrpc": "2.0", "method": method, "params": params}
	if method != "notifications/initialized" {
		v["id"] = 1
	}
	b, s, e := post(ctx, r.url, r.session, v)
	if e != nil {
		return nil, e
	}
	if s != "" {
		r.session = s
	}
	if v["id"] == nil {
		return nil, nil
	}
	var msg struct {
		Result json.RawMessage
		Error  any
	}
	if e = json.Unmarshal(b, &msg); e != nil {
		return nil, e
	}
	if msg.Error != nil {
		return nil, fmt.Errorf("MCP: %v", msg.Error)
	}
	return msg.Result, nil
}
func (a *Agent) discover(ctx context.Context) ([]provider.Tool, error) {
	if a.remote == nil {
		a.remote = map[string]*remote{}
	}
	if a.servers == nil {
		a.servers = map[string]*remote{}
	}
	var all []provider.Tool
	servers := a.Config.ServerList()
	for server := range servers {
		if a.Tools.PlanOnly || a.Tools.Mode == "read-only" {
			continue
		}
		if cached := a.servers[server]; cached != nil {
			if cached.peer == nil || !cached.peer.offline {
				all = append(all, cached.specs...)
				continue
			}
			for _, spec := range cached.specs {
				delete(a.remote, spec.Name)
			}
			delete(a.servers, server)
		}
		init := Object{"protocolVersion": "2025-03-26", "capabilities": Object{}, "clientInfo": Object{"name": "slim-cdx", "version": "0.178.0-slim.5"}}
		r := remote{url: a.Config.Servers[server]}
		if local, ok := a.Config.Stdio[server]; ok {
			var e error
			r, e = a.connect(ctx, local, init)
			if e != nil {
				return nil, fmt.Errorf("MCP %s: %w", server, e)
			}
		} else {
			var e error
			r.init, e = r.rpc(ctx, "initialize", init)
			if e != nil {
				return nil, e
			}
		}
		if _, e := r.rpc(ctx, "notifications/initialized", Object{}); e != nil {
			return nil, e
		}
		var meta struct{ Capabilities Object }
		json.Unmarshal(r.init, &meta)
		_, r.resources = meta.Capabilities["resources"]
		a.servers[server] = &r
		if r.resources && meta.Capabilities["tools"] == nil {
			continue
		}
		b, e := r.rpc(ctx, "tools/list", Object{})
		if e != nil {
			return nil, e
		}
		var result struct {
			Tools []struct {
				Name, Description string
				InputSchema       Object
			}
		}
		if e = json.Unmarshal(b, &result); e != nil {
			return nil, e
		}
		for _, tool := range result.Tools {
			name := "mcp__" + server + "__" + tool.Name
			client := r
			client.name = tool.Name
			a.remote[name] = &client
			r.specs = append(r.specs, provider.Tool{Name: name, Description: tool.Description, Schema: tool.InputSchema})
		}
		all = append(all, r.specs...)
	}
	// Keep the tools prefix stable even when server iteration order changes.
	sort.Slice(all, func(i, j int) bool { return all[i].Name < all[j].Name })
	return all, nil
}
