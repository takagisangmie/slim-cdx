package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func newTools(t *testing.T) *Tools {
	t.Helper()
	x := &Tools{Root: t.TempDir(), Mode: "workspace-write"}
	t.Cleanup(x.Sessions.Close)
	return x
}
func TestPatch(t *testing.T) {
	x := newTools(t)
	_, e := x.Patch(`*** Begin Patch
*** Add File: dir/a
+start
+one
+two
+last
*** Add File: b
+delete
*** End Patch`)
	if e != nil {
		t.Fatal(e)
	}
	_, e = x.Patch(`*** Begin Patch
*** Update File: dir/a
*** Move to: c
@@ start
-one
+first
@@
 two
-last
+end
*** End of File
*** Delete File: b
*** End Patch`)
	if e != nil {
		t.Fatal(e)
	}
	b, e := os.ReadFile(filepath.Join(x.Root, "c"))
	if e != nil || string(b) != "start\nfirst\ntwo\nend\n" {
		t.Fatal(string(b), e)
	}
	for _, p := range []string{"dir/a", "b"} {
		if _, e = os.Stat(filepath.Join(x.Root, p)); !os.IsNotExist(e) {
			t.Fatal(p)
		}
	}
}
func TestBatchRollback(t *testing.T) {
	x := newTools(t)
	_, e := x.Patch("*** Begin Patch\n*** Add File: a\n+new\n*** Delete File: missing\n*** End Patch")
	if e == nil {
		t.Fatal("expected error")
	}
	if _, e = os.Stat(filepath.Join(x.Root, "a")); !os.IsNotExist(e) {
		t.Fatal(e)
	}
	_, e = x.Patch("*** Begin Patch\n*** Add File: a\n+one\n*** Add File: a/b\n+two\n*** End Patch")
	if e == nil {
		t.Fatal("expected error")
	}
	if _, e = os.Stat(filepath.Join(x.Root, "a")); !os.IsNotExist(e) {
		t.Fatal(e)
	}
}
func TestReadListSearch(t *testing.T) {
	x := newTools(t)
	t.Setenv("CODEX_DISABLE_EMBEDDED_RG", "1")
	x.Patch("*** Begin Patch\n*** Add File: a\n+one\n+two\n+three\n*** End Patch")
	v, e := x.Read("a", 2, 1)
	if e != nil || v != "2: two\n" {
		t.Fatal(v, e)
	}
	if v, e = x.List("", 1, 2); v != "a" || e != nil {
		t.Fatal(v, e)
	}
	if v, e = x.Search(t.Context(), Object{"pattern": "tw."}); e != nil || v != "a:2:two" {
		t.Fatal(v, e)
	}
}
func TestPolicy(t *testing.T) {
	x := newTools(t)
	for _, p := range []string{"../other", ".git/config", ".CoDeX-clone/auth.json", "foo:stream", "sub/../../other", ".git./config", ".env", "NUL"} {
		if _, e := x.Resolve(p); e == nil {
			t.Error(p)
		}
	}
	x.Mode = "read-only"
	if _, e := x.Patch("*** Begin Patch\n*** Add File: a\n+a\n*** End Patch"); e == nil {
		t.Error("write")
	}
	if _, e := x.Run(t.Context(), "exec_command", Object{"cmd": "Set-Content x hi"}); e == nil {
		t.Error("shell")
	}
	x.Extra = []string{t.TempDir()}
	if _, e := x.Resolve(filepath.Join(x.Extra[0], "ok")); e != nil {
		t.Error(e)
	}
}
func TestPlanInput(t *testing.T) {
	x := newTools(t)
	p := Object{"step": "test", "status": "in_progress"}
	if _, e := x.Update(Object{"plan": []any{p, p}}); e == nil {
		t.Error("concurrent steps")
	}
	if _, e := x.Update(Object{"plan": []any{p}}); e != nil {
		t.Error(e)
	}
	x.PlanOnly = true
	if _, e := x.Update(Object{"plan": []any{p}}); e == nil {
		t.Error("Plan mode")
	}
	x.Ask = func(string) (string, error) { return "ok", nil }
	if out, e := x.Run(t.Context(), "request_user_input", Object{"questions": []any{Object{"id": "q", "question": "?"}}}); e != nil || out != `{"q":"ok"}` {
		t.Fatal(out, e)
	}
}
func TestUnifiedExec(t *testing.T) {
	x := newTools(t)
	x.Mode = "danger-full-access"
	run := func(n string, args Object) Object {
		v, e := x.Run(t.Context(), n, args)
		if e != nil {
			t.Fatal(e)
		}
		var m Object
		if json.Unmarshal([]byte(v), &m) != nil {
			t.Fatal(v)
		}
		return m
	}
	r := run("exec_command", Object{"cmd": `$v=[Console]::ReadLine(); [Console]::WriteLine("你好 $v")`, "yield_time_ms": 10})
	if r["session_id"] == nil {
		t.Fatal(r)
	}
	r = run("write_stdin", Object{"session_id": r["session_id"], "chars": "hello\n", "yield_time_ms": 15000, "max_output_tokens": 1})
	if r["exit_code"] != float64(0) || r["truncated"] != true {
		t.Fatal(r)
	}
	text, e := x.Read(Str(r, "output_file"), 1, 10)
	if e != nil || !strings.Contains(text, "你好 hello") {
		t.Fatal(text, e)
	}
}
func TestJobTree(t *testing.T) {
	x := newTools(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	id, e := x.Sessions.Start(ctx, `$p=Start-Process -FilePath "$env:SystemRoot\System32\WindowsPowerShell\v1.0\powershell.exe" -WindowStyle Hidden -ArgumentList '-NoProfile -Command Start-Sleep -Seconds 45' -PassThru; [Console]::WriteLine($p.Id); Start-Sleep -Seconds 45`, x.Root)
	if e != nil {
		t.Fatal(e)
	}
	var pid int
	for pid == 0 {
		r, e := x.Poll(ctx, id, "", 200, 1000)
		if e != nil || r["exit_code"] != nil {
			t.Fatal(r, e)
		}
		if v := strings.TrimSpace(Str(r, "output")); v != "" {
			pid, e = strconv.Atoi(v)
			if e != nil {
				t.Fatal(v)
			}
		}
	}
	h, e := syscall.OpenProcess(syscall.SYNCHRONIZE, false, uint32(pid))
	if e != nil {
		t.Fatal(e)
	}
	defer syscall.CloseHandle(h)
	x.Sessions.Close()
	if status, e := syscall.WaitForSingleObject(h, 5000); e != nil || status != 0 {
		t.Fatal("child survived", status, e)
	}
}
