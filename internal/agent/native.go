package agent

import (
	"fmt"
	"os"
	"slim/internal/security"
	"strconv"
	"strings"
)

type Prefix struct {
	Words    []string
	Decision string
}

// Split outside strings and nested arrays. The same lexer handles multiline
// arrays and the declarative argument list in prefix_rule (never executed).
func splitTop(s string, sep byte) ([]string, error) {
	var out []string
	var quote byte
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == '\\' && quote == '"' {
				i++
			} else if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			depth--
		case '#':
			if sep == '#' {
				return []string{strings.TrimSpace(s[:i])}, nil
			}
		default:
			if c == sep && depth == 0 {
				out = append(out, strings.TrimSpace(s[start:i]))
				start = i + 1
			}
		}
		if depth < 0 && sep != '#' {
			return nil, fmt.Errorf("unbalanced delimiter")
		}
	}
	if quote != 0 || depth != 0 && sep != '#' {
		return nil, fmt.Errorf("unterminated value")
	}
	if rest := strings.TrimSpace(s[start:]); rest != "" {
		out = append(out, rest)
	}
	return out, nil
}

func statements(path string, fn func(string) error) error {
	b, e := os.ReadFile(path)
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	pending := ""
	for i, line := range strings.Split(strings.TrimPrefix(string(b), "\ufeff"), "\n") {
		parts, err := splitTop(line, '#')
		if err != nil {
			return fmt.Errorf("%s:%d: %w", path, i+1, err)
		}
		if len(parts) == 0 || parts[0] == "" {
			continue
		}
		pending += parts[0]
		if _, err := splitTop(pending, 0); err != nil {
			pending += " "
			continue
		}
		if err := fn(pending); err != nil {
			return fmt.Errorf("%s:%d: %w", path, i+1, err)
		}
		pending = ""
	}
	if pending != "" {
		return fmt.Errorf("%s: incomplete statement", path)
	}
	return nil
}
func scalar(s string) (string, error) {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "\"") {
		return strconv.Unquote(s)
	}
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return s[1 : len(s)-1], nil
	}
	if s == "" || strings.HasPrefix(s, "'") {
		return "", fmt.Errorf("empty or invalid value")
	}
	return s, nil
}
func array(s string) ([]string, error) {
	if len(s) < 2 || s[0] != '[' || s[len(s)-1] != ']' {
		return nil, fmt.Errorf("expected an array")
	}
	return splitTop(s[1:len(s)-1], ',')
}
func (c *Config) prefix(pattern, decision string) error {
	if _, e := security.Merge([]string{decision}, nil); e != nil {
		return e
	}
	if strings.HasPrefix(pattern, "[") {
		entries, e := array(pattern)
		if e != nil {
			return e
		}
		// A nested list in a Starlark pattern represents alternative
		// words in this position. Expand only small, declarative sets.
		patterns := [][]string{{}}
		for _, entry := range entries {
			options := []string{entry}
			if strings.HasPrefix(entry, "[") {
				options, e = array(entry)
				if e != nil || len(options) == 0 {
					return fmt.Errorf("invalid prefix alternatives")
				}
			}
			if len(patterns)*len(options) > 1024 {
				return fmt.Errorf("too many prefix alternatives")
			}
			var next [][]string
			for _, option := range options {
				word, e := scalar(option)
				if e != nil || word == "" || strings.HasPrefix(option, "[") {
					return fmt.Errorf("expected nonempty prefix words")
				}
				for _, pattern := range patterns {
					next = append(next, append(append([]string{}, pattern...), word))
				}
			}
			patterns = next
		}
		if len(entries) == 0 {
			return fmt.Errorf("empty command prefix")
		}
		for _, words := range patterns {
			c.Prefixes = append(c.Prefixes, Prefix{words, decision})
		}
		return nil
	}
	line, e := scalar(pattern)
	if e != nil {
		return e
	}
	words := strings.Fields(line)
	if len(words) == 0 {
		return fmt.Errorf("empty command prefix")
	}
	c.Prefixes = append(c.Prefixes, Prefix{words, decision})
	return nil
}
func (c *Config) rule(s string) error {
	name, args, ok := strings.Cut(s, "(")
	if !ok || strings.TrimSpace(name) != "prefix_rule" || !strings.HasSuffix(args, ")") {
		return fmt.Errorf("expected prefix_rule(...)")
	}
	fields, e := splitTop(args[:len(args)-1], ',')
	if e != nil {
		return e
	}
	pattern, decision := "", "prompt"
	for _, entry := range fields {
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			return fmt.Errorf("expected rule keyword")
		}
		switch strings.TrimSpace(k) {
		case "pattern":
			pattern = strings.TrimSpace(v)
		case "decision":
			decision, e = scalar(v)
			if e != nil {
				return e
			}
		case "justification", "match", "not_match":
		default:
			return fmt.Errorf("unknown rule field %q", k)
		}
	}
	return c.prefix(pattern, decision)
}

