//go:build !windows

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

func TestShSession(t *testing.T) {
	x := newTools(t)
	x.Mode = "danger-full-access"
	bin := t.TempDir()
	if err := os.Symlink("/bin/sh", filepath.Join(bin, "sh")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if shell(":").Path != filepath.Join(bin, "sh") {
		t.Fatal("sh fallback")
	}
	run := func(name string, input Object) Object {
		raw, err := x.Run(t.Context(), name, input)
		if err != nil {
			t.Fatal(err)
		}
		var v Object
		if e := json.Unmarshal([]byte(raw), &v); e != nil {
			t.Fatal(e)
		}
		return v
	}
	r := run("exec_command", Object{"cmd": `IFS= read -r msg; printf '你好 %s\n' "$msg"; exit 7`, "yield_time_ms": 10})
	if r["session_id"] == nil {
		t.Fatal(r)
	}
	r = run("write_stdin", Object{"session_id": r["session_id"], "chars": "hello\n", "yield_time_ms": 5000, "max_output_tokens": 1})
	if r["exit_code"] != float64(7) || r["truncated"] != true {
		t.Fatal(r)
	}
	got, e := x.Read(Str(r, "output_file"), 1, 2)
	if e != nil || !strings.Contains(got, "你好 hello") {
		t.Fatal(got, e)
	}
	if e := os.Symlink("/bin/sh", filepath.Join(bin, "bash")); e != nil {
		t.Fatal(e)
	}
	if shell(":").Path != filepath.Join(bin, "bash") {
		t.Fatal("bash not preferred")
	}
}

// The descendant holds stdout open. Draining it before sleep finishes
// requires terminating the child as well as the shell.
func TestProcessGroup(t *testing.T) {
	for _, how := range []string{"cancel", "close", "shell-exit"} {
		t.Run(how, func(t *testing.T) {
			x := newTools(t)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			id, err := x.Sessions.Start(ctx, `sleep 30 & printf '%s %s\n' "$$" "$!"; read -r line; exit 0`, x.Root)
			if err != nil {
				t.Fatal(err)
			}
			var output string
			for !strings.Contains(output, "\n") {
				r, e := x.Poll(ctx, id, "", 50, 256)
				if e != nil || r["session_id"] == nil {
					t.Fatal(r, e)
				}
				output += Str(r, "output")
			}
			ids := strings.Fields(output)
			if len(ids) != 2 {
				t.Fatal(output)
			}
			leader, _ := strconv.Atoi(ids[0])
			child, _ := strconv.Atoi(ids[1])
			if leader <= 1 || child <= 1 {
				t.Fatal(output)
			}
			group, e := syscall.Getpgid(child)
			if e != nil || group != leader || group == syscall.Getpgrp() {
				t.Fatalf("child group=%d shell=%d err=%v", group, leader, e)
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				switch how {
				case "cancel":
					cancel()
				case "shell-exit":
					if err := x.Sessions.FinishInput(id, "done\n"); err != nil {
						t.Error(err)
					}
				case "close":
					x.Sessions.Close()
					return
				}
				r, e := x.Poll(t.Context(), id, "", 5000, 256)
				if e != nil || r["exit_code"] == nil {
					t.Error(r, e)
				}
			}()
			select {
			case <-done:
			case <-time.After(7 * time.Second):
				if pgid, e := syscall.Getpgid(child); e == nil && pgid == leader {
					_ = syscall.Kill(child, syscall.SIGKILL)
				}
				t.Fatal("child held session open")
			}
		})
	}
}
func TestUnixSearch(t *testing.T) {
	x := newTools(t)
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	t.Setenv("CODEX_DISABLE_EMBEDDED_RG", "")
	file := filepath.Join(x.Root, "a.txt")
	if err := os.WriteFile(file, []byte("match\n"), 0600); err != nil {
		t.Fatal(err)
	}
	check := func(want string) {
		got, err := x.Search(t.Context(), Object{"pattern": "match"})
		if err != nil || got != want {
			t.Fatal(got, err)
		}
	}
	check("a.txt:1:match")
	rg := filepath.Join(bin, "rg")
	if err := os.WriteFile(rg, []byte("#!/bin/sh\nprintf 'a.txt:1:match via rg\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	check("a.txt:1:match via rg")
	if err := os.WriteFile(rg, []byte("#!/bin/sh\nexit 2\n"), 0700); err != nil {
		t.Fatal(err)
	}
	check("a.txt:1:match")
}
func TestPatchKeepsExecutable(t *testing.T) {
	x := newTools(t)
	p := filepath.Join(x.Root, "script")
	if e := os.WriteFile(p, []byte("before\n"), 0755); e != nil {
		t.Fatal(e)
	}
	if _, e := x.Patch("*** Begin Patch\n*** Update File: script\n@@\n-before\n+after\n*** End Patch"); e != nil {
		t.Fatal(e)
	}
	if _, e := x.Patch("*** Begin Patch\n*** Update File: script\n*** Move to: renamed\n*** End Patch"); e != nil {
		t.Fatal(e)
	}
	st, e := os.Stat(filepath.Join(x.Root, "renamed"))
	if e != nil || st.Mode()&0100 == 0 {
		t.Fatal(st, e)
	}
}
