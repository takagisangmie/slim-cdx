package provider

import (
	"strings"
	"testing"
)

func TestCachedUsage(t *testing.T) {
	for kind, body := range map[string]string{
		"openai":    `{"choices":[{"message":{"content":"a"}}],"usage":{"prompt_tokens":30,"prompt_tokens_details":{"cached_tokens":15},"completion_tokens":2}}`,
		"responses": `{"output_text":"a","usage":{"input_tokens":30,"input_tokens_details":{"cached_tokens":15},"output_tokens":2}}`,
		"anthropic": `{"content":[{"type":"text","text":"a"}],"usage":{"input_tokens":10,"cache_read_input_tokens":15,"cache_creation_input_tokens":5,"output_tokens":2}}`,
	} {
		v, e := decode(kind, strings.NewReader(body), nil)
		if e != nil || v.Usage != (Usage{Input: 30, Cached: 15, Output: 2}) {
			t.Fatal(kind, v, e)
		}
	}
}
