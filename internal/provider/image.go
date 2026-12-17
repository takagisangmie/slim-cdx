package provider

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
)

// A provider error can echo a request, including part of the attachment.
// Also guard streamed text split across delta boundaries, before it reaches
// stdout, tools, hooks or a stored response.
func imageMarkers(msgs []Message) []string {
	var markers []string
	for _, m := range msgs {
		for _, b := range m.Content {
			if b.Image != nil && len(b.Image.Data) > 0 {
				markers = append(markers, b.Image.Data[:min(24, len(b.Image.Data))])
			}
		}
	}
	return markers
}
func decodeReply(kind string, body io.Reader, delta func(string, string), markers []string) (Result, error) {
	if len(markers) == 0 {
		return decode(kind, body, delta)
	}
	contains := func(s string) bool {
		for _, key := range markers {
			if strings.Contains(s, key) {
				return true
			}
		}
		return false
	}
	pending := map[string]string{}
	blocked := false
	filter := func(k, s string) {
		if delta == nil || blocked {
			return
		}
		text := pending[k] + s
		if contains(text) {
			blocked = true
			return
		}
		keep := 0
		for _, key := range markers {
			for i := min(len(text), len(key)-1); i > keep; i-- {
				if strings.HasSuffix(text, key[:i]) {
					keep = i
					break
				}
			}
		}
		pending[k] = text[len(text)-keep:]
		if keep < len(text) {
			delta(k, text[:len(text)-keep])
		}
	}
	out, err := decode(kind, body, filter)
	raw, _ := json.Marshal(out.Message)
	if blocked || contains(string(raw)) || err != nil && contains(err.Error()) {
		return Result{}, errors.New("provider echoed image data, response suppressed")
	}
	if err == nil && delta != nil {
		for k, tail := range pending {
			if tail != "" {
				delta(k, tail)
			}
		}
	}
	return out, err
}
