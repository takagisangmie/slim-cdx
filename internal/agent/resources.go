package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"slim/internal/tools"
)

func (a *Agent) MCPStatus() Object {
	out := Object{}
	for name, target := range a.Config.ServerList() {
		if _, ok := target.(string); ok {
			target = Object{"transport": "http"}
		}
		state := "configured"
		r := a.servers[name]
		if r != nil {
			state = "online"
			if r.peer != nil && r.peer.disconnected() {
				state = "offline"
			}
		}
		out[name] = Object{"target": target, "state": state, "resources": r != nil && r.resources}
	}
	return out
}

// Resource reads follow the same per-server connection and policy boundaries
// as tools. Only a new user operation can initiate reconnection.
func (a *Agent) Resources(ctx context.Context, server, uri string) (string, error) {
	if _, e := a.specifications(ctx); e != nil {
		return "", e
	}
	method := "resources/list"
	if uri != "" {
		method = "resources/read"
	}
	return a.Local(ctx, "mcp_call", Object{"name": method, "arguments": Object{"server": server, "uri": uri}})
}
func (a *Agent) resource(ctx context.Context, method string, input Object) (string, error) {
	if a.Tools.PlanOnly || a.Tools.Mode == "read-only" {
		return "", fmt.Errorf("MCP disabled in read-only mode")
	}
	server, uri := tools.Str(input, "server"), tools.Str(input, "uri")
	if method == "resources/read" && (uri == "" || server == "") {
		return "", fmt.Errorf("server and uri required")
	}
	if server != "" && a.servers[server] == nil {
		return "", fmt.Errorf("unknown MCP server %q", server)
	}
	out := Object{}
	for name, r := range a.servers {
		if server != "" && name != server {
			continue
		}
		params := Object{}
		if method == "resources/read" {
			params["uri"] = uri
		} else if cursor := tools.Str(input, "cursor"); cursor != "" {
			params["cursor"] = cursor
		}
		raw, e := r.rpc(ctx, method, params)
		if e != nil {
			if server != "" {
				return "", e
			}
			out[name] = Object{"error": e.Error()}
			continue
		}
		if server != "" {
			return string(raw), nil
		}
		out[name] = json.RawMessage(raw)
	}
	return tools.JSON(out), nil
}
