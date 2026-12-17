package agent

import (
	"context"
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

func (a *Agent) authorize(name string, input Object) (bool, error) {
	decision, e := a.Config.Decision(name)
	if e != nil {
		return false, e
	}
	if name == "exec_command" {
		line := tools.Str(input, "cmd")
		d, matched, err := a.Config.CommandDecision(line)
		if err != nil {
			return false, err
		}
		if a.Approval == "untrusted" && !matched && !tools.LiteralCommand(line) {
			d = "prompt"
		}
		decision, e = security.Merge([]string{decision, d}, nil)
		if e != nil {
			return false, e
		}
	}
	if decision == "forbidden" {
		return false, fmt.Errorf("tool denied by forbidden policy")
	}
	if decision == "allow" {
		return false, nil
	}
	q := decision + " " + name + " " + tools.JSON(input)
	if name == "exec_command" && (!tools.LiteralCommand(tools.Str(input, "cmd")) || tools.Str(input, "sandbox_permissions") == "require_escalated") {
		q = "Run unrestricted shell? " + q
	}
	if !a.approve(q) {
		return false, fmt.Errorf("tool denied by %s policy", decision)
	}
	return true, nil
}

// Local shortcuts and model calls share approval, hook and tool boundaries.
func (a *Agent) Local(ctx context.Context, name string, input Object) (string, error) {
	return a.call(ctx, provider.Block{Name: name, Input: input})
}
