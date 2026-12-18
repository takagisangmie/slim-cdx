package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

type change struct {
	kind, path, to string
	body           []string
	line           int
}

func directive(s string) (string, string) {
	for _, k := range []string{"Add", "Delete", "Update"} {
		if p, ok := strings.CutPrefix(s, "*** "+k+" File: "); ok {
			return k, strings.TrimSpace(p)
		}
	}
	return "", ""
}
func parsePatch(raw string) ([]change, error) {
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(raw, "\r\n", "\n")), "\n")
	if len(lines) < 3 || lines[0] != "*** Begin Patch" || lines[len(lines)-1] != "*** End Patch" {
		return nil, fmt.Errorf("expected Begin/End Patch")
	}
	var out []change
	for i := 1; i < len(lines)-1; {
		kind, path := directive(lines[i])
		if path == "" {
			return nil, fmt.Errorf("expected file directive on line %d", i+1)
		}
		i++
		c := change{kind: kind, path: path}
		if kind == "Update" && strings.HasPrefix(lines[i], "*** Move to: ") {
			c.to = strings.TrimSpace(strings.TrimPrefix(lines[i], "*** Move to: "))
			if c.to == "" {
				return nil, fmt.Errorf("missing destination at patch line %d", i+1)
			}
			i++
		}
		start := i
		for i < len(lines)-1 {
			if k, _ := directive(lines[i]); k != "" {
				break
			}
			i++
		}
		c.body = lines[start:i]
		c.line = start + 1
		if kind == "Update" && c.to == "" && len(c.body) == 0 {
			return nil, fmt.Errorf("%s: empty update at patch line %d", path, c.line)
		}
		if kind == "Delete" && len(c.body) > 0 {
			return nil, fmt.Errorf("unexpected delete body")
		}
		out = append(out, c)
	}
	return out, nil
}
func locate(src, want []string, start int, eof bool) int {
	if len(want) == 0 {
		return len(src)
	}
	if eof {
		start = max(start, len(src)-len(want))
	}
	for _, norm := range []func(string) string{func(x string) string { return x }, func(x string) string { return strings.TrimRight(x, " \t") }, strings.TrimSpace} {
		for n := start; n+len(want) <= len(src); n++ {
			good := true
			for j, v := range want {
				if norm(src[n+j]) != norm(v) {
					good = false
					break
				}
			}
			if good {
				return n
			}
		}
	}
	return -1
}
func edit(data string, body []string, first int, diff *strings.Builder) (string, error) {
	type fragment struct{ text, eol string }
	var src, out []fragment
	var lines []string
	crlf, lf := 0, 0
	for rest := data; rest != ""; {
		line, tail, terminated := strings.Cut(rest, "\n")
		rest = tail
		eol := ""
		if terminated {
			if strings.HasSuffix(line, "\r") {
				line = strings.TrimSuffix(line, "\r")
				eol = "\r\n"
				crlf++
			} else {
				eol = "\n"
				lf++
			}
		}
		src = append(src, fragment{line, eol})
		lines = append(lines, line)
	}
	sep := "\n"
	if crlf > lf {
		sep = "\r\n"
	}
	cursor := 0
	for i := 0; i < len(body); {
		anchored := false
		if strings.HasPrefix(body[i], "@@") {
			anchor := strings.TrimSpace(body[i][2:])
			i++
			if anchor != "" && !strings.HasPrefix(anchor, "-") {
				anchored = true
				idx := locate(lines, []string{anchor}, cursor, false)
				if idx < 0 {
					return "", fmt.Errorf("patch line %d, source line %d: missing anchor %q", first+i-1, cursor+1, anchor)
				}
				out = append(out, src[cursor:idx+1]...)
				cursor = idx + 1
			}
		}
		var before []string
		eof := false
		changed := false
		start := i
		for i < len(body) && !strings.HasPrefix(body[i], "@@") {
			l := body[i]
			i++
			if l == "*** End of File" {
				eof = true
				break
			}
			if l == "" {
				l = " "
			}
			switch l[0] {
			case ' ', '-':
				before = append(before, l[1:])
				if l[0] == '-' {
					changed = true
				}
			case '+':
				changed = true
			default:
				return "", fmt.Errorf("patch line %d: bad hunk line %q", first+i-1, l)
			}
		}
		if i == start || !changed {
			return "", fmt.Errorf("patch line %d: empty hunk", first+start)
		}
		n := locate(lines, before, cursor, eof)
		if anchored && len(before) == 0 && !eof {
			n = cursor
		}
		if n < 0 {
			return "", fmt.Errorf("patch line %d, source line %d: context mismatch, expected %q", first+start, cursor+1, strings.Join(before[:min(3, len(before))], "\\n"))
		}
		out = append(out, src[cursor:n]...)
		// A fuzzy match must not rewrite unrelated whitespace in context lines.
		pos := n
		var removed []string
		newStart := len(out)
		var hunk strings.Builder
		for _, l := range body[start:i] {
			if l == "" {
				l = " "
			}
			if diff != nil && l[0] != '*' {
				if l[0] == '+' {
					hunk.WriteString(l + "\n")
				} else {
					hunk.WriteByte(l[0])
					hunk.WriteString(lines[pos] + "\n")
				}
			}
			switch l[0] {
			case ' ':
				out = append(out, src[pos])
				removed = nil
				pos++
			case '-':
				removed = append(removed, src[pos].eol)
				pos++
			case '+':
				eol := sep
				if pos > 0 && src[pos-1].eol != "" {
					eol = src[pos-1].eol
				} else if pos < len(src) && src[pos].eol != "" {
					eol = src[pos].eol
				}
				if len(removed) > 0 {
					if removed[0] != "" {
						eol = removed[0]
					}
					removed = removed[1:]
				}
				out = append(out, fragment{l[1:], eol})
			}
		}
		if diff != nil {
			oldN, newN := len(before), len(out)-newStart
			fmt.Fprintf(diff, "@@ -%d,%d +%d,%d @@\n%s", n+min(oldN, 1), oldN, newStart+min(newN, 1), newN, hunk.String())
		}
		cursor = n + len(before)
	}
	out = append(out, src[cursor:]...)
	if len(out) == 0 {
		return "", nil
	}
	var result strings.Builder
	for i, line := range out {
		result.WriteString(line.text)
		if i == len(out)-1 && len(src) > 0 && src[len(src)-1].eol == "" {
			break
		}
		if line.eol == "" {
			line.eol = sep
		}
		result.WriteString(line.eol)
	}
	return result.String(), nil
}

