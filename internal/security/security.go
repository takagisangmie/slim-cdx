package security

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

var secrets struct {
	sync.RWMutex
	keys []string
}

func Register(keys ...string) {
	secrets.Lock()
	defer secrets.Unlock()
	for _, k := range keys {
		if k != "" && !slices.Contains(secrets.keys, k) {
			secrets.keys = append(secrets.keys, k)
			b, _ := json.Marshal(k)
			if v := string(b[1 : len(b)-1]); v != k {
				secrets.keys = append(secrets.keys, v)
			}
		}
	}
	slices.SortFunc(secrets.keys, func(a, b string) int { return len(b) - len(a) })
}
func Redact(s string) string {
	secrets.RLock()
	defer secrets.RUnlock()
	for _, key := range secrets.keys {
		s = strings.ReplaceAll(s, key, "[REDACTED]")
	}
	return s
}
func Env() []string {
	var out []string
	for _, line := range os.Environ() {
		k, _, _ := strings.Cut(line, "=")
		switch strings.ToUpper(k) {
		case "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "DEEPSEEK_API_KEY":
			continue
		}
		out = append(out, line)
	}
	return out
}

type Auth struct {
	Provider string `json:"provider"`
	Key      string `json:"api_key"`
	Base     string `json:"base_url"`
	Model    string `json:"model"`
}

func (a Auth) Status() Auth {
	if a.Key != "" {
		a.Key = "[REDACTED]"
	}
	return a
}
func first(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
func Resolve(cli Auth, paths ...string) (Auth, error) {
	var saved Auth
	for _, p := range paths {
		data, e := os.ReadFile(p)
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return Auth{}, e
		}
		var c Auth
		if json.Unmarshal(data, &c) != nil {
			return Auth{}, fmt.Errorf("invalid auth file %s", p)
		}
		Register(c.Key)
		if saved.Provider != "" && saved.Provider != c.Provider {
			continue
		}
		saved = Auth{first(saved.Provider, c.Provider), first(saved.Key, c.Key), first(saved.Base, c.Base), first(saved.Model, c.Model)}
	}
	env := os.Getenv
	o, a, d := env("OPENAI_API_KEY"), env("ANTHROPIC_API_KEY"), env("DEEPSEEK_API_KEY")
	Register(o, a, d, cli.Key)
	kind := first(cli.Provider, env("CODEX_PROVIDER"))
	hint := strings.ToLower(first(cli.Base, env("OPENAI_BASE_URL"), env("ANTHROPIC_BASE_URL")))
	onlyD := d != "" && a == "" && o == ""
	if kind == "" {
		switch {
		case strings.Contains(hint, "anthropic") || strings.HasSuffix(hint, "/messages"):
			kind = "anthropic"
		case strings.Contains(hint, "deepseek") || strings.Contains(hint, "openrouter") || strings.Contains(hint, "/chat/completions"):
			kind = "openai"
		case strings.Contains(hint, "api.openai.com") || strings.HasSuffix(hint, "/responses"):
			kind = "responses"
		case a != "" && o == "" && d == "":
			kind = "anthropic"
		case onlyD:
			kind = "openai"
		case o != "" || hint != "":
			kind = "responses"
		default:
			kind = first(saved.Provider, "responses")
		}
	}
	if saved.Provider != "" && saved.Provider != kind {
		saved = Auth{}
	}
	var v Auth
	switch kind {
	case "anthropic":
		fallback := ""
		if strings.Contains(hint, "anthropic") || strings.HasSuffix(hint, "/messages") {
			fallback = env("OPENAI_BASE_URL")
		}
		v = Auth{kind, first(cli.Key, a, saved.Key), first(cli.Base, env("ANTHROPIC_BASE_URL"), fallback, saved.Base, "https://api.anthropic.com"), first(cli.Model, env("ANTHROPIC_MODEL"), saved.Model, "claude-sonnet-4-5")}
	case "openai", "responses":
		deep := kind == "openai" && (strings.Contains(hint, "deepseek") || onlyD)
		key, base, model := o, "https://api.openai.com", "gpt-5"
		if deep {
			key, base, model = first(d, o), "https://api.deepseek.com", "deepseek-chat"
			if d != "" && !strings.Contains(strings.ToLower(saved.Base), "deepseek") {
				saved = Auth{}
			}
		}
		v = Auth{kind, first(cli.Key, key, saved.Key), first(cli.Base, env("OPENAI_BASE_URL"), saved.Base, base), first(cli.Model, env("OPENAI_MODEL"), saved.Model, model)}
	default:
		return Auth{}, fmt.Errorf("invalid provider")
	}
	Register(v.Key)
	return v, nil
}
func SaveAuth(path string, c Auth) error {
	if c.Key == "" {
		return fmt.Errorf("API key required")
	}
	t, e := syscall.OpenCurrentProcessToken()
	if e != nil {
		return e
	}
	defer t.Close()
	user, e := t.GetTokenUser()
	if e != nil {
		return e
	}
	sid, e := user.User.Sid.String()
	if e != nil {
		return e
	}
	sddl, _ := syscall.UTF16PtrFromString("D:P(A;;FA;;;" + sid + ")")
	var sd uintptr
	ok, _, e := syscall.NewLazyDLL("advapi32.dll").NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW").Call(uintptr(unsafe.Pointer(sddl)), 1, uintptr(unsafe.Pointer(&sd)), 0)
	if ok == 0 {
		return e
	}
	defer syscall.LocalFree(syscall.Handle(sd))
	if e = os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return e
	}
	tmp := path + "." + rand.Text()
	p, e := syscall.UTF16PtrFromString(tmp)
	if e != nil {
		return e
	}
	sa := syscall.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	h, e := syscall.CreateFile(p, syscall.GENERIC_WRITE, 0, &sa, syscall.CREATE_NEW, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if e != nil {
		return e
	}
	f := os.NewFile(uintptr(h), tmp)
	defer os.Remove(tmp)
	e = json.NewEncoder(f).Encode(c)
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
	return os.Rename(tmp, path)
}

