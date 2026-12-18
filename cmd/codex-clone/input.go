package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slim/internal/security"
	"slim/internal/tools"
	"strings"
	"unicode"
)

const commands = "/help /exit /approvals /sandbox /mcp /cost /clear /fork /resume /rewind /config /status /goal /persistent /model /effort /plan /compact /diff /usage /agents /skills /login /init /review /export /history /branches /statusbar"

func references(s string) ([]string, error) {
	in := []rune(s)
	var paths []string
	quotes := map[rune]rune{'"': '"', '\'': '\'', '“': '”', '‘': '’', '「': '」', '『': '』'}
	const punctuation = ",;:!?，。；：！？、)]}）】"
	for i := 0; i < len(in); {
		if in[i] != '@' || i+1 == len(in) || i > 0 && !unicode.IsSpace(in[i-1]) && !strings.ContainsRune(punctuation+"([{（【", in[i-1]) {
			i++
			continue
		}
		i++
		quote := quotes[in[i]]
		if quote != 0 {
			i++
		}
		var path strings.Builder
		closed := quote == 0
		for i < len(in) {
			c := in[i]
			if quote == 0 && unicode.IsSpace(c) {
				break
			}
			i++
			if quote != 0 && c == quote {
				closed = true
				break
			}
			if c == '\\' && i < len(in) && (in[i] == quote || in[i] == '\\' || quote == 0 && unicode.IsSpace(in[i])) {
				c = in[i]
				i++
			}
			path.WriteRune(c)
		}
		if !closed {
			return nil, fmt.Errorf("unclosed quoted @file")
		}
		name := path.String()
		if quote == 0 {
			name = strings.TrimRight(name, punctuation)
		}
		if name != "" {
			paths = append(paths, name)
		}
	}
	return paths, nil
}

func complete(t *tools.Tools, line string) string {
	var matches []string
	start := 0
	if strings.HasPrefix(line, "/") && !strings.Contains(line, " ") {
		for _, s := range strings.Fields(commands) {
			if strings.HasPrefix(s, line) {
				matches = append(matches, s)
			}
		}
	} else {
		start = strings.LastIndex(line, "@")
		if start < 0 || start > 0 && line[start-1] != ' ' {
			return line
		}
		name := strings.TrimLeft(line[start+1:], "\"'")
		dir, base := filepath.Split(name)
		p, e := t.Resolve(dir)
		if e != nil {
			return line
		}
		files, e := os.ReadDir(p)
		if e != nil {
			return line
		}
		for _, f := range files {
			if !strings.HasPrefix(f.Name(), base) {
				continue
			}
			path := dir + f.Name()
			if _, e := t.Resolve(path); e != nil {
				continue
			}
			if f.IsDir() {
				path += "/"
			}
			matches = append(matches, path)
		}
	}
	if len(matches) == 0 {
		return line
	}
	prefix := []rune(matches[0])
	for _, s := range matches[1:] {
		for !strings.HasPrefix(s, string(prefix)) {
			prefix = prefix[:len(prefix)-1]
		}
	}
	text := string(prefix)
	if line[start] == '@' {
		if strings.ContainsAny(text, " \t\"") {
			text = "\"" + strings.ReplaceAll(text, "\"", "\\\"") + "\""
		}
		text = "@" + text
	}
	return line[:start] + text
}

// Raw input is scoped to the main prompt. Approvals and secret input retain
// the normal console discipline. Paste payload never invokes key bindings.
func promptReader(r *bufio.Reader, t *tools.Tools, fallback func(string) (string, error), jsonMode bool) func(string) (string, error) {
	return func(q string) (string, error) {
		if jsonMode || !strings.HasSuffix(q, "codex>") {
			return fallback(q)
		}
		ok, restore := enableANSI(os.Stderr)
		defer restore()
		if !ok {
			return fallback(q)
		}
		reset, ok := security.PromptMode()
		if !ok {
			return fallback(q)
		}
		defer reset()
		fmt.Fprint(os.Stderr, "\x1b[?2004h", plain(security.Redact(q)), " ")
		defer fmt.Fprint(os.Stderr, "\x1b[?2004l\n")
		return readPrompt(r, os.Stderr, t)
	}
}

func readPrompt(r *bufio.Reader, out io.Writer, t *tools.Tools) (string, error) {
	var line []rune
	paste, cr := false, false
	bracketed := false
	for {
		c, _, e := r.ReadRune()
		if e != nil {
			if paste {
				return "", fmt.Errorf("incomplete bracketed paste")
			}
			if e == io.EOF && len(line) > 0 {
				return strings.TrimSpace(string(line)), nil
			}
			return "", e
		}
		if c == '\x1b' {
			x, _, err := r.ReadRune()
			if err != nil {
				return "", err
			}
			if x != '[' {
				continue
			}
			var seq strings.Builder
			for seq.Len() < 32 {
				n, _, err := r.ReadRune()
				if err != nil {
					return "", err
				}
				seq.WriteRune(n)
				if n >= 0x40 && n <= 0x7e {
					break
				}
			}
			switch seq.String() {
			case "200~":
				paste = true
				bracketed = true
			case "201~":
				paste = false
			}
			cr = false
			continue
		}
		if c == '\n' && cr {
			cr = false
			continue
		}
		cr = c == '\r'
		if cr {
			c = '\n'
		}
		if !paste {
			switch c {
			case '\n':
				if cr && r.Buffered() > 0 {
					if b, _ := r.Peek(1); len(b) > 0 && b[0] == '\n' {
						r.Discard(1)
					}
				}
				// ConPTY versions that consume the CSI boundaries still queue
				// the pasted CR and text together. Never use this heuristic on pipes.
				if !bracketed && out == os.Stderr && pendingPaste(r.Buffered()) {
					break
				}
				return strings.TrimSpace(string(line)), nil
			case '\x04':
				return "", io.EOF
			case '\x7f', '\b':
				if len(line) > 0 {
					line = line[:len(line)-1]
					fmt.Fprint(out, "\b \b")
				}
				continue
			case '\t':
				if next := complete(t, string(line)); next != string(line) {
					fmt.Fprint(out, strings.Repeat("\b \b", len(line)), plain(next))
					line = []rune(next)
				}
				continue
			}
		}
		if unicode.IsControl(c) && c != '\n' && c != '\t' {
			continue
		}
		line = append(line, c)
		fmt.Fprint(out, string(c))
	}
}

func nearest(k string) string {
	best, score := "/help", 4
	for _, v := range strings.Fields(commands) {
		d := make([]int, len(v)+1)
		for j := range d {
			d[j] = j
		}
		for i, c := range k {
			prev := d[0]
			d[0] = i + 1
			for j, b := range v {
				cost := 1
				if c == b {
					cost = 0
				}
				prev, d[j+1] = d[j+1], min(d[j]+1, d[j+1]+1, prev+cost)
			}
		}
		if d[len(v)] < score {
			score = d[len(v)]
			best = v
		}
	}
	return best
}
