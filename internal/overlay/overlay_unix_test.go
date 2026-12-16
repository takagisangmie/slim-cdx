//go:build !windows

package overlay

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUserCacheDir(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("LOCALAPPDATA", "ignore-me")
	root, e := os.UserCacheDir()
	if e != nil || CacheDir() != filepath.Join(root, "codex-clone") {
		t.Fatal(CacheDir(), e)
	}
}
