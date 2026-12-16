//go:build windows

package tools

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestWindowsReservedPaths(t *testing.T) {
	x := newTools(t)
	for _, p := range []string{"foo:stream", ".git./config", "NUL"} {
		if _, e := x.Resolve(p); e == nil {
			t.Error(p)
		}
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
