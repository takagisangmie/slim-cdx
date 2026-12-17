package agent

import (
	"bytes"
	"compress/zlib"
	"crypto/sha1"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slim/internal/tools"
	"strings"
	"testing"
)

// Construct a tiny read-only fixture without invoking porcelain to create
// commits or modifying the caller's repository, index or global Git config.
func reviewRepo(t *testing.T) *tools.Tools {
	t.Helper()
	root := t.TempDir()
	meta := filepath.Join(root, ".git")
	object := func(kind, body string) string {
		raw := []byte(fmt.Sprintf("%s %d\x00%s", kind, len(body), body))
		hash := sha1.Sum(raw)
		var b bytes.Buffer
		w := zlib.NewWriter(&b)
		w.Write(raw)
		w.Close()
		put(t, filepath.Join(meta, "objects", fmt.Sprintf("%x", hash[:1]), fmt.Sprintf("%x", hash[1:])), b.String())
		return string(hash[:])
	}
	blob := object("blob", "before\n")
	tree := object("tree", "100644 cart.txt\x00"+blob)
	revision := object("commit", fmt.Sprintf("tree %x\nauthor test <local@example.org> 1700000000 +0000\ncommitter test <local@example.org> 1700000000 +0000\n\nfixture\n", tree))
	put(t, filepath.Join(meta, "refs/heads/main"), fmt.Sprintf("%x\n", revision))
	put(t, filepath.Join(meta, "HEAD"), "ref: refs/heads/main\n")
	put(t, filepath.Join(root, "cart.txt"), "after\n")
	put(t, filepath.Join(root, ".env"), "sensitive")
	return &tools.Tools{Root: root, Mode: "read-only"}
}
func TestReviewTargets(t *testing.T) {
	x := reviewRepo(t)
	for _, scope := range []string{"uncommitted", "base", "commit"} {
		var calls []string
		run := func(args ...string) (string, error) {
			calls = append(calls, strings.Join(args, " "))
			switch args[0] {
			case "status":
				return " M cart.txt\x00?? new.txt\x00", nil
			case "rev-parse":
				return "abc\n", nil
			case "merge-base":
				return "base123\n", nil
			case "diff", "show":
				return "@@ -1 +1 @@\n-before\n+after", nil
			}
			return "", fmt.Errorf("unexpected args")
		}
		put(t, filepath.Join(x.Root, "new.txt"), "untracked")
		base, commit, want := "", "", "HEAD -- ."
		if scope == "base" {
			base, want = "main", "base123 -- ."
		}
		if scope == "commit" {
			commit, want = "abc", "show --format="
		}
		got, e := collectDiff(x, run, base, commit)
		if e != nil || !strings.Contains(got, "+after") || !strings.Contains(strings.Join(calls, "\n"), want) || strings.Contains(got, "untracked") != (scope != "commit") {
			t.Fatal(scope, e, got, calls)
		}
	}
	got, e := collectDiff(x, func(...string) (string, error) { return "", nil }, "", "")
	if e != nil || got != "" {
		t.Fatal(got, e)
	}
	if _, e = collectDiff(x, func(...string) (string, error) { return "", nil }, "--help", ""); e == nil {
		t.Fatal("flag accepted as revision")
	}
	if _, e = exec.LookPath("git"); e == nil {
		// Populate the fixture's index from its synthetic tree, so status and
		// diff exercise a real tracked edit under both comparison strategies.
		cmd := exec.Command("git", "-C", x.Root, "read-tree", "HEAD")
		cmd.Env = gitEnv()
		if b, e := cmd.CombinedOutput(); e != nil {
			t.Fatal(e, string(b))
		}
		for _, pair := range [][2]string{{"", ""}, {"main", ""}, {"", "HEAD"}} {
			got, e := CollectReview(t.Context(), x, pair[0], pair[1])
			if e != nil || !strings.Contains(got, "cart.txt") || strings.Contains(got, "sensitive") || pair[1] == "" && !strings.Contains(got, "+after") {
				t.Fatal(pair, e, got)
			}
		}
		if e = os.Remove(filepath.Join(x.Root, "new.txt")); e != nil {
			t.Fatal(e)
		}
		put(t, filepath.Join(x.Root, "cart.txt"), "before\n")
		if got, e = CollectReview(t.Context(), x, "", ""); e != nil || got != "" {
			t.Fatal(e, got)
		}
	} else {
		got, e = CollectReview(t.Context(), x, "", "")
		if e != nil || !strings.Contains(got, "after") || strings.Contains(got, "sensitive") {
			t.Fatal(e, got)
		}
		if _, e = CollectReview(t.Context(), x, "main", ""); e == nil {
			t.Fatal("missing Git should not ignore base")
		}
	}
}
func TestStructuredFindings(t *testing.T) {
	answer, findings := reviewFindings("[P3] z.go:8 - Minor issue\n[P0] src/x.go:41 - Data loss\nVerdict")
	if len(findings) != 2 || findings[0].Line != 41 || findings[0].Path != "src/x.go" || !strings.HasPrefix(answer, "[P0]") || !strings.HasSuffix(answer, "Verdict") {
		t.Fatal(answer, findings)
	}
}
