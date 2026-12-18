package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slim/internal/agent"
	"slim/internal/security"
)

const historyLimit = 32 << 20

// Serialize newest first to bound the file even for long conversations.
func (h *history) persist(a *agent.Agent) error {
	if a.Ephemeral {
		return nil
	}
	path, e := agent.ThreadPath(a.Tools.Root, a.Thread.ID, "rewind.json")
	if e != nil {
		return e
	}
	entries := []json.RawMessage{}
	left := historyLimit - 3
	for i := len(*h) - 1; i >= 0; i-- {
		c := (*h)[i]
		// Redact conversation metadata before encoding the binary file images.
		files := c.Files
		c.Files = nil
		metadata, err := json.Marshal(c)
		if err != nil {
			return err
		}
		c = checkpoint{}
		if err = json.Unmarshal([]byte(security.Redact(string(metadata))), &c); err != nil {
			return err
		}
		c.Files = files
		b, err := json.Marshal(c)
		if err != nil || len(b)+1 > left {
			if a.Warning != nil {
				fmt.Fprintln(a.Warning, "Older or oversized checkpoints omitted. File limit 4 MiB, history limit 32 MiB.")
			}
			break
		}
		entries = append(entries, b)
		left -= len(b) + 1
	}
	*h = append(history{}, (*h)[len(*h)-len(entries):]...)
	return security.WritePrivate(path, entries)
}
func (h *history) load(a *agent.Agent) error {
	*h = nil
	if a.Ephemeral {
		return nil
	}
	path, e := agent.ThreadPath(a.Tools.Root, a.Thread.ID, "rewind.json")
	if e != nil {
		return e
	}
	f, e := os.Open(path)
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	defer f.Close()
	raw, e := io.ReadAll(io.LimitReader(f, historyLimit+1))
	if e != nil {
		return e
	}
	var saved history
	if len(raw) > historyLimit || json.Unmarshal(raw, &saved) != nil || len(saved) > 20 {
		return fmt.Errorf("invalid rewind history")
	}
	for _, c := range saved {
		if c.Thread == nil || c.Thread.ID != a.Thread.ID || c.Thread.Usage == nil {
			return fmt.Errorf("invalid rewind thread")
		}
	}
	for i := range saved {
		if j := len(saved) - 1 - i; i < j {
			saved[i], saved[j] = saved[j], saved[i]
		}
	}
	*h = saved
	return nil
}
func tracked(a *agent.Agent, fn func() error) error {
	var h history
	if e := h.load(a); e != nil {
		return e
	}
	return h.capture(a, fn)
}
