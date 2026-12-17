package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slim/internal/overlay"
	"slim/internal/provider"
	"slim/internal/security"
	"strconv"
	"strings"
)

type Object = provider.Object
type Tools struct {
	ShowDiff    func(string)
	AllowFetch  bool
	Tracking    Changes
	Root, Mode  string
	Extra       []string
	PlanOnly    bool
	Plan        []any
	Explanation string
	Sessions    Sessions
	Ask         func(string) (string, error)
	Approve     func(string) bool
}

func Str(a Object, k string) string { s, _ := a[k].(string); return s }
func Num(a Object, k string, d int) int {
	switch n := a[k].(type) {
	case float64:
		return int(n)
	case int:
		return n
	case string:
		if v, e := strconv.Atoi(n); e == nil {
			return v
		}
	}
	return d
}
func JSON(x any) string { b, _ := json.Marshal(x); return string(b) }
func Spec(name, description, fields string) provider.Tool {
	props := Object{}
	required := []string{}
	for _, field := range strings.Fields(fields) {
		key, kind, _ := strings.Cut(field, ":")
		if kind == "" {
			kind = "string"
		}
		if strings.HasSuffix(key, "?") {
			key = strings.TrimSuffix(key, "?")
		} else {
			required = append(required, key)
		}
		prop := Object{"type": kind}
		if kind == "array" {
			prop["items"] = Object{"type": "object"}
		}
		props[key] = prop
	}
	return provider.Tool{Name: name, Description: description, Schema: Object{"type": "object", "properties": props, "required": required, "additionalProperties": false}}
}
func (t *Tools) Specs() []provider.Tool {
	desc := []provider.Tool{
		Spec("view_image", "Inspect image.", "path"),
		Spec("read_file", "Read lines from 1.", "path offset?:integer limit?:integer"),
		Spec("list_directory", "List entries.", "path? offset?:integer limit?:integer"),
		Spec("search_files", "Regex search.", "pattern path? glob? limit?:integer offset?:integer"),
		Spec("exec_command", "Run "+shellDescription+". Poll session_id with write_stdin.", "cmd workdir? sandbox_permissions? yield_time_ms?:integer max_output_tokens?:integer"),
		Spec("write_stdin", "Send input or poll.", "session_id:integer chars? yield_time_ms?:integer max_output_tokens?:integer"),
		Spec("update_plan", "{step,status}: pending, in_progress, completed.", "plan:array explanation?"),
		Spec("request_user_input", "Ask {id,question,options:[{label}]}.", "questions:array")}
	if t.Mode != "read-only" && !t.PlanOnly {
		desc = append(desc, Spec("write_file", "Write whole file.", "path content"), Spec("apply_patch", "*** Begin Patch, *** Add/Delete/Update File: path, optional *** Move to: path, @@ hunks (space/-/+), *** End Patch.", "patch"))
	}
	if t.canFetch() {
		desc = append(desc, Spec("fetch_url", "Read public URL.", "url"))
	}
	return desc
}
func (t *Tools) Resolve(p string) (string, error) {
	path, e := security.Safe(t.Root, p, false)
	if e == nil {
		return path, nil
	}
	if filepath.IsAbs(p) {
		// An extra root is a grant outside the workspace. It must never undo
		// a denial within it, or hide a protected ancestor of another grant.
		if rel, err := filepath.Rel(t.Root, p); err == nil && filepath.IsLocal(rel) {
			return "", e
		}
		for _, dir := range t.Extra {
			if security.ProtectedRoot(dir) {
				continue
			}
			if q, err := security.Safe(dir, p, false); err == nil {
				return q, nil
			}
		}
	}
	return "", e
}
func page(a Object) (int, int) {
	return min(10000000, max(1, Num(a, "offset", Num(a, "start_line", 1)))), min(3000, max(1, Num(a, "limit", 200)))
}
func (t *Tools) Read(path string, offset, limit int) (string, error) {
	p, e := t.Resolve(path)
	if e != nil {
		rel := filepath.ToSlash(filepath.Clean(path))
		if !strings.HasPrefix(rel, ".codex-clone/output/exec-") || strings.Contains(strings.TrimPrefix(rel, ".codex-clone/output/"), "/") {
			return "", e
		}
		p, e = security.Safe(t.Root, rel, true)
		if e != nil {
			return "", e
		}
	}
	f, e := os.Open(p)
	if e != nil {
		return "", e
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 65536), 16<<20)
	var b strings.Builder
	for i := 1; i < offset+limit && sc.Scan(); i++ {
		if i >= offset {
			fmt.Fprintf(&b, "%d: %s\n", i, sc.Text())
		}
	}
	return b.String(), sc.Err()
}
func (t *Tools) List(path string, offset, limit int) (string, error) {
	p, e := t.Resolve(path)
	if e != nil {
		return "", e
	}
	entries, e := os.ReadDir(p)
	if e != nil {
		return "", e
	}
	var out []string
	for _, v := range entries {
		if _, e = t.Resolve(filepath.Join(p, v.Name())); e != nil {
			continue
		}
		name := v.Name()
		if v.IsDir() {
			name += "/"
		}
		out = append(out, name)
	}
	return strings.Join(out[min(offset-1, len(out)):min(offset-1+limit, len(out))], "\n"), nil
}
func (t *Tools) Search(ctx context.Context, a Object) (string, error) {
	root, e := t.Resolve(Str(a, "path"))
	if e != nil {
		return "", e
	}
	pat := Str(a, "pattern")
	re, e := regexp.Compile(pat)
	if e != nil {
		return "", e
	}
	glob := Str(a, "glob")
	if glob == "" {
		glob = Str(a, "include")
	}
	offset, limit := page(a)
	var files []string
	e = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		if _, err = t.Resolve(p); err != nil || d.Name() == ".build" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if glob != "" {
			if match, e := filepath.Match(glob, d.Name()); e != nil || !match {
				return e
			}
		}
		files = append(files, p)
		return nil
	})
	if e != nil {
		return "", e
	}
	var lines []string
	rg, _ := overlay.SearchBinary()
	for i := 0; i < len(files); {
		if e = ctx.Err(); e != nil {
			return "", e
		}
		// Pass only vetted files to rg. Keep well below the Windows command line limit.
		if rg != "" {
			end := i
			for size := len(pat); end < len(files) && end-i < 96 && size+len(files[end])+4 < 12000; end++ {
				size += len(files[end]) + 4
			}
			if end > i {
				args := []string{"--no-config", "--sort", "path", "--no-heading", "-n", "--with-filename", "--color=never", "-m", strconv.Itoa(offset + limit), "--", pat}
				cmd := exec.CommandContext(ctx, rg, append(args, files[i:end]...)...)
				cmd.Env = security.Env()
				data, err := cmd.Output()
				var exit *exec.ExitError
				if err == nil || (errors.As(err, &exit) && exit.ExitCode() == 1) {
					for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
						if line == "" {
							continue
						}
						lines = append(lines, strings.TrimPrefix(line, t.Root+string(filepath.Separator)))
						if len(lines) >= offset+limit-1 {
							break
						}
					}
					if len(lines) >= offset+limit-1 {
						break
					}
					i = end
					continue
				}
				rg = ""
			}
		}
		p := files[i]
		i++
		rel, _ := filepath.Rel(t.Root, p)
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 65536), 4<<20)
		for i := 1; sc.Scan(); i++ {
			line := sc.Text()
			if strings.IndexByte(line, 0) >= 0 {
				break
			}
			if re.MatchString(line) {
				lines = append(lines, fmt.Sprintf("%s:%d:%s", rel, i, line))
				if len(lines) >= offset+limit-1 {
					break
				}
			}
		}
		f.Close()
		if len(lines) >= offset+limit-1 {
			break
		}
	}
	return strings.Join(lines[min(offset-1, len(lines)):min(offset+limit-1, len(lines))], "\n"), nil
}
func (t *Tools) Update(a Object) (string, error) {
	if t.PlanOnly {
		return "", fmt.Errorf("update_plan is unavailable in Plan mode")
	}
	plan, ok := a["plan"].([]any)
	if !ok {
		return "", fmt.Errorf("plan array required")
	}
	count := 0
	for _, v := range plan {
		obj, _ := v.(Object)
		if Str(obj, "step") == "" {
			return "", fmt.Errorf("step required")
		}
		switch Str(obj, "status") {
		case "pending", "completed":
		case "in_progress":
			count++
		default:
			return "", fmt.Errorf("invalid status")
		}
	}
	if count > 1 {
		return "", fmt.Errorf("only one in_progress step is allowed")
	}
	t.Plan = plan
	t.Explanation = Str(a, "explanation")
	return JSON(Object{"explanation": t.Explanation, "plan": plan}), nil
}
func LiteralCommand(line string) bool {
	if strings.ContainsAny(line, ";&|\n\r$<>\x60(){}") {
		return false
	}
	op, _, _ := strings.Cut(strings.TrimSpace(line), " ")
	switch strings.ToLower(op) {
	case "echo", "pwd", "cat", "type", "ls", "dir":
		return true
	}
	return false
}
func (t *Tools) Run(ctx context.Context, name string, a Object) (string, error) {
	return t.RunWithPolicy(ctx, name, a, "on-request", false)
}
func (t *Tools) RunWithPolicy(ctx context.Context, name string, a Object, approval string, approved bool) (string, error) {
	path := Str(a, "path")
	if path == "" {
		path = Str(a, "file_path")
	}
	if path == "" {
		path = Str(a, "dir_path")
	}
	off, lim := page(a)
	switch name {
	case "fetch_url":
		return t.Fetch(ctx, Str(a, "url"))
	case "write_file":
		if t.Mode == "read-only" || t.PlanOnly {
			return "", fmt.Errorf("file writes disabled")
		}
		content, ok := a["content"].(string)
		if path == "" || !ok {
			return "", fmt.Errorf("write_file needs a path and string content")
		}
		target, err := t.Resolve(path)
		if err != nil {
			return "", err
		}
		var mode os.FileMode
		if info, err := os.Lstat(target); err == nil {
			if !info.Mode().IsRegular() {
				return "", fmt.Errorf("expected a regular file")
			}
			mode = info.Mode().Perm()
		} else if !os.IsNotExist(err) {
			return "", err
		}
		if err = checkWrite(target); err != nil {
			return "", err
		}
		w := replacement{path: target, new: []byte(content), mode: mode, original: mode}
		if t.Tracking != nil {
			w.old, err = os.ReadFile(target)
			if err != nil && !os.IsNotExist(err) {
				return "", err
			}
			w.exists = err == nil
		}
		if err = atomicFile(target, w.new, mode); err != nil {
			return "", err
		}
		t.record(w)
		return fmt.Sprintf("Wrote %d bytes to %s", len(content), path), nil
	case "apply_patch":
		if t.PlanOnly {
			return "", fmt.Errorf("Plan mode")
		}
		patch := Str(a, "patch")
		if patch == "" {
			patch = Str(a, "input")
		}
		return t.Patch(patch)
	case "read_file":
		return t.Read(path, off, lim)
	case "list_directory":
		return t.List(path, off, lim)
	case "search_files":
		return t.Search(ctx, a)
	case "update_plan":
		return t.Update(a)
	case "request_user_input":
		if t.Ask == nil {
			return "", fmt.Errorf("interactive terminal required")
		}
		qs, _ := a["questions"].([]any)
		answers := Object{}
		for _, q := range qs {
			v, _ := q.(Object)
			s, e := t.Ask(Str(v, "question") + " " + JSON(v["options"]))
			if e != nil {
				return "", e
			}
			answers[Str(v, "id")] = s
		}
		return JSON(answers), nil
	case "exec_command", "write_stdin":
		id := Num(a, "session_id", 0)
		var e error
		if name == "write_stdin" && (t.Mode == "read-only" || t.PlanOnly) && Str(a, "chars") != "" {
			return "", fmt.Errorf("session input disabled")
		}
		if name == "exec_command" {
			dir, e := t.Resolve(Str(a, "workdir"))
			if e != nil {
				return "", e
			}
			line := Str(a, "cmd")
			if line == "" {
				return "", fmt.Errorf("cmd required")
			}
			if t.Mode != "danger-full-access" || t.PlanOnly {
				// Only on-request may ask to bypass the literal interpreter up front.
				escalate := approval == "on-request" && Str(a, "sandbox_permissions") == "require_escalated"
				op, arg, _ := strings.Cut(strings.TrimSpace(line), " ")
				arg = strings.Trim(arg, " \"'")
				var s string
				safe := !escalate && LiteralCommand(line)
				if safe {
					switch strings.ToLower(op) {
					case "pwd":
						s = dir
					case "echo":
						s = arg + "\n"
					case "ls", "dir":
						s, e = t.List(filepath.Join(dir, arg), off, lim)
					case "cat", "type":
						s, e = t.Read(filepath.Join(dir, arg), off, lim)
					default:
						safe = false
					}
				}
				if safe {
					return JSON(Object{"output": s, "exit_code": 0}), e
				}
				msg := "Run unrestricted shell in " + dir + "? " + line
				if approval == "on-failure" {
					msg = "Restricted execution unavailable. " + msg
				}
				if t.PlanOnly || t.Mode == "read-only" {
					return "", fmt.Errorf("read-only shell supports literal pwd, ls, cat, echo")
				}
				if approval == "never" || !approved && (t.Approve == nil || !t.Approve(msg)) {
					return "", fmt.Errorf("unrestricted shell requires approval")
				}
			}
			if t.Tracking != nil {
				defer t.trackShell()()
			}
			id, e = t.Sessions.Start(ctx, line, dir)
			if e != nil {
				return "", e
			}
		}
		if name == "write_stdin" && t.Tracking != nil {
			defer t.trackShell()()
		}
		result, e := t.Poll(ctx, id, Str(a, "chars"), Num(a, "yield_time_ms", 1000), Num(a, "max_output_tokens", 4096))
		return JSON(result), e
	}
	return "", fmt.Errorf("unknown tool: %s", name)
}
