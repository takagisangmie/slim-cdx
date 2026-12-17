package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slim/internal/provider"
	"slim/internal/tools"
	"strconv"
	"strings"
	"testing"
	"time"
)

// This test binary doubles as a strict local server, with independent
// framing code and no system interpreter or network dependencies.
func TestStdioServerHelper(t *testing.T) {
	mode := os.Getenv("SLIM_TEST_STDIO")
	if mode == "" {
		return
	}
	if os.Getenv("OPENAI_API_KEY") != "" || os.Getenv("SLIM_MARK") != "ok#1" {
		os.Exit(11)
	}
	r := bufio.NewReader(os.Stdin)
	write := func(raw string) {
		if mode == "header" {
			fmt.Fprintf(os.Stdout, "Content-Length: %d\r\nContent-Type: application/json\r\n\r\n%s", len(raw), raw)
		} else {
			fmt.Fprintln(os.Stdout, raw)
		}
	}
	for i, method := range []string{"initialize", "notifications/initialized", "tools/list", "tools/call", "tools/call"} {
		line, e := r.ReadString('\n')
		if e != nil {
			os.Exit(12)
		}
		if mode == "header" {
			if !strings.HasPrefix(line, "Content-Length: ") {
				os.Exit(14)
			}
			n, e := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "Content-Length: ")))
			if e != nil {
				os.Exit(15)
			}
			if line, _ = r.ReadString('\n'); line != "\r\n" {
				os.Exit(16)
			}
			b := make([]byte, n)
			if _, e = io.ReadFull(r, b); e != nil {
				os.Exit(17)
			}
			line = string(b)
		}
		var m Object
		if json.Unmarshal([]byte(line), &m) != nil || m["method"] != method || m["jsonrpc"] != "2.0" {
			os.Exit(18)
		}
		if mode == "stall" {
			time.Sleep(time.Minute)
			os.Exit(20)
		}
		if i == 1 {
			if m["id"] != nil {
				os.Exit(19)
			}
			continue
		}
		result := "{}"
		if i == 2 {
			write(`{"jsonrpc":"2.0","method":"notifications/message","params":{}}`)
			result = `{"tools":[{"name":"lookup","description":"Lookup","inputSchema":{"type":"object"}}]}`
		}
		if i >= 3 {
			params := m["params"].(Object)
			if params["name"] != "lookup" || params["arguments"].(Object)["path"] != "example" {
				os.Exit(21)
			}
			result = `{"content":[{"type":"text","text":"stdio works ✓"}]}`
		}
		write(fmt.Sprintf(`{"jsonrpc":"2.0","id":%v,"result":%s}`, m["id"], result))
	}
	time.Sleep(time.Minute)
}
func TestStdioTransport(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENAI_API_KEY", "should-not-inherit")
	for _, mode := range []string{"line", "header", "stall"} {
		t.Run(mode, func(t *testing.T) {
			a := tester(t, func(http.ResponseWriter, *http.Request) { t.Error("no HTTP") })
			a.Tools.Mode = "danger-full-access"
			defer a.CloseMCP()
			put(t, filepath.Join(a.Tools.Root, ".git/HEAD"), "ref: refs/heads/main")
			put(t, filepath.Join(a.Tools.Root, ".codex/config.toml"), fmt.Sprintf(`[mcp_servers.local]
command=%q
args=["-test.run=^TestStdioServerHelper$"]
env={ SLIM_TEST_STDIO = %q }
[mcp_servers.local.env]
SLIM_MARK="ok#1"
`, exe, mode))
			c, e := LoadConfig(a.Tools.Root, t.TempDir(), "", nil)
			if e != nil {
				t.Fatal(e)
			}
			a.Config = c
			timeout := 15 * time.Second
			if mode == "stall" {
				timeout = 300 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			specs, e := a.specifications(ctx)
			if mode == "stall" {
				if e == nil || ctx.Err() == nil || len(a.peers) != 0 {
					t.Fatal("timeout did not close", e)
				}
				return
			}
			if e != nil || !strings.Contains(tools.JSON(specs), "mcp__local__lookup") {
				t.Fatal(e)
			}
			for n := 0; n < 2; n++ {
				out, e := a.call(ctx, provider.Block{Name: "mcp__local__lookup", Input: Object{"path": "example"}})
				if e != nil || !strings.Contains(out, "stdio works ✓") {
					t.Fatal(out, e)
				}
			}
			if len(a.peers) != 1 || a.peers[0].framed != (mode == "header") {
				t.Fatal("incorrect connection count or framing")
			}
			proc := a.peers[0].proc
			a.CloseMCP()
			if _, e = io.WriteString(proc.In, "unexpected"); e == nil {
				t.Fatal("stdio process left open")
			}
		})
	}
}
func TestMalformedFrame(t *testing.T) {
	for _, s := range []string{"Content-Length: -1\r\n\r\n", "Content-Length: 5000000\r\n\r\n", "Content-Length: 6\r\n\r\n{}", "not-json\n"} {
		p := stdioPeer{reader: bufio.NewReader(strings.NewReader(s))}
		if _, e := p.read(); e == nil {
			t.Fatal("accepted", s)
		}
	}
}
