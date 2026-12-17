package tools

import (
	"os"
	"path/filepath"
	"testing"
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
	for _, p := range []string{"../other", ".git/config", ".CoDeX-clone/auth.json", "sub/../../other", ".env"} {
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
func TestOverlappingProtectedGrants(t *testing.T) {
	x := newTools(t)
	for _, base := range []string{x.Root, t.TempDir()} {
		for _, name := range []string{".git", ".codex-clone", ".GIT", ".CoDeX-cLoNe"} {
			dir := filepath.Join(base, name, "nested")
			if e := os.MkdirAll(dir, 0700); e != nil {
				t.Fatal(e)
			}
			x.Extra = []string{base, filepath.Dir(dir), dir}
			p := filepath.Join(dir, "blocked")
			if _, e := x.Patch("*** Begin Patch\n*** Add File: " + p + "\n+changed\n*** End Patch"); e == nil {
				t.Error("allowed", p)
			}
			if _, e := os.Lstat(p); !os.IsNotExist(e) {
				t.Error(p, e)
			}
			safe := filepath.Join(base, "ordinary")
			if _, e := x.Resolve(safe); e != nil {
				t.Fatal(e)
			}
		}
	}
}
