package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slim/internal/security"
	"slim/internal/tools"
	"sort"
	"strconv"
	"strings"
)

func gitEnv() []string {
	var env []string
	for _, kv := range security.Env() {
		key, _, _ := strings.Cut(kv, "=")
		if !strings.HasPrefix(strings.ToUpper(key), "GIT_") {
			env = append(env, kv)
		}
	}
	return append(env, "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
}

const NoChanges = "No changes to review."
const reviewLimit = 60000

type gitReader func(...string) (string, error)

func CollectReview(ctx context.Context, t *tools.Tools, base, commit string) (string, error) {
	if base != "" && commit != "" {
		return "", fmt.Errorf("choose --base or --commit")
	}
	git, err := exec.LookPath("git")
	_, stat := os.Stat(filepath.Join(Project(t.Root), ".git"))
	if err != nil || stat != nil {
		if base != "" || commit != "" {
			return "", fmt.Errorf("revision review needs Git and a repository")
		}
		return workspaceReview(t), nil
	}
	run := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, git, append([]string{"--no-pager", "--no-optional-locks", "-c", "core.fsmonitor=false", "-C", t.Root}, args...)...)
		cmd.Env = gitEnv()
		raw, e := cmd.Output()
		if e != nil {
			return "", fmt.Errorf("git %s: %w", args[0], e)
		}
		return string(raw), nil
	}
	return collectDiff(t, run, base, commit)
}
func collectDiff(t *tools.Tools, run gitReader, base, commit string) (string, error) {
	paths := []string{"--", "."}
	for _, name := range []string{".codex-clone/**", ".ssh/**", ".aws/**", ".gnupg/**", ".env", ".env.*", "auth.json", ".codex/config.toml", ".build/**"} {
		paths = append(paths, ":(exclude,icase,glob)**/"+name)
	}
	status, e := run(append([]string{"status", "--porcelain=v1", "-z", "--no-renames", "-uall"}, paths...)...)
	if e != nil {
		return "", e
	}
	flags := []string{"--no-ext-diff", "--no-textconv", "--no-color", "--relative", "--no-renames"}
	var args []string
	switch {
	case base != "", commit != "":
		ref := base
		if ref == "" {
			ref = commit
		}
		if strings.HasPrefix(ref, "-") || strings.ContainsAny(ref, "\n\r\x00") {
			return "", fmt.Errorf("invalid revision")
		}
		id, e := run("rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
		if e != nil {
			return "", fmt.Errorf("unknown revision %q: %w", ref, e)
		}
		id = strings.TrimSpace(id)
		if commit != "" {
			args = append(append([]string{"show", "--format="}, flags...), id)
		} else {
			ancestor, e := run("merge-base", id, "HEAD")
			if e != nil {
				return "", e
			}
			args = append(append([]string{"diff"}, flags...), strings.TrimSpace(ancestor))
		}
	default:
		args = append([]string{"diff"}, flags...)
		if _, err := run("rev-parse", "--verify", "HEAD"); err == nil {
			args = append(args, "HEAD")
		} else {
			staged, e := run(append(append([]string{"diff", "--cached"}, flags...), paths...)...)
			if e != nil {
				return "", e
			}
			changes, e := run(append(args, paths...)...)
			if e != nil {
				return "", e
			}
			return reviewText(t, status, staged+changes, true), nil
		}
	}
	diff, e := run(append(args, paths...)...)
	if e != nil {
		return "", e
	}
	return reviewText(t, status, diff, commit == ""), nil
}
func reviewText(t *tools.Tools, status, diff string, untracked bool) string {
	var body strings.Builder
	body.WriteString(clip(diff, reviewLimit+1))
	if untracked {
		for _, item := range strings.Split(status, "\x00") {
			if !strings.HasPrefix(item, "?? ") || body.Len() >= reviewLimit {
				continue
			}
			name := item[3:]
			if rel, e := filepath.Rel(t.Root, filepath.Join(Project(t.Root), filepath.FromSlash(name))); e == nil {
				name = filepath.ToSlash(rel)
			}
			file, e := t.Resolve(name)
			if e != nil {
				continue
			}
			info, e := os.Lstat(file)
			if e != nil || !info.Mode().IsRegular() {
				continue
			}
			b, e := preview(file, reviewLimit-body.Len())
			if e != nil || bytes.IndexByte(b, 0) >= 0 {
				continue
			}
			text := strings.TrimSuffix(string(b), "\n")
			fmt.Fprintf(&body, "\n--- /dev/null\n+++ b/%s\n@@ -0,0 +1,%d @@\n+%s\n", name, strings.Count(text, "\n")+1, strings.ReplaceAll(text, "\n", "\n+"))
		}
	}
	if strings.TrimSpace(body.String()) == "" {
		return ""
	}
	heading := ""
	if untracked {
		heading = "Git status:\n" + clip(strings.ReplaceAll(status, "\x00", "\n"), 4000)
	}
	result := heading + "\nGit diff:\n" + body.String()
	if len(result) > reviewLimit {
		result = clip(result, reviewLimit) + "\n[review diff truncated]"
	}
	return security.Redact(result)
}

// Review is the default workspace view for callers that do not select a revision.
func Review(ctx context.Context, t *tools.Tools) string {
	v, e := CollectReview(ctx, t, "", "")
	if e != nil {
		return e.Error()
	}
	if v == "" {
		return NoChanges
	}
	return v
}

type Finding struct {
	Priority string `json:"priority"`
	Path     string `json:"path"`
	Line     int    `json:"line"`
	Message  string `json:"message"`
}

// Preserve the model's verdict. Only reorder explicit findings with an
// actual file and line, never infer a location from free-form prose.
func reviewFindings(answer string) (string, []Finding) {
	findings := []Finding{}
	var notes []string
	for _, line := range strings.Split(answer, "\n") {
		text := strings.TrimSpace(line)
		loc, msg, ok := strings.Cut(text, " - ")
		colon := strings.LastIndex(loc, ":")
		if ok && colon > 5 && strings.HasPrefix(loc, "[P") && loc[2] >= '0' && loc[2] <= '3' && loc[3:5] == "] " {
			n, e := strconv.Atoi(loc[colon+1:])
			if e == nil && n > 0 {
				findings = append(findings, Finding{loc[1:3], loc[5:colon], n, msg})
				continue
			}
		}
		notes = append(notes, line)
	}
	if len(findings) == 0 {
		return answer, findings
	}
	sort.SliceStable(findings, func(i, j int) bool { return findings[i].Priority < findings[j].Priority })
	var out strings.Builder
	for _, v := range findings {
		fmt.Fprintf(&out, "[%s] %s:%d - %s\n", v.Priority, v.Path, v.Line, v.Message)
	}
	return strings.TrimSpace(out.String() + strings.Join(notes, "\n")), findings
}
func (a *Agent) EmptyReview() (string, error) {
	a.turn = rand.Text()
	for _, event := range []string{"thread.started", "turn.started", "item.started", "item.completed", "turn.completed"} {
		data := Object{}
		if strings.HasPrefix(event, "item.") {
			data["item_id"] = a.turn
		}
		if event == "item.completed" {
			data["item"] = Object{"type": "agent_message", "text": NoChanges}
		}
		if event == "turn.completed" {
			data["answer"] = NoChanges
			data["findings"] = []Finding{}
			data["usage"] = Object{"input_tokens": 0, "cached_input_tokens": 0, "output_tokens": 0}
		}
		if e := a.emit(event, data); e != nil {
			return "", e
		}
	}
	return NoChanges, nil
}
func (a *Agent) FailedReview(cause error) error {
	a.turn = rand.Text()
	for _, kind := range []string{"thread.started", "turn.started", "turn.failed"} {
		data := Object{}
		if kind == "turn.failed" {
			data["error"] = cause.Error()
		}
		if e := a.emit(kind, data); e != nil {
			return e
		}
	}
	return cause
}
