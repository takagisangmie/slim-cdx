package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slim/internal/agent"
	"slim/internal/overlay"
	"slim/internal/tools"
	"strings"
	"sync/atomic"
	"testing"
)

func TestSchema(t *testing.T) {
	var s agent.Object
	json.Unmarshal([]byte(`{"type":"object","properties":{"a":{"type":"array","items":{"type":"integer"}}},"required":["a"],"additionalProperties":false}`), &s)
	for _, v := range []string{`{}`, `{"a":true}`, `{"a":[1.5]}`, `{"a":[],"b":1}`} {
		var data any
		json.Unmarshal([]byte(v), &data)
		if validate(s, data, "$") == nil {
			t.Error(v)
		}
	}
	if e := validate(s, agent.Object{"a": []any{float64(3)}}, "$"); e != nil {
		t.Fatal(e)
	}
}
func standalone(t *testing.T) (string, string, func(string, ...string) string) {
	t.Helper()
	root := t.TempDir()
	bin := os.Getenv("CODEX_CLONE_BIN")
	if bin == "" {
		suffix := ""
		if runtime.GOOS == "windows" {
			suffix = ".exe"
		}
		bin = filepath.Join(t.TempDir(), "slim-cdx"+suffix)
		cmd := exec.CommandContext(t.Context(), filepath.Join(runtime.GOROOT(), "bin", "go"+suffix), "build", "-buildvcs=false", "-o", bin, ".")
		if b, e := cmd.CombinedOutput(); e != nil {
			t.Fatal(e, string(b))
		}
		if assets := os.Getenv("CODEX_ASSETS_DIR"); runtime.GOOS == "windows" && assets != "" {
			packed := filepath.Join(t.TempDir(), "standalone.exe")
			if e := overlay.Pack(bin, filepath.Join(assets, "rg.exe"), packed); e != nil {
				t.Fatal(e)
			}
			bin = packed
		}
	}
	bin, _ = filepath.Abs(bin)
	for _, k := range strings.Fields("CODEX_MAX_TOKENS CODEX_PROVIDER OPENAI_API_KEY OPENAI_BASE_URL OPENAI_MODEL ANTHROPIC_API_KEY ANTHROPIC_BASE_URL ANTHROPIC_MODEL DEEPSEEK_API_KEY CODEX_DISABLE_EMBEDDED_RG CODEX_SPENDING_LIMIT_USD") {
		t.Setenv(k, "")
	}
	t.Setenv("CODEX_SKILLS_DIR", filepath.Join(root, "skills"))
	t.Setenv("USERPROFILE", filepath.Join(root, "profile"))
	t.Setenv("LOCALAPPDATA", filepath.Join(root, "local"))
	t.Setenv("HOME", filepath.Join(root, "profile"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "local"))
	if runtime.GOOS == "windows" {
		sys := filepath.Join(os.Getenv("SystemRoot"), "System32")
		t.Setenv("PATH", sys+";"+filepath.Join(sys, "WindowsPowerShell", "v1.0"))
	} else {
		t.Setenv("PATH", "/usr/bin:/bin")
	}
	cli := func(stdin string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), bin, args...)
		cmd.Dir = root
		cmd.Stdin = strings.NewReader(stdin)
		b, e := cmd.CombinedOutput()
		if e != nil {
			t.Fatal(args[0], e, string(b))
		}
		return strings.TrimSpace(string(b))
	}
	return root, bin, cli
}
func TestStandalone(t *testing.T) {
	root, _, cli := standalone(t)
	if v := cli("", "--version"); v != version {
		t.Fatal(v)
	}
	if v := cli("", "--help"); !strings.HasPrefix(v, "slim-cdx "+version) {
		t.Fatal(v)
	}
	var diagnostic struct {
		Embedded bool   `json:"embedded_rg"`
		Cache    string `json:"cache_dir"`
	}
	if err := json.Unmarshal([]byte(cli("", "doctor")), &diagnostic); err != nil {
		t.Fatal(err)
	}
	if diagnostic.Cache != overlay.CacheDir() {
		t.Fatal("unexpected cache path", diagnostic.Cache)
	}
	if runtime.GOOS != "windows" && diagnostic.Embedded {
		t.Fatal("PE overlay on Unix")
	}
	if runtime.GOOS == "windows" && os.Getenv("CODEX_ASSETS_DIR") != "" && !diagnostic.Embedded {
		t.Fatal("missing overlay")
	}
	var cache string
	if diagnostic.Embedded {
		cache = filepath.Join(root, "local", "codex-clone", "bin", "rg_embedded-"+overlay.Digest[:16]+".exe")
		data, e := os.ReadFile(cache)
		if e != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != overlay.Digest {
			t.Fatal("cache", e)
		}
		if e = os.WriteFile(cache, []byte("invalid"), 0600); e != nil {
			t.Fatal(e)
		}
	}
	os.WriteFile(filepath.Join(root, "one.txt"), []byte("needle in workspace"), 0600)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		switch calls.Add(1) {
		case 1:
			if !strings.Contains(string(b), "stdin prompt") {
				t.Error("stdin")
			}
			fmt.Fprint(w, `{"output":[{"type":"function_call","call_id":"find","name":"search_files","arguments":"{\"pattern\":\"needle\",\"glob\":\"*.txt\"}"}]}`)
		case 2:
			if !strings.Contains(string(b), "one.txt:1:needle") {
				t.Error("search")
			}
			fmt.Fprint(w, `{"output":[{"type":"function_call","call_id":"exec","name":"exec_command","arguments":"{\"cmd\":\"echo 'standalone sound'\",\"yield_time_ms\":10000}"}]}`)
		case 3:
			if !strings.Contains(string(b), "standalone sound") {
				t.Error("shell")
			}
			fmt.Fprint(w, `{"output_text":"{\"value\":42}"}`)
		default:
			fmt.Fprint(w, `{"output_text":"next"}`)
		}
	}))
	defer server.Close()
	t.Setenv("OPENAI_BASE_URL", server.URL)
	t.Setenv("OPENAI_API_KEY", "standalone-key")
	v := cli("stdin prompt", "exec", "--json", "--dangerously-bypass-approvals-and-sandbox", "-o", "result.json", "--output-schema", `{"type":"object","required":["value"]}`)
	for _, line := range strings.Split(v, "\n") {
		if !json.Valid([]byte(line)) {
			t.Fatal(line)
		}
	}
	if !strings.Contains(v, "turn.completed") {
		t.Fatal(v)
	}
	if diagnostic.Embedded {
		data, e := os.ReadFile(cache)
		if e != nil || len(data) != overlay.Size {
			t.Fatal("no recovery", e)
		}
	}
	data, e := os.ReadFile(filepath.Join(root, "result.json"))
	if e != nil || string(data) != `{"value":42}` {
		t.Fatal(string(data), e)
	}
	if v = cli("", "resume", "--last", "continue"); v != "next" {
		t.Fatal(v)
	}
	if v = cli("", "fork"); !strings.Contains(v, `"parent"`) {
		t.Fatal(v)
	}
	if v = cli("", "threads", "list"); len(strings.Split(v, "\n")) != 2 {
		t.Fatal(v)
	}
	if v = cli("", "review", "--ephemeral", "-p", "inspect"); v != "next" {
		t.Fatal(v)
	}
	if v = cli("", "threads", "list"); len(strings.Split(v, "\n")) != 2 {
		t.Fatal(v)
	}
	t.Log("standalone search, shell, tool loop, schema, fork/resume, review passed under", os.Getenv("PATH"))
}
func TestAuthStorage(t *testing.T) {
	root, bin, cli := standalone(t)
	const key = "demo-unit-never-print-791"
	for _, scope := range [][]string{nil, {"--global"}} {
		for _, op := range [][]string{{"auth", "login"}, {"auth", "status"}} {
			out := cli(key+"\n", append(op, scope...)...)
			if strings.Contains(out, key) || !strings.Contains(out, "[REDACTED]") {
				t.Fatal("auth redaction")
			}
		}
		base := root
		if len(scope) > 0 {
			base = filepath.Join(root, "profile")
		}
		path := filepath.Join(base, ".codex-clone", "auth.json")
		if runtime.GOOS == "windows" {
			acl := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", `$a=[System.IO.File]::GetAccessControl($env:TEST_ACL); $u=[Security.Principal.WindowsIdentity]::GetCurrent().User.Value; if (!$a.AreAccessRulesProtected -or $a.Access.Count -ne 1 -or $a.Access[0].IdentityReference.Translate([Security.Principal.SecurityIdentifier]).Value -ne $u) {exit 7}`)
			acl.Env = append(os.Environ(), "TEST_ACL="+path)
			if b, e := acl.CombinedOutput(); e != nil {
				t.Fatal("DACL", string(b), e)
			}
		} else {
			for p, want := range map[string]os.FileMode{path: 0600, filepath.Dir(path): 0700} {
				if st, e := os.Stat(p); e != nil || st.Mode().Perm() != want {
					t.Fatal(p, st, e)
				}
			}
		}
		cli("", append([]string{"auth", "logout"}, scope...)...)
		if _, e := os.Stat(path); !os.IsNotExist(e) {
			t.Fatal("logout")
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, key, 400) }))
	defer srv.Close()
	cmd := exec.Command(bin, "exec", "--api-key", key, "--base-url", srv.URL, "--json", "check")
	cmd.Dir = root
	if b, e := cmd.CombinedOutput(); e == nil || strings.Contains(string(b), key) || !strings.Contains(string(b), "[REDACTED]") {
		t.Fatal("error redaction failed")
	}
}
func TestCommands(t *testing.T) {
	_, _, cli := standalone(t)
	cli("", "mcp", "add", "test", "http://localhost:12345")
	if !strings.Contains(cli("", "mcp", "list"), "localhost") {
		t.Fatal("add")
	}
	cli("", "mcp", "remove", "test")
	if cli("", "mcp", "list") != "{}" {
		t.Fatal("remove")
	}
	if v := cli("/model test-model\n/effort high\n/plan\n/status\n/usage\n/config\n/skills\n/agents\n/compact\n/exit\n"); !strings.Contains(v, "test-model") || !strings.Contains(v, "high") {
		t.Fatal(v)
	}
	if _, e := parse([]string{"exec", "--sandbox", "unknown"}); e == nil {
		t.Fatal("mode")
	}
	if _, e := parse([]string{"exec", "--ask-for-approval", "unknown"}); e == nil {
		t.Fatal("ask")
	}
	if tools.JSON([]string{}) != "[]" {
		t.Fatal("JSON")
	}
}
