//go:build !windows

package security

import (
	"bufio"
	"os"
	"path/filepath"
	"testing"
)

func TestUnixAuthPermissions(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".codex-clone")
	path := filepath.Join(dir, "auth.json")
	for _, key := range []string{"demo-initial", "demo-rotated"} {
		if err := SaveAuth(path, Auth{Provider: "openai", Key: key}); err != nil {
			t.Fatal(err)
		}
		for p, mode := range map[string]os.FileMode{path: 0600, dir: 0700} {
			st, e := os.Lstat(p)
			if e != nil || st.Mode().Perm() != mode {
				t.Fatal(p, st, e)
			}
		}
		files, err := os.ReadDir(dir)
		if err != nil || len(files) != 1 {
			t.Fatal(files, err)
		}
		if key == "demo-initial" {
			if err = os.Chmod(dir, 0755); err != nil {
				t.Fatal(err)
			}
			if err = os.Chmod(path, 0644); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.Symlink(dir, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := Safe(root, "link/auth.json", true); err == nil {
		t.Fatal("followed symlink")
	}
}
func TestReadKeyPipe(t *testing.T) {
	r, w, e := os.Pipe()
	if e != nil {
		t.Fatal(e)
	}
	old := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = old; r.Close() }()
	if _, e = w.WriteString("sample\n"); e != nil {
		t.Fatal(e)
	}
	w.Close()
	key, e := ReadKey(func(string) (string, error) { return bufio.NewReader(os.Stdin).ReadString('\n') })
	if e != nil || key != "sample\n" {
		t.Fatal(e)
	}
}