var levels = []string{"allow", "prompt", "prompt-user", "forbidden"}

func Merge(normal, managed []string) (string, error) {
	n := 0
	for j, group := range [][]string{normal, managed} {
		for _, r := range group {
			i := slices.Index(levels, r)
			if i < 0 || j == 1 && i == 0 {
				return "forbidden", fmt.Errorf("invalid rule %q in group %d", r, j)
			}
			n = max(n, i)
		}
	}
	return levels[n], nil
}

// Check each existing component, including junctions and DOS short names.
func Safe(root, path string, internal bool) (string, error) {
	if path == "" {
		path = "."
	}
	if !filepath.IsAbs(path) {
		if !filepath.IsLocal(path) {
			return "", fmt.Errorf("outside workspace: %s", path)
		}
		path = filepath.Join(root, path)
	}
	rel, e := filepath.Rel(root, filepath.Clean(path))
	if e != nil || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("outside workspace: %s", path)
	}
	cur := root
	if rel == "." {
		return cur, nil
	}
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		low := strings.ToLower(part)
		if strings.ContainsAny(part, ":~") || strings.TrimRight(part, ". ") != part || !internal && (low == ".git" || low == ".codex-clone" || low == ".ssh" || low == ".gnupg" || low == ".aws" || low == ".env" || strings.HasPrefix(low, ".env.") || low == "auth.json") {
			return "", fmt.Errorf("protected path: %s", part)
		}
		cur = filepath.Join(cur, part)
		st, err := os.Lstat(cur)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		if st.Sys().(*syscall.Win32FileAttributeData).FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return "", fmt.Errorf("reparse point rejected: %s", cur)
		}
	}
	return cur, nil
}
