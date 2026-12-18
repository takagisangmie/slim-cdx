package agent

import (
	"crypto/sha256"
	"slim/internal/provider"
	"slim/internal/tools"
)

type repetition struct {
	last  [32]byte
	count int
}

func (r *repetition) observe(b provider.Block) (string, bool) {
	if b.Name == "wait_agent" || b.Name == "write_stdin" && tools.Str(b.Input, "chars") == "" {
		*r = repetition{}
		return "", false
	}
	key := sha256.Sum256([]byte(b.Name + "\x00" + tools.JSON(b.Input)))
	if key != r.last {
		r.last = key
		r.count = 0
	}
	r.count++
	switch r.count {
	case 3:
		return "Repeated call. Identify what new evidence this can provide.", false
	case 5:
		return "Try a different approach, test a counterexample or ask for clarification.", false
	case 8:
		return "Summarize the blocker and stop repeating the same action.", false
	case 12:
		return "Do not repeat this call. Report progress and request user guidance now.", false
	}
	if r.count > 12 {
		return "Repetition limit exceeded.", true
	}
	return "", false
}
