// Package overlay handles a fixed asset followed by a length, digest and magic.
package overlay

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

const Digest = "a140ac0ec5346e6aa59e13bdb09f001237632bafcede54c13b885e08efcecf64"
const Size = 4074496
const magic = "CDXOVL01"

func valid(b []byte) bool { return len(b) == Size && fmt.Sprintf("%x", sha256.Sum256(b)) == Digest }
func read(path string) ([]byte, error) {
	f, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	if _, e = f.Seek(-48-Size, io.SeekEnd); e != nil {
		return nil, e
	}
	b := make([]byte, Size+48)
	if _, e = io.ReadFull(f, b); e != nil {
		return nil, e
	}
	body, t := b[:Size], b[Size:]
	h := sha256.Sum256(body)
	if string(t[40:]) != magic || binary.LittleEndian.Uint64(t) != Size || !bytes.Equal(t[8:40], h[:]) || !valid(body) {
		return nil, fmt.Errorf("invalid rg overlay checksum")
	}
	return body, nil
}
func atomic(path string, write func(*os.File) error) error {
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(path), ".pack-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	e = write(f)
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	return os.Rename(f.Name(), path)
}
func Pack(base, asset, out string) error {
	b, e := os.ReadFile(asset)
	if e != nil {
		return e
	}
	if !valid(b) {
		return fmt.Errorf("unexpected rg binary")
	}
	return atomic(out, func(f *os.File) error {
		src, e := os.Open(base)
		if e != nil {
			return e
		}
		defer src.Close()
		if _, e = io.Copy(f, src); e != nil {
			return e
		}
		h := sha256.Sum256(b)
		b = binary.LittleEndian.AppendUint64(b, Size)
		b = append(b, h[:]...)
		b = append(b, magic...)
		if _, e = f.Write(b); e != nil {
			return e
		}
		_, e = read(f.Name())
		return e
	})
}
func Extract(exe, local string) (string, error) {
	if os.Getenv("CODEX_DISABLE_EMBEDDED_RG") == "1" || local == "" {
		return "", fmt.Errorf("embedded search disabled or no cache")
	}
	b, e := read(exe)
	if e != nil {
		return "", e
	}
	path := filepath.Join(local, "codex-clone", "bin", "rg_embedded-"+Digest[:16]+".exe")
	check := func() bool {
		info, e := os.Lstat(path)
		if e != nil || !info.Mode().IsRegular() || info.Size() != Size {
			return false
		}
		data, e := os.ReadFile(path)
		return e == nil && valid(data)
	}
	if !check() {
		e = atomic(path, func(f *os.File) error { _, err := f.Write(b); return err })
		if !check() {
			return "", fmt.Errorf("cannot verify extracted rg: %v", e)
		}
	}
	return path, nil
}

// CacheDir follows LOCALAPPDATA, XDG_CACHE_HOME or ~/Library/Caches.
func CacheDir() string {
	root, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(root, "codex-clone")
}

// SearchBinary returns the executable and whether it came from a verified PE.
// An empty path selects the built-in Go implementation.
func SearchBinary() (string, bool) {
	if os.Getenv("CODEX_DISABLE_EMBEDDED_RG") == "1" {
		return "", false
	}
	if runtime.GOOS == "windows" {
		exe, e := os.Executable()
		local, err := os.UserCacheDir()
		if e == nil && err == nil {
			if p, err := Extract(exe, local); err == nil {
				return p, true
			}
		}
	}
	if path, err := exec.LookPath("rg"); err == nil {
		return path, false
	}
	return "", false
}
