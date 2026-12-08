package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SSNamahsos/Mihani-Code/internal/config"
)

// Minimal valid 1x1 PNG file bytes.
var tinyPNG = []byte{
	0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
	0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4,
	0x89, 0x00, 0x00, 0x00, 0x0a, 0x49, 0x44, 0x41,
	0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
	0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00,
	0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae,
	0x42, 0x60, 0x82,
}

func TestBuildUserMessageFormatsAndTokenEstimate(t *testing.T) {
	att, err := ImageFromBytes("shot.png", tinyPNG)
	if err != nil {
		t.Fatal(err)
	}
	if att.MediaType != "image/png" || att.Base64 == "" {
		t.Fatalf("unexpected attachment: %+v", att)
	}

	// OpenAI format: text + image_url data URI.
	openMsg := BuildUserMessage("what is in this screenshot?", []ImageAttachment{att}, "openai")
	parts, ok := openMsg["content"].([]map[string]any)
	if !ok || len(parts) != 2 {
		t.Fatalf("expected 2 openai content parts, got %#v", openMsg["content"])
	}
	if parts[0]["type"] != "text" || parts[1]["type"] != "image_url" {
		t.Fatalf("unexpected openai part types: %#v", parts)
	}
	imgObj, _ := parts[1]["image_url"].(map[string]any)
	if !strings.HasPrefix(imgObj["url"].(string), "data:image/png;base64,") {
		t.Fatalf("unexpected data url: %v", imgObj["url"])
	}

	// Anthropic format: image source base64 + text.
	anthMsg := BuildUserMessage("check layout", []ImageAttachment{att}, "anthropic")
	aparts, ok := anthMsg["content"].([]map[string]any)
	if !ok || len(aparts) != 2 {
		t.Fatalf("expected 2 anthropic content parts, got %#v", anthMsg["content"])
	}
	if aparts[0]["type"] != "image" || aparts[1]["type"] != "text" {
		t.Fatalf("unexpected anthropic part types: %#v", aparts)
	}

	// Token estimation should stay bounded around ~1000 tokens per image,
	// not scale with raw base64 length.
	bigAtt := ImageAttachment{
		Name:      "big.png",
		MediaType: "image/png",
		Base64:    strings.Repeat("A", 400_000),
		SizeBytes: 300_000,
	}
	bigMsg := BuildUserMessage("hi", []ImageAttachment{bigAtt}, "openai")
	if tok := estimateMessageTokens(bigMsg); tok > 2000 {
		t.Fatalf("estimateMessageTokens inflated by base64: got %d, want <2000", tok)
	}
	if sz := contentSize(bigMsg["content"]); sz > 5000 {
		t.Fatalf("contentSize inflated by base64: got %d, want <5000", sz)
	}

	// ExtractUserParts pulls text + image count cleanly.
	txt, cnt, isTool := ExtractUserParts(openMsg["content"])
	if isTool || cnt != 1 || txt != "what is in this screenshot?" {
		t.Fatalf("ExtractUserParts = (%q, %d, %v)", txt, cnt, isTool)
	}
}

func TestSendWithImagesDeliversOpenAIImageURL(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "bug.png")
	if err := os.WriteFile(imgPath, tinyPNG, 0644); err != nil {
		t.Fatal(err)
	}
	att, err := LoadImageFile("bug.png", dir)
	if err != nil {
		t.Fatal(err)
	}

	var receivedHasImage bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []map[string]any `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err == nil {
			for _, m := range body.Messages {
				if m["role"] == "user" {
					if _, cnt, _ := ExtractUserParts(m["content"]); cnt == 1 {
						receivedHasImage = true
					}
				}
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"I see the screenshot.\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\"}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	a := &Agent{
		Root: dir,
		Cfg: config.Config{
			CurrentProvider: "test",
			CurrentModel:    "vision-1",
			MaxTokens:       1024,
			Providers: map[string]config.Provider{
				"test": {Type: "openai", BaseURL: srv.URL, Models: []string{"vision-1"}},
			},
		},
	}
	var reply strings.Builder
	err = a.SendWithImages(context.Background(), "describe this", "ask", []ImageAttachment{att}, nil, func(ev Event) {
		if ev.Kind == "text" {
			reply.WriteString(ev.Text)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if !receivedHasImage {
		t.Fatal("provider request did not include multimodal image_url payload")
	}
	if reply.String() != "I see the screenshot." {
		t.Fatalf("reply = %q", reply.String())
	}
}
