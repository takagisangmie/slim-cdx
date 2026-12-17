package tools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestPatchMatchingOrderAndAtomicity(t *testing.T) {
	x := newTools(t)
	path := filepath.Join(x.Root, "test")
	orig := "  head  \nhead \nhead\n  keep  \n  old\nend \n"
	if e := os.WriteFile(path, []byte(orig), 0600); e != nil {
		t.Fatal(e)
	}
	bad := `*** Begin Patch
*** Add File: new/n
+ok
*** Update File: test
@@
-head
+done
@@
-missing
+broken
*** End Patch`
	if _, e := x.Patch(bad); e == nil || !strings.Contains(e.Error(), "patch line 9") || !strings.Contains(e.Error(), "missing") {
		t.Fatal(e)
	}
	if _, e := os.Stat(filepath.Join(x.Root, "new")); !os.IsNotExist(e) {
		t.Fatal(e)
	}
	if b, _ := os.ReadFile(path); string(b) != orig {
		t.Fatal(string(b))
	}
	log, e := x.Patch(`*** Begin Patch
*** Update File: test
@@
-head
+exact
@@
 keep
-old
+  changed
@@
-end
+done
*** End of File
*** Add File: other
+a
+b
*** End Patch`)
	if e != nil || !strings.Contains(log, "test +3/-3") || !strings.Contains(log, "other +2/-0") {
		t.Fatal(log, e)
	}
	if b, _ := os.ReadFile(path); string(b) != "  head  \nhead \nexact\n  keep  \n  changed\ndone\n" {
		t.Fatal(string(b))
	}
	if locate([]string{" old", "old  "}, []string{"old"}, 0, false) != 1 {
		t.Fatal("trailing space match must precede trim")
	}
}
func TestSessionIncremental(t *testing.T) {
	x := newTools(t)
	x.Mode = "danger-full-access"
	line := `echo ready; read value; echo "got=$value"`
	if runtime.GOOS == "windows" {
		line = `[Console]::WriteLine("ready"); $v=[Console]::ReadLine(); [Console]::WriteLine("got=$v")`
	}
	call := func(name string, args Object) Object {
		raw, err := x.Run(t.Context(), name, args)
		if err != nil {
			t.Fatal(err)
		}
		var data Object
		if json.Unmarshal([]byte(raw), &data) != nil {
			t.Fatal(raw)
		}
		return data
	}
	result := call("exec_command", Object{"cmd": line, "yield_time_ms": 0})
	id := result["session_id"]
	if id == nil {
		t.Fatal(result)
	}
	seen := Str(result, "output")
	for until := time.Now().Add(15 * time.Second); !strings.Contains(seen, "ready") && time.Now().Before(until); {
		seen += Str(call("write_stdin", Object{"session_id": id, "yield_time_ms": 100}), "output")
	}
	if !strings.Contains(seen, "ready") {
		t.Fatal(seen)
	}
	result = call("write_stdin", Object{"session_id": id, "chars": "answer\n", "yield_time_ms": 10000})
	out := Str(result, "output")
	if strings.Contains(out, "ready") || !strings.Contains(out, "got=answer") || result["exit_code"] != float64(0) {
		t.Fatal(result)
	}
	if _, e := x.Run(t.Context(), "write_stdin", Object{"session_id": id}); e == nil {
		t.Fatal("stale id")
	}
}
func TestShellHistoryApprovalModes(t *testing.T) {
	x := newTools(t)
	prompts := 0
	x.Approve = func(q string) bool { prompts++; return false }
	args := Object{"cmd": "echo test", "sandbox_permissions": "require_escalated"}
	if _, e := x.RunWithPolicy(t.Context(), "exec_command", args, "on-request", false); e == nil || prompts != 1 {
		t.Fatal(e, prompts)
	}
	if _, e := x.RunWithPolicy(t.Context(), "exec_command", args, "on-failure", false); e != nil || prompts != 1 {
		t.Fatal(e, prompts)
	}
	if _, e := x.RunWithPolicy(t.Context(), "exec_command", Object{"cmd": "go test"}, "on-failure", false); e == nil || prompts != 2 {
		t.Fatal(e, prompts)
	}
	x.Mode = "danger-full-access"
	x.Tracking = Changes{}
	if _, e := x.Run(t.Context(), "exec_command", Object{"cmd": "echo content > result.txt", "yield_time_ms": 15000}); e != nil {
		t.Fatal(e)
	}
	if len(x.Tracking) != 1 {
		t.Fatal(x.Tracking)
	}
	if e := x.Rewind([]Changes{x.Tracking}); e != nil {
		t.Fatal(e)
	}
	if _, e := os.Stat(filepath.Join(x.Root, "result.txt")); !os.IsNotExist(e) {
		t.Fatal(e)
	}
}
