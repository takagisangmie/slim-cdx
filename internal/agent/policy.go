package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slim/internal/provider"
	"slim/internal/security"
	"slim/internal/tools"
	"strings"
)

// Parse only simple literal words for trust decisions. Never extend a trusted
// prefix across a pipeline, separator, substitution or redirection.
func (c Config) CommandDecision(line string) (string, bool, error) {
	var decisions []string
	complex := strings.ContainsAny(line, ";&|\n\r$<>\x60(){}")
	if complex && len(c.Prefixes) > 0 {
		decisions = append(decisions, "prompt")
	}
	for _, command := range strings.FieldsFunc(line, func(r rune) bool { return strings.ContainsRune(";&|\n\r(){}", r) }) {
		fields := strings.Fields(command)
		for i, v := range fields {
			fields[i] = strings.Trim(v, "\"'")
		}
		for _, rule := range c.Prefixes {
			if len(fields) < len(rule.Words) {
				continue
			}
			match := true
			for i, word := range rule.Words {
				v := fields[i]
				if i == 0 {
					v = strings.TrimSuffix(strings.ToLower(filepath.Base(v)), ".exe")
					word = strings.TrimSuffix(strings.ToLower(filepath.Base(word)), ".exe")
				}
				if !strings.EqualFold(v, word) {
					match = false
					break
				}
			}
			if match {
				decisions = append(decisions, rule.Decision)
			}
		}
	}
	d, e := security.Merge(decisions, nil)
	return d, len(decisions) > 0, e
}

func (a *Agent) decision(name string, input Object) (string, error) {
	decision, e := a.Config.Decision(name)
	if e != nil {
		return "", e
	}
	if name == "exec_command" {
		line := tools.Str(input, "cmd")
		d, matched, err := a.Config.CommandDecision(line)
		if err != nil {
			return "", err
		}
		if a.Approval == "untrusted" && !matched && !tools.LiteralCommand(line) {
			d = "prompt"
		}
		decision, e = security.Merge([]string{decision, d}, nil)
		if e != nil {
			return "", e
		}
	}
	if decision == "forbidden" {
		return "", fmt.Errorf("tool denied by forbidden policy")
	}
	return decision, nil
}
func (a *Agent) authorize(name string, input Object) (bool, error) {
	ok, _, e := a.reviewInput(name, input)
	return ok, e
}
func (a *Agent) ResetApprovals() { a.grants = nil }
func (a *Agent) consent(q string, editable bool) (string, error) {
	if a.Approval == "never" {
		return "", fmt.Errorf("approval disabled by never policy")
	}
	q = fmt.Sprintf("%s\nWorking directory: %s", q, a.Tools.Root)
	key := sha256.Sum256([]byte(q))
	if a.grants[key] {
		return "", nil
	}
	if a.Tools.Ask == nil {
		if a.Tools.Approve != nil && a.Tools.Approve(q) {
			return "", nil
		}
		return "", fmt.Errorf("approval required")
	}
	choices := "[y] once / [s] session / "
	if editable {
		choices += "[e] edit / "
	}
	reply, e := a.Tools.Ask(security.Redact(q + "\n" + choices + "[n reason] deny"))
	if e != nil {
		return "", e
	}
	choice, reason, _ := strings.Cut(strings.TrimSpace(reply), " ")
	switch strings.ToLower(choice) {
	case "y", "yes":
		return "", nil
	case "s":
		if a.grants == nil {
			a.grants = map[[32]byte]bool{}
		}
		a.grants[key] = true
		return "", nil
	case "e":
		if editable {
			if reason == "" {
				reason, e = a.Tools.Ask("Replacement arguments (JSON object or shell command):")
			}
			if e != nil {
				return "", e
			}
			if strings.TrimSpace(reason) != "" {
				return reason, nil
			}
		}
	}
	return "", fmt.Errorf("denied by user: %s", security.Redact(reason))
}
func (a *Agent) reviewInput(name string, input Object) (bool, Object, error) {
	for edits := 0; edits < 10; edits++ {
		decision, e := a.decision(name, input)
		if e != nil {
			return false, nil, e
		}
		shell := name == "exec_command" && (!tools.LiteralCommand(tools.Str(input, "cmd")) || a.Approval == "on-request" && tools.Str(input, "sandbox_permissions") == "require_escalated")
		if shell && (a.Tools.PlanOnly || a.Tools.Mode == "read-only") {
			return false, nil, fmt.Errorf("read-only shell supports literal commands only")
		}
		if edits == 0 && decision == "allow" && (!shell || a.Tools.Mode == "danger-full-access") {
			return false, input, nil
		}
		q := decision + " " + name + " " + tools.JSON(input)
		if shell {
			q = "Run unrestricted shell? " + q
		}
		edited, e := a.consent(q, true)
		if e != nil {
			return false, nil, fmt.Errorf("%s: %w", name, e)
		}
		if edited == "" {
			return true, input, nil
		}
		var next Object
		if name == "exec_command" && !strings.HasPrefix(strings.TrimSpace(edited), "{") {
			next = Object{}
			for k, v := range input {
				next[k] = v
			}
			next["cmd"] = edited
		} else if json.Unmarshal([]byte(edited), &next) != nil || next == nil {
			return false, nil, fmt.Errorf("expected JSON object")
		}
		input = next
	}
	return false, nil, fmt.Errorf("too many approval edits")
}

// Local shortcuts and model calls share approval, hook and tool boundaries.
func (a *Agent) Local(ctx context.Context, name string, input Object) (string, error) {
	return a.call(ctx, provider.Block{Name: name, Input: input})
}
