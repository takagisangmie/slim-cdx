package agent

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slim/internal/provider"
	"slim/internal/security"
	"slim/internal/tools"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

type Object = provider.Object
type Message = provider.Message
type Settings struct {
	PlanOnly bool     `json:"plan_only"`
	Model    string   `json:"model"`
	Provider string   `json:"provider"`
	Effort   string   `json:"effort"`
	Sandbox  string   `json:"sandbox"`
	Approval string   `json:"approval"`
	AddDirs  []string `json:"add_dirs"`
}
type Thread struct {
	Settings
	Goal       Goal                      `json:"goal"`
	Persistent bool                      `json:"persistent"`
	ID         string                    `json:"id"`
	Parent     string                    `json:"parent,omitempty"`
	Updated    time.Time                 `json:"updated"`
	Messages   []Message                 `json:"messages"`
	Checkpoint string                    `json:"checkpoint,omitempty"`
	Usage      map[string]provider.Usage `json:"usage"`
	Context    int                       `json:"context_tokens"`
}

func NewThread() *Thread { return &Thread{ID: rand.Text(), Usage: map[string]provider.Usage{}} }
func (t *Thread) Fork() *Thread {
	b, _ := json.Marshal(t)
	var v Thread
	json.Unmarshal(b, &v)
	// In-memory forks and rewind points can share immutable image payloads.
	for i, m := range t.Messages {
		for j, b := range m.Content {
			if b.Image != nil {
				v.Messages[i].Content[j] = b
			}
		}
	}
	v.Parent = t.ID
	v.ID = rand.Text()
	return &v
}
func (t *Thread) Total() provider.Usage {
	var v provider.Usage
	for _, u := range t.Usage {
		v.Input += u.Input
		v.Cached += u.Cached
		v.Output += u.Output
	}
	return v
}
func Windows(n int) (int, int) {
	if n <= 0 {
		n = 272000
	}
	return n * 9 / 10, n * 95 / 100
}
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
func (t *Thread) Compact(focus ...string) {
	if len(t.Messages) == 0 && strings.TrimSpace(strings.Join(focus, " ")) == "" {
		return
	}
	// Retain only the latest call with its results during long-running turns.
	// Preserve the original request separately so the handoff cannot lose the goal.
	end := len(t.Messages)
	var goal string
	if end >= 2 && len(t.Messages[end-1].Content) > 0 && t.Messages[end-1].Content[0].Type == "tool_result" {
		end -= 2
		for i := end - 1; i >= 0; i-- {
			if m := t.Messages[i]; m.Role == "user" && m.Plain() != "" {
				goal = m.Plain()
				break
			}
		}
	}
	var lines []string
	left := 10000
	for i := end - 1; i >= 0 && left > 0; i-- {
		m := t.Messages[i]
		s := m.Role + " " + m.Plain()
		for _, b := range m.Content {
			if b.Type == "tool_use" {
				s += " " + b.Name + " " + clip(tools.JSON(b.Input), 300)
			}
			if b.Type == "tool_result" {
				s += " result " + clip(b.Content, 350)
			}
		}
		s = clip(s, min(1200, left))
		left -= len(s)
		lines = append(lines, s)
	}
	var b strings.Builder
	if f := strings.TrimSpace(strings.Join(focus, " ")); f != "" {
		b.WriteString("Focus: " + clip(f, 500) + "\n")
		for i := end - 1; i >= 0 && b.Len() < 3000; i-- {
			for _, line := range strings.Split(t.Messages[i].Plain(), "\n") {
				if strings.Contains(strings.ToLower(line), strings.ToLower(f)) {
					b.WriteString(clip(line, 500) + "\n")
					if b.Len() >= 3000 {
						break
					}
				}
			}
		}
	}
	b.WriteString(clip(t.Checkpoint, 2000))
	for j := len(lines) - 1; j >= 0; j-- {
		b.WriteString("\n" + lines[j])
	}
	t.Checkpoint = b.String()
	t.Messages = t.Messages[end:]
	if goal != "" {
		t.Messages = append([]Message{provider.Text("user", goal)}, t.Messages...)
	}
	t.Context = 0
}
func ThreadPath(root, id, file string) (string, error) {
	if id == "" || strings.ContainsAny(id, "/\\:. ") || !filepath.IsLocal(id) {
		return "", fmt.Errorf("invalid thread id")
	}
	return security.Safe(root, filepath.Join(".codex-clone", "threads", id, file), true)
}
func (t *Thread) Save(root string) error {
	t.Updated = time.Now().UTC()
	p, e := ThreadPath(root, t.ID, "snapshot.json")
	if e != nil {
		return e
	}
	return tools.Atomic(p, []byte(security.Redact(tools.JSON(t))))
}
func Load(root, id string) (*Thread, error) {
	if id == "" || id == "--last" {
		all, e := Threads(root)
		if e != nil {
			return nil, e
		}
		if len(all) == 0 {
			return nil, fmt.Errorf("no threads")
		}
		return all[0], nil
	}
	path, e := ThreadPath(root, id, "snapshot.json")
	if e != nil {
		return nil, e
	}
	b, e := os.ReadFile(path)
	if e != nil {
		return nil, e
	}
	var t Thread
	if json.Unmarshal(b, &t) != nil || t.ID != id {
		return nil, fmt.Errorf("bad snapshot")
	}
	if t.Usage == nil {
		t.Usage = map[string]provider.Usage{}
	}
	return &t, nil
}
func Threads(root string) ([]*Thread, error) {
	dir, e := security.Safe(root, ".codex-clone/threads", true)
	if e != nil {
		return nil, e
	}
	entries, e := os.ReadDir(dir)
	if os.IsNotExist(e) {
		return []*Thread{}, nil
	}
	if e != nil {
		return nil, e
	}
	var all []*Thread
	for _, v := range entries {
		if v.IsDir() && v.Name() != "--last" {
			if t, e := Load(root, v.Name()); e == nil {
				all = append(all, t)
			}
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Updated.After(all[j].Updated) })
	return all, nil
}
func Instructions(root, cwd string, budget int) (string, bool) {
	if budget <= 0 {
		budget = 32768
	}
	var dirs []string
	if rel, e := filepath.Rel(root, cwd); e != nil || !filepath.IsLocal(rel) {
		return "", false
	}
	for d := cwd; ; d = filepath.Dir(d) {
		dirs = append(dirs, d)
		if strings.EqualFold(d, root) || filepath.Dir(d) == d {
			break
		}
	}
	var docs []string
	truncated := false
	// Allocate from the most specific scope first and emit in parent-first order.
	for _, d := range dirs {
		for _, name := range []string{"AGENTS.override.md", "AGENTS.md"} {
			path, e := security.Safe(root, filepath.Join(d, name), false)
			if e != nil {
				continue
			}
			data, e := preview(path, budget+1)
			if e != nil || len(strings.TrimSpace(string(data))) == 0 && len(data) <= budget {
				continue
			}
			if len(docs) > 0 {
				budget = max(0, budget-1)
			}
			if len(data) > budget {
				truncated = true
			}
			s := clip(string(data), budget)
			budget -= len(s)
			if len(s) > 0 {
				docs = append(docs, s)
			}
			break
		}
	}
	var b strings.Builder
	for i := len(docs) - 1; i >= 0; i-- {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(docs[i])
	}
	return b.String(), truncated
}
func Project(cwd string) string {
	for p := cwd; ; p = filepath.Dir(p) {
		if _, e := os.Stat(filepath.Join(p, ".git")); e == nil {
			return p
		}
		if p == filepath.Dir(p) {
			return cwd
		}
	}
}

