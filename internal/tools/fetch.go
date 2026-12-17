package tools

import (
	"context"
	"fmt"
	"html"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

var nonPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("168.63.129.16/32"),
	netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("3fff::/20"),
}
var globalV6 = netip.MustParsePrefix("2000::/3")

func publicIP(ip netip.Addr) bool {
	if ip.Zone() != "" {
		return false
	}
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Is6() && !globalV6.Contains(ip) {
		return false
	}
	for _, block := range nonPublic {
		if block.Contains(ip) {
			return false
		}
	}
	return true
}
func checkURL(u *url.URL) error {
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if u.Scheme != "http" && u.Scheme != "https" || host == "" || u.User != nil || strings.Contains(host, "%") {
		return fmt.Errorf("expected a public HTTP(S) URL without credentials")
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || host == "metadata" || host == "metadata.google.internal" || strings.HasSuffix(host, ".local") {
		return fmt.Errorf("local address blocked")
	}
	if ip, e := netip.ParseAddr(host); e == nil && !publicIP(ip) {
		return fmt.Errorf("non-public IP blocked")
	}
	return nil
}

type lookupIP func(context.Context, string, string) ([]netip.Addr, error)

// Reject the entire set on mixed answers. Dial a validated literal so DNS
// cannot change the target between validation and connection.
func publicTarget(ctx context.Context, address string, lookup lookupIP) (string, error) {
	host, port, e := net.SplitHostPort(address)
	if e != nil {
		return "", e
	}
	ips, e := lookup(ctx, "ip", host)
	if e != nil {
		return "", e
	}
	if len(ips) == 0 {
		return "", fmt.Errorf("host has no addresses")
	}
	for _, ip := range ips {
		if !publicIP(ip) {
			return "", fmt.Errorf("DNS returned a non-public address")
		}
	}
	return net.JoinHostPort(ips[0].Unmap().String(), port), nil
}

const fetchLimit = 32000

var stripActive = regexp.MustCompile(`(?is)<script\b[^>]*>.*?(?:</script\s*>|$)|<style\b[^>]*>.*?(?:</style\s*>|$)|<!--.*?(?:-->|$)`)
var stripTags = regexp.MustCompile(`(?s)<[^>]*>`)

func readable(data string, markup bool) string {
	if markup {
		data = stripActive.ReplaceAllString(data, " ")
		data = html.UnescapeString(stripTags.ReplaceAllString(data, " "))
		data = strings.Join(strings.Fields(data), " ")
	}
	data = strings.ToValidUTF8(data, "")
	if len(data) > fetchLimit {
		n := fetchLimit
		for n > 0 && !utf8.RuneStart(data[n]) {
			n--
		}
		data = data[:n]
	}
	return data
}
func (t *Tools) canFetch() bool {
	return !t.PlanOnly && (t.Mode == "danger-full-access" || t.AllowFetch)
}
func (t *Tools) Fetch(ctx context.Context, raw string) (string, error) {
	if !t.canFetch() {
		return "", fmt.Errorf("fetch_url disabled by policy")
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if e != nil {
		return "", e
	}
	if e = checkURL(req.URL); e != nil {
		return "", e
	}
	tr := &http.Transport{DisableKeepAlives: true, MaxResponseHeaderBytes: 64 << 10,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			target, e := publicTarget(ctx, addr, net.DefaultResolver.LookupNetIP)
			if e != nil {
				return nil, e
			}
			return (&net.Dialer{Timeout: 8 * time.Second}).DialContext(ctx, network, target)
		}}
	defer tr.CloseIdleConnections()
	c := http.Client{Transport: tr, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 4 {
			return fmt.Errorf("redirect limit reached")
		}
		return checkURL(r.URL)
	}}
	res, e := c.Do(req)
	if e != nil {
		return "", e
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return "", fmt.Errorf("fetch HTTP %d", res.StatusCode)
	}
	typ, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if typ != "" && !strings.HasPrefix(typ, "text/") && typ != "application/json" && typ != "application/xhtml+xml" {
		return "", fmt.Errorf("unsupported content type")
	}
	b, e := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if e != nil {
		return "", e
	}
	if typ == "" {
		typ, _, _ = mime.ParseMediaType(http.DetectContentType(b))
		if !strings.HasPrefix(typ, "text/") {
			return "", fmt.Errorf("unsupported response body")
		}
	}
	return readable(string(b), typ == "text/html" || typ == "application/xhtml+xml"), nil
}
