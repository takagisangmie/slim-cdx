package tools

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPatchMixedLineEndings(t *testing.T) {
	for _, test := range []struct{ raw, patch, want string }{
		{"FIRST-782\nALPHA-742\r\nLAST", "@@\n-ALPHA-742\n+BETA-493", "FIRST-782\nBETA-493\r\nLAST"},
		{"x\r\ny\nz", "@@\n x\n-y\n+Y\n z", "x\r\nY\nz"},
		{"a\nb\r\nc\nd", "@@\n-a\n+A\n@@\n-c\n-d\n+C\n+D", "A\nb\r\nC\nD"},
		{"x\r\ny\nz", "@@\n x\n+new\n y", "x\r\nnew\r\ny\nz"},
		{"a\nb", "@@\n a\n-b", "a"},
		{"a\r\nb", "@@\n b\n+c", "a\r\nb\r\nc"},
		{"a\nb\r\n", "@@\n-b\n+c", "a\nc\r\n"},
	} {
		x := newTools(t)
		path := filepath.Join(x.Root, "test")
		if e := os.WriteFile(path, []byte(test.raw), 0600); e != nil {
			t.Fatal(e)
		}
		if _, e := x.Patch("*** Begin Patch\n*** Update File: test\n" + test.patch + "\n*** End Patch"); e != nil {
			t.Fatal(e)
		}
		got, e := os.ReadFile(path)
		if e != nil || string(got) != test.want {
			t.Errorf("got %q, want %q, %v", got, test.want, e)
		}
	}
}
