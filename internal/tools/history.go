package tools

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slim/internal/security"
)

// Changes may be persisted privately, never in the event log or model context.
type Changes map[string]replacement

func (t *Tools) record(w replacement) {
	if t.Tracking == nil {
		return
	}
	if old, ok := t.Tracking[w.path]; ok {
		w.old, w.exists, w.original = old.old, old.exists, old.original
	}
	if w.remove {
		w.new = nil
	}
	if w.exists == !w.remove && bytes.Equal(w.old, w.new) {
		delete(t.Tracking, w.path)
		return
	}
	t.Tracking[w.path] = w
}

// Scope shell snapshots to ordinary, accessible workspace files. Large
// generated trees must not turn an interactive command into an unbounded copy.
func (t *Tools) shellFiles() map[string]replacement {
	files := map[string]replacement{}
	budget := int64(32 << 20)
	err := filepath.WalkDir(t.Root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if _, e := security.Safe(t.Root, p, false); e != nil || checkWrite(p) != nil || d.Name() == ".build" || d.Name() == "node_modules" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		st, e := d.Info()
		if e != nil {
			return e
		}
		if len(files) >= 10000 {
			return fmt.Errorf("snapshot too large")
		}
		if st.Size() > 4<<20 {
			files[p] = replacement{path: p}
			return nil
		}
		budget -= st.Size()
		if budget < 0 {
			return fmt.Errorf("snapshot too large")
		}
		data, e := os.ReadFile(p)
		if e != nil {
			return e
		}
		files[p] = replacement{path: p, old: data, original: st.Mode().Perm(), exists: true}
		return nil
	})
	if err != nil {
		return nil
	}
	return files
}
func (t *Tools) trackShell() func() {
	before := t.shellFiles()
	return func() {
		if before == nil {
			return
		}
		after := t.shellFiles()
		if after == nil {
			return
		}
		for p, w := range before {
			if v, ok := after[p]; ok {
				delete(after, p)
				if !w.exists || !v.exists || bytes.Equal(w.old, v.old) {
					continue
				}
				w.new, w.mode = v.old, v.original
			} else if _, e := os.Lstat(p); w.exists && os.IsNotExist(e) {
				w.remove = true
			} else {
				continue
			}
			t.record(w)
		}
		for p, v := range after {
			if !v.exists {
				continue
			}
			t.record(replacement{path: p, new: v.old, mode: v.original})
		}
	}
}

// Validate the complete chain before restoring anything. A later user edit
// or a newly introduced link invalidates the checkpoint.
func (t *Tools) Rewind(history []Changes) error {
	merged := Changes{}
	for _, changes := range history {
		for p, w := range changes {
			if old, ok := merged[p]; ok {
				if old.remove == w.exists || !bytes.Equal(old.new, w.old) {
					return fmt.Errorf("intervening edit: %s", p)
				}
				w.old, w.exists, w.original = old.old, old.exists, old.original
			}
			merged[p] = w
		}
	}
	if len(merged) > 0 && (t.Mode == "read-only" || t.PlanOnly) {
		return fmt.Errorf("rewind requires file writes")
	}
	var writes []replacement
	for p, w := range merged {
		if _, e := t.Resolve(p); e != nil {
			return e
		}
		if e := checkWrite(p); e != nil {
			return e
		}
		st, e := os.Lstat(p)
		if w.remove {
			if !os.IsNotExist(e) {
				return fmt.Errorf("rewind conflict: %s", p)
			}
			if !w.exists {
				continue
			}
		} else {
			if e != nil || !st.Mode().IsRegular() {
				return fmt.Errorf("rewind conflict: %s", p)
			}
			data, e := os.ReadFile(p)
			if e != nil || !bytes.Equal(data, w.new) {
				return fmt.Errorf("rewind conflict: %s", p)
			}
		}
		writes = append(writes, replacement{path: p, old: w.new, new: w.old, exists: !w.remove, remove: !w.exists, mode: w.original, original: w.mode})
	}
	return commit(writes)
}

type storedChange struct {
	Before, After    []byte
	Existed, Removed bool
	Mode, Original   os.FileMode
}

func (c Changes) MarshalJSON() ([]byte, error) {
	disk := make(map[string]storedChange, len(c))
	budget := 24 << 20
	for path, w := range c {
		budget -= len(w.old) + len(w.new)
		if budget < 0 || len(w.old) > 4<<20 || len(w.new) > 4<<20 {
			return nil, fmt.Errorf("checkpoint exceeds file budget")
		}
		if security.Redact(string(w.old)) != string(w.old) || security.Redact(string(w.new)) != string(w.new) {
			return nil, fmt.Errorf("checkpoint contains an active credential")
		}
		disk[path] = storedChange{w.old, w.new, w.exists, w.remove, w.mode, w.original}
	}
	return json.Marshal(disk)
}
func (c *Changes) UnmarshalJSON(b []byte) error {
	var disk map[string]storedChange
	if e := json.Unmarshal(b, &disk); e != nil {
		return e
	}
	v := Changes{}
	for path, w := range disk {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path || len(w.Before) > 4<<20 || len(w.After) > 4<<20 {
			return fmt.Errorf("invalid checkpoint file")
		}
		v[path] = replacement{path: path, old: w.Before, new: w.After, exists: w.Existed, remove: w.Removed, mode: w.Mode.Perm(), original: w.Original.Perm()}
	}
	*c = v
	return nil
}