// All source and destination checks precede the first replacement. On
// commit errors, restore the originals in reverse order.
func (t *Tools) Patch(raw string) (string, error) {
	if t.Mode == "read-only" || t.PlanOnly {
		return "", fmt.Errorf("read-only sandbox")
	}
	ops, e := parsePatch(raw)
	if e != nil {
		return "", e
	}

	var writes []replacement
	var log strings.Builder
	var diff *strings.Builder
	if t.ShowDiff != nil {
		diff = &strings.Builder{}
	}
	used := map[string]bool{}
	check := func(p string) (string, error) {
		f, e := t.Resolve(p)
		if e != nil {
			return "", e
		}
		if e = checkWrite(f); e != nil {
			return "", e
		}
		k := f
		if runtime.GOOS != "linux" {
			k = strings.ToLower(k)
		}
		if used[k] {
			return "", fmt.Errorf("duplicate patch target %s", p)
		}
		used[k] = true
		return f, nil
	}
	for _, op := range ops {
		f, e := check(op.path)
		if e != nil {
			return "", e
		}
		w := replacement{path: f}
		if diff != nil {
			from, to := "a/"+op.path, "b/"+op.path
			if op.kind == "Add" {
				from = "/dev/null"
			}
			if op.kind == "Delete" {
				to = "/dev/null"
			}
			if op.to != "" {
				to = "b/" + op.to
			}
			fmt.Fprintf(diff, "--- %s\n+++ %s\n", from, to)
		}
		if op.kind == "Add" {
			if _, e = os.Lstat(f); !os.IsNotExist(e) {
				return "", fmt.Errorf("file exists or inaccessible: %s", op.path)
			}
			var b strings.Builder
			for j, line := range op.body {
				if !strings.HasPrefix(line, "+") {
					return "", fmt.Errorf("%s: patch line %d: add lines need +", op.path, op.line+j)
				}
				b.WriteString(line[1:] + "\n")
			}
			w.new = []byte(b.String())
		} else {
			st, err := os.Stat(f)
			if err != nil {
				return "", err
			}
			if !st.Mode().IsRegular() {
				return "", fmt.Errorf("%s: regular file required", op.path)
			}
			w.mode = st.Mode().Perm()
			w.original = w.mode
			w.old, e = os.ReadFile(f)
			if e != nil {
				return "", e
			}
			w.exists = true
			if op.kind == "Delete" {
				w.remove = true
			} else {
				w.new = w.old
				if len(op.body) > 0 {
					v, e := edit(string(w.old), op.body, op.line, diff)
					if e != nil {
						return "", fmt.Errorf("%s: %w", op.path, e)
					}
					w.new = []byte(v)
				}
				if op.to != "" {
					dest, e := check(op.to)
					if e != nil {
						return "", e
					}
					if _, e = os.Lstat(dest); !os.IsNotExist(e) {
						return "", fmt.Errorf("move destination exists")
					}
					writes = append(writes, replacement{path: dest, new: w.new, mode: w.mode})
					w.remove = true
				}
			}
		}
		writes = append(writes, w)
		plus, minus := 0, 0
		for _, l := range op.body {
			if strings.HasPrefix(l, "+") {
				plus++
			} else if strings.HasPrefix(l, "-") {
				minus++
			}
		}
		if op.kind == "Delete" && len(w.old) > 0 {
			minus = strings.Count(string(w.old), "\n")
			if w.old[len(w.old)-1] != '\n' {
				minus++
			}
		}
		if diff != nil {
			switch op.kind {
			case "Add":
				fmt.Fprintf(diff, "@@ -0,0 +1,%d @@\n", plus)
				for _, l := range op.body {
					diff.WriteString(l + "\n")
				}
			case "Delete":
				fmt.Fprintf(diff, "@@ -1,%d +0,0 @@\n", minus)
				if minus > 0 {
					for line := range strings.SplitSeq(strings.TrimSuffix(string(w.old), "\n"), "\n") {
						diff.WriteString("-" + strings.TrimSuffix(line, "\r") + "\n")
					}
				}
			}
		}
		name := op.path
		if op.to != "" {
			name += " -> " + op.to
		}
		fmt.Fprintf(&log, "%s %s +%d/-%d\n", op.kind, name, plus, minus)
	}
	for name := range used {
		for dir := filepath.Dir(name); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
			if used[dir] {
				return "", fmt.Errorf("file cannot also be a parent directory: %s", dir)
			}
		}
	}
	if e = commit(writes); e != nil {
		return "", e
	}
	for _, w := range writes {
		t.record(w)
	}
	if diff != nil {
		t.ShowDiff(diff.String())
	}
	return log.String(), nil
}

