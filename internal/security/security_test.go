package security

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMerge(t *testing.T) {
	for i, v := range levels {
		for j, w := range levels {
			got, e := Merge([]string{v, w}, nil)
			if e != nil || got != levels[max(i, j)] {
				t.Fatal(v, w, got, e)
			}
		}
	}
	if _, e := Merge(nil, []string{"allow"}); e == nil {
		t.Error("managed allow accepted")
	}
	if v, e := Merge([]string{"allow"}, []string{"prompt-user"}); e != nil || v != "prompt-user" {
		t.Fatal(v, e)
	}
}
func TestSettings(t *testing.T) {
	keys := strings.Fields("CODEX_PROVIDER OPENAI_API_KEY OPENAI_BASE_URL OPENAI_MODEL ANTHROPIC_API_KEY ANTHROPIC_BASE_URL ANTHROPIC_MODEL DEEPSEEK_API_KEY")
	for _, k := range keys {
		t.Setenv(k, "")
	}
	for _, row := range []struct{ key, value, kind string }{
		{"DEEPSEEK_API_KEY", "mock-D", "openai"}, {"ANTHROPIC_API_KEY", "mock-A", "anthropic"}, {"OPENAI_API_KEY", "mock-O", "responses"}, {"OPENAI_BASE_URL", "https://test/chat/completions", "openai"}, {"OPENAI_BASE_URL", "https://openrouter.example", "openai"}, {"ANTHROPIC_BASE_URL", "https://anthropic.example", "anthropic"},
	} {
		t.Setenv(row.key, row.value)
		v, e := Resolve(Auth{})
		if e != nil || v.Provider != row.kind {
			t.Error(row, v, e)
		}
		if row.key == "DEEPSEEK_API_KEY" && (v.Model != "deepseek-chat" || v.Base != "https://api.deepseek.com") {
			t.Error(v)
		}
		t.Setenv(row.key, "")
	}
	d := t.TempDir()
	global, local := filepath.Join(d, "global.json"), filepath.Join(d, "local.json")
	for p, k := range map[string]string{local: "local-key", global: "global-key"} {
		if e := SaveAuth(p, Auth{Provider: "responses", Key: k}); e != nil {
			t.Fatal(e)
		}
	}
	if a, _ := Resolve(Auth{}, local, global); a.Key != "local-key" {
		t.Error(a)
	}
	t.Setenv("OPENAI_API_KEY", "env-key")
	if a, _ := Resolve(Auth{}, local, global); a.Key != "env-key" {
		t.Error(a)
	}
	if a, _ := Resolve(Auth{Key: "arg-key"}, local, global); a.Key != "arg-key" {
		t.Error(a)
	}
	if v := Redact("local-key arg-key env-key global-key"); strings.Contains(v, "key") {
		t.Fatal(v)
	}
	for _, line := range Env() {
		if strings.HasPrefix(line, "OPENAI_API_KEY=") {
			t.Fatal("inherited key")
		}
	}
	if e := os.Remove(local); e != nil {
		t.Fatal(e)
	}
}
func TestCustomGateway(t *testing.T) {
	for _, k := range strings.Fields("CODEX_PROVIDER OPENAI_API_KEY OPENAI_BASE_URL OPENAI_MODEL ANTHROPIC_API_KEY ANTHROPIC_BASE_URL ANTHROPIC_MODEL DEEPSEEK_API_KEY") {
		t.Setenv(k, "")
	}
	t.Setenv("ANTHROPIC_API_KEY", "custom-anthropic")
	t.Setenv("ANTHROPIC_BASE_URL", "https://gateway.example/v1")
	if v, _ := Resolve(Auth{}); v.Provider != "anthropic" || v.Base != "https://gateway.example/v1" {
		t.Fatal(v)
	}
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("ANTHROPIC_BASE_URL", "")
	t.Setenv("DEEPSEEK_API_KEY", "custom-deepseek")
	if v, _ := Resolve(Auth{Base: "http://localhost:8080"}); v.Provider != "openai" || v.Key != "custom-deepseek" {
		t.Fatal(v)
	}
}
