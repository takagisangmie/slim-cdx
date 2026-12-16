//go:build windows

package overlay

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOverlayIntegrity(t *testing.T) {
	assets := os.Getenv("CODEX_ASSETS_DIR")
	if assets == "" {
		assets = "../../.." + string(filepath.Separator) + ".assets"
	}
	dir := t.TempDir()
	t.Setenv("CODEX_DISABLE_EMBEDDED_RG", "")
	base, exe := filepath.Join(dir, "base"), filepath.Join(dir, "clone.exe")
	os.WriteFile(base, []byte("MZ"), 0600)
	asset := filepath.Join(assets, "rg.exe")
	if _, err := os.Stat(asset); os.IsNotExist(err) && os.Getenv("CODEX_ASSETS_DIR") == "" {
		// A source-only checkout still has to reject untrusted or missing assets.
		if _, err = Extract(base, dir); err == nil {
			t.Fatal("base missing overlay")
		}
		if err = Pack(base, base, exe); err == nil {
			t.Fatal("untrusted asset")
		}
		return
	}
	if e := Pack(base, asset, exe); e != nil {
		t.Fatal(e)
	}
	p, e := Extract(exe, dir)
	if e != nil {
		t.Fatal(e)
	}
	os.WriteFile(p, []byte("broken"), 0600)
	if _, e = Extract(exe, dir); e != nil {
		t.Fatal(e)
	}
	b, e := os.ReadFile(p)
	if e != nil || !valid(b) {
		t.Fatal(e)
	}
	t.Setenv("CODEX_DISABLE_EMBEDDED_RG", "1")
	if _, e = Extract(exe, dir); e == nil {
		t.Fatal("disabled")
	}
	t.Setenv("CODEX_DISABLE_EMBEDDED_RG", "")
	data, _ := os.ReadFile(exe)
	data[3] ^= 1
	os.WriteFile(exe, data, 0600)
	if _, e = Extract(exe, dir); e == nil {
		t.Fatal("corrupt overlay accepted")
	}
	if e = Pack(base, base, exe); e == nil {
		t.Fatal("invalid asset")
	}
}
