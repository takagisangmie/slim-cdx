package tools

import (
	"context"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestFetchPolicy(t *testing.T) {
	x := newTools(t)
	if _, e := x.Fetch(t.Context(), "https://example.org/"); e == nil {
		t.Fatal("network enabled by default")
	}
	x.Mode = "danger-full-access"
	for _, s := range []string{"file:///a", "ftp://a", "http://127.0.0.1/", "https://localhost./", "http://169.254.169.254/latest", "http://metadata.google.internal", "http://10.1.2.3", "http://192.168.25.6", "http://172.18.1.1", "http://[::1]/", "http://[fc00::a]", "http://[::ffff:127.0.0.1]", "http://[fe80::1]", "http://[64:ff9b::a00:1]", "http://user@example.org/", "https://100.100.100.200", "http://168.63.129.16"} {
		u, e := url.Parse(s)
		if e != nil {
			t.Fatal(e)
		}
		if checkURL(u) == nil {
			t.Error(s)
		}
	}
	pub := netip.MustParseAddr("93.184.216.34")
	for _, ips := range [][]netip.Addr{nil, {pub, netip.MustParseAddr("192.168.0.5")}, {pub}} {
		calls := 0
		addr, e := publicTarget(t.Context(), "example.org:443", func(context.Context, string, string) ([]netip.Addr, error) { calls++; return ips, nil })
		if calls != 1 || len(ips) == 1 && (e != nil || addr != "93.184.216.34:443") || len(ips) != 1 && e == nil {
			t.Fatal(ips, addr, e)
		}
	}
	x.Mode = "workspace-write"
	x.AllowFetch = true
	if !x.canFetch() {
		t.Error("explicit grant ignored")
	}
	x.PlanOnly = true
	if x.canFetch() {
		t.Error("plan mode")
	}
}
func TestReadableHTML(t *testing.T) {
	got := readable(`<h1>Heading</h1><STYLE type="text/css">body{color:red}</style>
 <!-- hidden --> <p>Text &amp; more</p><scrIPt defer>ignored()</sCRIPT><div>✓</div><script>unfinished`, true)
	if got != "Heading Text & more ✓" {
		t.Fatal(got)
	}
	got = readable(strings.Repeat("字", fetchLimit), false)
	if len(got) > fetchLimit || !utf8.ValidString(got) {
		t.Fatal(len(got))
	}
}
func TestImageMagic(t *testing.T) {
	x := newTools(t)
	for raw, mime := range map[string]string{"\x89PNG\r\n\x1a\nxyz": "image/png", "\xff\xd8\xffxyz": "image/jpeg", "GIF89a": "image/gif", "RIFF\x20\x00\x00\x00WEBPVP8 ": "image/webp"} {
		p := filepath.Join(x.Root, "example")
		if e := os.WriteFile(p, []byte(raw), 0600); e != nil {
			t.Fatal(e)
		}
		block, e := x.Image("example")
		if e != nil || block.Image.MIME != mime || strings.Contains(JSON(block), block.Image.Data) {
			t.Fatal(mime, e)
		}
	}
	p := filepath.Join(x.Root, "bad.png")
	if e := os.WriteFile(p, []byte("not a PNG"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := x.Image("bad.png"); e == nil {
		t.Fatal("accepted fake")
	}
	if e := os.Truncate(p, MaxImageBytes+1); e != nil {
		t.Fatal(e)
	}
	for _, name := range []string{"bad.png", "../outside.png", ".env"} {
		if _, e := x.Image(name); e == nil {
			t.Fatal(name)
		}
	}
}