func (c *Config) setting(key, raw string, strict bool) error {
	key = strings.TrimSpace(key)
	raw = strings.TrimSpace(raw)
	if d, ok := strings.CutPrefix(key, "exec_policy."); ok {
		if _, e := security.Merge([]string{d}, nil); e != nil {
			return e
		}
		entries, e := array(raw)
		if e != nil {
			return e
		}
		for _, entry := range entries {
			if e = c.prefix(entry, d); e != nil {
				return e
			}
		}
		return nil
	}
	v, e := scalar(raw)
	if e != nil {
		return e
	}
	switch key {
	case "model":
		c.Model = v
	case "model_provider":
		c.ModelProvider = v
	case "approval_policy":
		c.Approval = v
	case "sandbox_mode":
		c.Sandbox = v
	case "max_tokens", "project_doc_max_bytes":
		n, e := strconv.Atoi(strings.ReplaceAll(v, "_", ""))
		if e != nil || n < 1 {
			return fmt.Errorf("%s must be a positive integer", key)
		}
		if key == "max_tokens" {
			c.MaxTokens = n
		} else {
			c.DocLimit = n
		}
	default:
		if name, ok := strings.CutPrefix(key, "mcp_servers."); ok && strings.HasSuffix(name, ".url") {
			server, e := scalar(strings.TrimSuffix(name, ".url"))
			if e != nil || server == "" {
				return fmt.Errorf("invalid MCP server")
			}
			c.Servers[server] = v
		} else if strict {
			return fmt.Errorf("unsupported setting %q", key)
		}
	}
	return nil
}

func ReadConfig(root string) (Config, error) {
	home, e := os.UserHomeDir()
	if e != nil {
		return Config{}, e
	}
	return LoadConfig(root, home, "", nil)
}

// Legacy values are the baseline. Profiles from both layers are applied
// together after the project layer, then explicit overrides in argv order.
func LoadConfig(root, home, profile string, overrides []string) (Config, error) {
	c, e := ReadLegacy(root)
	if e != nil {
		return c, e
	}
	if c.DocLimit == 0 {
		c.DocLimit = 32768
	}
	type pair struct{ key, value string }
	var selected []pair
	found := profile == ""
	project := Project(root)
	for index, dir := range []string{home, project} {
		if dir == "" || index == 1 && home == project {
			continue
		}
		path, e := security.Safe(dir, ".codex/config.toml", true)
		if e != nil {
			return c, e
		}
		table := ""
		e = statements(path, func(s string) error {
			if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
				table = strings.TrimSpace(s[1:len(s)-1]) + "."
				if profile != "" && table == "profiles."+profile+"." {
					found = true
				}
				return nil
			}
			k, v, ok := strings.Cut(s, "=")
			if !ok {
				return fmt.Errorf("expected key=value")
			}
			k = table + strings.TrimSpace(k)
			if strings.HasPrefix(k, "profiles.") {
				if key, ok := strings.CutPrefix(k, "profiles."+profile+"."); ok && profile != "" {
					selected = append(selected, pair{key, v})
					found = true
				}
				return nil
			}
			return c.setting(k, v, false)
		})
		if e != nil {
			return c, e
		}
		rules, e := security.Safe(dir, ".codex/rules", true)
		if e != nil {
			return c, e
		}
		files, e := os.ReadDir(rules)
		if e != nil && !os.IsNotExist(e) {
			return c, e
		}
		for _, file := range files {
			if !strings.HasSuffix(file.Name(), ".rules") {
				continue
			}
			p, e := security.Safe(rules, file.Name(), true)
			if e != nil {
				return c, e
			}
			if e = statements(p, c.rule); e != nil {
				return c, e
			}
		}
	}
	if !found {
		return c, fmt.Errorf("unknown profile %q", profile)
	}
	for _, kv := range selected {
		if e = c.setting(kv.key, kv.value, false); e != nil {
			return c, e
		}
	}
	for _, s := range overrides {
		k, v, ok := strings.Cut(s, "=")
		if !ok {
			return c, fmt.Errorf("-c requires key=value")
		}
		if e = c.setting(k, v, true); e != nil {
			return c, e
		}
	}
	return c, nil
}
