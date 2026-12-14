package agent

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

const (
	// MaxImageBytes caps a single attached image so memory and request bodies
	// remain well-behaved across providers.
	MaxImageBytes = 10 * 1024 * 1024
	// MaxImagesPerTurn caps how many images can ride in one user turn.
	MaxImagesPerTurn = 6
	// imageTokenEstimate is the approximate token cost counted per attached
	// image in the local context meter (instead of dividing raw base64 length).
	imageTokenEstimate = 1000
	imageCharEstimate  = 4000
)

// ImageAttachment holds one validated image ready to send to a vision-capable
// provider (OpenAI-compatible image_url or Anthropic base64 image block).
type ImageAttachment struct {
	Name      string
	Path      string
	MediaType string
	Base64    string
	SizeBytes int
}

// DisplayLabel returns a concise human-readable badge such as "shot.png (142 KB)".
func (img ImageAttachment) DisplayLabel() string {
	name := strings.TrimSpace(img.Name)
	if name == "" {
		name = "image"
	}
	if img.SizeBytes <= 0 {
		return name
	}
	return fmt.Sprintf("%s (%s)", name, FormatImageSize(img.SizeBytes))
}

// FormatImageSize renders a byte count compactly (e.g. "245 KB", "1.4 MB").
func FormatImageSize(n int) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%d KB", (n+512)/1024)
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// IsImagePath reports whether path has a supported image file extension.
func IsImagePath(path string) bool {
	return mediaTypeForExt(filepath.Ext(strings.TrimSpace(path))) != ""
}

func mediaTypeForExt(ext string) string {
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg", ".jfif":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	default:
		return ""
	}
}

func detectImageMediaType(data []byte, fallbackName string) string {
	if len(data) > 0 {
		detected := http.DetectContentType(data)
		switch detected {
		case "image/png", "image/jpeg", "image/webp", "image/gif":
			return detected
		}
	}
	return mediaTypeForExt(filepath.Ext(fallbackName))
}

// LoadImageFile reads and validates a local image file (relative to root if
// not absolute) and returns an ImageAttachment ready for SendWithImages.
func LoadImageFile(path, root string) (ImageAttachment, error) {
	rawPath := strings.TrimSpace(path)
	if rawPath == "" {
		return ImageAttachment{}, fmt.Errorf("empty image path")
	}
	full := rawPath
	if !filepath.IsAbs(full) && root != "" {
		full = filepath.Join(root, full)
	}
	full = filepath.Clean(full)

	info, err := os.Stat(full)
	if err != nil {
		return ImageAttachment{}, fmt.Errorf("image not found: %s", rawPath)
	}
	if !info.Mode().IsRegular() {
		return ImageAttachment{}, fmt.Errorf("not a regular file: %s", rawPath)
	}
	if info.Size() == 0 {
		return ImageAttachment{}, fmt.Errorf("image file is empty: %s", filepath.Base(full))
	}
	if info.Size() > MaxImageBytes {
		return ImageAttachment{}, fmt.Errorf("image %s is too large (%s, max %s)",
			filepath.Base(full), FormatImageSize(int(info.Size())), FormatImageSize(MaxImageBytes))
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return ImageAttachment{}, fmt.Errorf("could not read image %s: %w", filepath.Base(full), err)
	}
	att, err := ImageFromBytes(filepath.Base(full), data)
	if err != nil {
		return ImageAttachment{}, err
	}
	att.Path = full
	return att, nil
}

// ImageFromBytes validates raw image bytes (e.g. from the clipboard) and
// wraps them as an ImageAttachment.
func ImageFromBytes(name string, data []byte) (ImageAttachment, error) {
	if len(data) == 0 {
		return ImageAttachment{}, fmt.Errorf("image data is empty")
	}
	if len(data) > MaxImageBytes {
		return ImageAttachment{}, fmt.Errorf("image is too large (%s, max %s)",
			FormatImageSize(len(data)), FormatImageSize(MaxImageBytes))
	}
	mt := detectImageMediaType(data, name)
	if mt == "" {
		return ImageAttachment{}, fmt.Errorf("unsupported image format (supported: png, jpg, webp, gif)")
	}
	if strings.TrimSpace(name) == "" {
		name = "clipboard" + extForMediaType(mt)
	}
	return ImageAttachment{
		Name:      name,
		MediaType: mt,
		Base64:    base64.StdEncoding.EncodeToString(data),
		SizeBytes: len(data),
	}, nil
}

func extForMediaType(mt string) string {
	switch mt {
	case "image/jpeg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	default:
		return ".png"
	}
}

// BuildUserMessage constructs the provider-formatted user message. When images
// is empty it produces a plain string content message for full backwards
// compatibility with text-only endpoints and existing sessions.
func BuildUserMessage(prompt string, images []ImageAttachment, providerType string) map[string]any {
	if len(images) == 0 {
		return map[string]any{"role": "user", "content": prompt}
	}
	text := strings.TrimSpace(prompt)
	if text == "" {
		text = "Analyze the attached image(s)."
	}
	if strings.EqualFold(providerType, "anthropic") {
		parts := make([]map[string]any, 0, len(images)+1)
		for _, img := range images {
			parts = append(parts, map[string]any{
				"type": "image",
				"source": map[string]any{
					"type":       "base64",
					"media_type": img.MediaType,
					"data":       img.Base64,
				},
			})
		}
		parts = append(parts, map[string]any{"type": "text", "text": text})
		return map[string]any{"role": "user", "content": parts}
	}
	// OpenAI-compatible multimodal content array (works across Mihani API,
	// OpenAI, OpenRouter, Gemini OpenAI endpoint, Ollama vision models, etc.).
	parts := make([]map[string]any, 0, len(images)+1)
	parts = append(parts, map[string]any{"type": "text", "text": text})
	for _, img := range images {
		parts = append(parts, map[string]any{
			"type": "image_url",
			"image_url": map[string]any{
				"url": "data:" + img.MediaType + ";base64," + img.Base64,
			},
		})
	}
	return map[string]any{"role": "user", "content": parts}
}

// ExtractUserParts pulls the display text and image count from a stored user
// message content (string or multimodal content array). Returns ok=false for
// Anthropic tool_result arrays so callers can route them separately.
func ExtractUserParts(content any) (text string, imageCount int, isToolResult bool) {
	switch c := content.(type) {
	case string:
		return c, 0, false
	case []map[string]any:
		return extractPartSlice(c)
	case []any:
		parts := make([]map[string]any, 0, len(c))
		for _, it := range c {
			if m, ok := it.(map[string]any); ok {
				parts = append(parts, m)
			}
		}
		return extractPartSlice(parts)
	}
	return "", 0, false
}

func extractPartSlice(parts []map[string]any) (string, int, bool) {
	var texts []string
	images := 0
	hasToolResult := false
	for _, part := range parts {
		switch fmt.Sprint(part["type"]) {
		case "tool_result":
			hasToolResult = true
		case "text":
			if t, ok := part["text"].(string); ok && strings.TrimSpace(t) != "" {
				texts = append(texts, t)
			}
		case "image", "image_url":
			images++
		}
	}
	if hasToolResult && len(texts) == 0 && images == 0 {
		return "", 0, true
	}
	return strings.Join(texts, "\n"), images, false
}