type replacement struct {
	path           string
	old, new       []byte
	exists, remove bool
	mode, original os.FileMode
}

func commit(writes []replacement) error {
	var e error
	for i, w := range writes {
		if w.remove {
			e = os.Remove(w.path)
		} else {
			e = atomicFile(w.path, w.new, w.mode)
		}
		if e != nil {
			for j := i - 1; j >= 0; j-- {
				v := writes[j]
				var undo error
				if v.exists {
					undo = atomicFile(v.path, v.old, v.original)
				} else {
					undo = os.Remove(v.path)
				}
				if undo != nil {
					e = fmt.Errorf("%w; rollback failed: %v", e, undo)
				}
			}
			return e
		}
	}
	return nil
}
func (t *Tools) Writable(path string) (string, error) {
	if t.PlanOnly || t.Mode == "read-only" {
		return "", fmt.Errorf("file writes disabled")
	}
	p, e := t.Resolve(path)
	if e != nil {
		return "", e
	}
	return p, checkWrite(p)
}
func checkWrite(path string) error {
	parts := strings.Split(strings.ToLower(filepath.ToSlash(path)), "/")
	for i, part := range parts {
		if part == ".codex" && i+1 < len(parts) && (parts[i+1] == "config.toml" || parts[i+1] == "rules") {
			return fmt.Errorf("protected configuration path: %s", path)
		}
	}
	return nil
}
func Atomic(path string, b []byte) error { return atomicFile(path, b, 0) }

func atomicFile(path string, b []byte, mode os.FileMode) error {
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(path), ".write-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	// Retain Unix executable bits on replaced scripts.
	if runtime.GOOS != "windows" && mode != 0 {
		if e = f.Chmod(mode); e != nil {
			f.Close()
			return e
		}
	}
	_, e = f.Write(b)
	ce := f.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	return os.Rename(f.Name(), path)
}
