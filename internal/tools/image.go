package tools

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"os"
	"slim/internal/provider"
)

const MaxImageBytes = 5 << 20

func (t *Tools) Image(path string) (provider.Block, error) {
	var zero provider.Block
	file, err := t.Resolve(path)
	if err != nil {
		return zero, err
	}
	info, err := os.Stat(file)
	if err != nil {
		return zero, err
	}
	if !info.Mode().IsRegular() || info.Size() > MaxImageBytes {
		return zero, fmt.Errorf("expected a regular image up to 5 MiB")
	}
	f, err := os.Open(file)
	if err != nil {
		return zero, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MaxImageBytes+1))
	if err != nil {
		return zero, err
	}
	if len(b) > MaxImageBytes {
		return zero, fmt.Errorf("image exceeds 5 MiB")
	}
	mime := http.DetectContentType(b)
	switch mime {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
	default:
		return zero, fmt.Errorf("invalid image signature: expected PNG, JPEG, GIF or WebP")
	}
	return provider.Block{Type: "image", Image: &provider.Image{MIME: mime, Data: base64.StdEncoding.EncodeToString(b)}}, nil
}
