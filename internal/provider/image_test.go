package provider

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestImagePayloads(t *testing.T) {
	image := Block{Type: "image", Image: &Image{MIME: "image/png", Data: "privateImageBase64"}}
	r := Request{System: "stable", Tools: []Tool{{"view_image", "image", Object{}}}, Messages: []Message{{Role: "user", Content: []Block{{Type: "text", Text: "first"}, image, image}}}}
	for _, kind := range []string{"anthropic", "openai", "responses"} {
		body, e := json.Marshal(Payload(kind, r))
		if e != nil {
			t.Fatal(e)
		}
		if strings.Count(string(body), image.Image.Data) != 2 {
			t.Error(kind, "attachment count")
		}
		var wire Object
		json.Unmarshal(body, &wire)
		key := "messages"
		if kind == "responses" {
			key = "input"
		}
		messages := items(wire[key])
		parts := items(object(messages[len(messages)-1])["content"])
		if len(parts) != 3 {
			t.Fatal(kind, len(parts))
		}
		b := object(parts[2])
		switch kind {
		case "anthropic":
			source := object(b["source"])
			if source["type"] != "base64" || source["data"] != image.Image.Data || source["media_type"] != "image/png" || b["cache_control"] == nil || strings.Count(string(body), "cache_control") != 3 {
				t.Fatal(kind)
			}
		case "responses":
			if b["type"] != "input_image" || b["image_url"] != image.Image.url() {
				t.Fatal(kind)
			}
		case "openai":
			if b["type"] != "image_url" || object(b["image_url"])["url"] != image.Image.url() {
				t.Fatal(kind)
			}
		}
		log, _ := json.Marshal(r.Messages)
		if strings.Contains(string(log), image.Image.Data) || strings.Contains(string(log), "cache_control") {
			t.Fatal("payload mutated history")
		}
	}
}
func TestImageEchoSuppressed(t *testing.T) {
	const marker = "privateImageBase64"
	stream := "data: " + `{"type":"response.output_text.delta","delta":"privateImage"}` + "\n\ndata: " + `{"type":"response.output_text.delta","delta":"Base64"}` + "\n\ndata: " + `{"type":"response.completed","response":{}}` + "\n\n"
	for _, body := range []string{stream, `{"error":"privateImageBase64"}`} {
		var out strings.Builder
		_, err := decodeReply("responses", strings.NewReader(body), func(_, s string) { out.WriteString(s) }, []string{marker})
		if err == nil || strings.Contains(err.Error(), marker) || out.Len() != 0 {
			t.Fatal("image echo not suppressed")
		}
	}
}