type Skill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Path        string `json:"path"`
}

func preview(path string, n int) ([]byte, error) {
	f, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, int64(n)))
}
func Skills(root string) []Skill {
	home, _ := os.UserHomeDir()
	dirs := []string{filepath.Join(root, ".agents", "skills"), filepath.Join(root, ".codex", "skills"), filepath.Join(home, ".agents", "skills")}
	if override := os.Getenv("CODEX_SKILLS_DIR"); override != "" {
		dirs = filepath.SplitList(override)
	}
	skills := []Skill{}
	seen := map[string]bool{}
	for _, base := range dirs {
		entries, _ := os.ReadDir(base)
		for _, v := range entries {
			if !v.IsDir() {
				continue
			}
			path, e := security.Safe(base, filepath.Join(v.Name(), "SKILL.md"), false)
			if e != nil {
				continue
			}
			data, e := preview(path, 4096)
			if e != nil {
				continue
			}
			s := Skill{Name: v.Name(), Path: path}
			for i, line := range strings.Split(clip(string(data), 4096), "\n") {
				line = strings.TrimSpace(line)
				if i > 0 && line == "---" {
					break
				}
				k, v, _ := strings.Cut(line, ":")
				v = strings.Trim(strings.TrimSpace(v), "\"'")
				if k == "name" && v != "" {
					s.Name = v
				}
				if k == "description" {
					s.Description = clip(v, 240)
				}
			}
			if !seen[s.Name] {
				seen[s.Name] = true
				skills = append(skills, s)
			}
		}
	}
	return skills
}
