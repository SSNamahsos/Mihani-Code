package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/SSNamahsos/Mihani-Code/internal/agent"
)

var testPNGBytes = []byte{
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

func TestSilentStartupRefreshPreservesWelcomeAndHidesSidebarUntilChat(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	m := newTestModel(128, 36)
	m.cfg = signedInTestCfg()
	if !m.onHome() {
		t.Fatal("fresh model should start on home screen")
	}
	if m.showSidebar() {
		t.Fatal("sidebar must stay hidden on welcome screen")
	}

	// Background startup model refresh must NOT append an info block or hide welcome.
	m.finishRefresh(refreshMsg{
		silent: true,
		results: map[string]refreshResult{
			"mihani": {models: []string{"Mihani/Model-A", "Mihani/Model-B"}},
		},
	})
	if !m.onHome() {
		t.Fatal("silent startup refresh dismissed the welcome screen")
	}
	if m.showSidebar() {
		t.Fatal("sidebar opened after silent startup refresh")
	}

	// Even a non-chat info block (like /usage or /help) must NOT auto-open sidebar.
	m.appendBlock(&block{kind: blockInfo, content: "usage summary"})
	if m.showSidebar() {
		t.Fatal("sidebar must stay hidden until a chat message exists")
	}

	// Once a user message arrives, sidebar opens automatically on wide terminals.
	m.appendBlock(&block{kind: blockUser, content: "hello"})
	if !m.showSidebar() {
		t.Fatal("sidebar should auto-open on wide terminal once chat starts")
	}
}

func TestImageAttachmentPasteDragDropAndMentions(t *testing.T) {
	root := t.TempDir()
	imgPath := filepath.Join(root, "ui shot.png")
	if err := os.WriteFile(imgPath, testPNGBytes, 0644); err != nil {
		t.Fatal(err)
	}
	plainImg := filepath.Join(root, "logo.png")
	if err := os.WriteFile(plainImg, testPNGBytes, 0644); err != nil {
		t.Fatal(err)
	}

	m := newTestModel(110, 34)
	m.root = root

	// 1. PowerShell-style drag-drop path via bracketed paste attaches image directly.
	dragged := "& '" + imgPath + "'"
	_, _, handled := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(dragged), Paste: true})
	if !handled {
		t.Fatal("bracketed paste of image path should be handled")
	}
	if len(m.pendingImages) != 1 || m.pendingImages[0].Name != "ui shot.png" {
		t.Fatalf("pendingImages after drag-drop = %+v", m.pendingImages)
	}
	if m.input.Value() != "" {
		t.Fatalf("dragged image path should not clutter composer, got %q", m.input.Value())
	}
	if strip := stripANSI(m.attachmentStripView()); !strings.Contains(strip, "ui shot.png") {
		t.Fatalf("attachment strip missing badge: %q", strip)
	}

	// 2. Backspace on empty composer removes last attached image.
	m.handleKey(tea.KeyMsg{Type: tea.KeyBackspace})
	if len(m.pendingImages) != 0 {
		t.Fatalf("backspace on empty composer did not remove image: %+v", m.pendingImages)
	}

	// 3. Ctrl+V attaches clipboard image when readClipboardImageFn returns PNG bytes.
	oldClip := readClipboardImageFn
	readClipboardImageFn = func() ([]byte, string, error) {
		return testPNGBytes, "", nil
	}
	t.Cleanup(func() { readClipboardImageFn = oldClip })

	m.handleKey(tea.KeyMsg{Type: tea.KeyCtrlV})
	if len(m.pendingImages) != 1 || !strings.HasPrefix(m.pendingImages[0].Name, "clipboard-") {
		t.Fatalf("ctrl+v did not attach clipboard image: %+v", m.pendingImages)
	}

	// 4. @logo.png mention extracts image and expandMentions does NOT inline PNG bytes.
	imgs, warns := extractImageMentions("fix colors in @logo.png please", root, m.pendingImages)
	if len(warns) != 0 || len(imgs) != 2 {
		t.Fatalf("extractImageMentions = (%d imgs, warns=%v)", len(imgs), warns)
	}
	if expanded := expandMentions("fix colors in @logo.png please", root); strings.Contains(expanded, "<file") {
		t.Fatalf("expandMentions must not inline binary image files: %q", expanded)
	}

	// 5. /image clear empties pending attachments.
	m.command("/image clear")
	if len(m.pendingImages) != 0 {
		t.Fatalf("/image clear left %d images", len(m.pendingImages))
	}

	// 6. Multimodal user block renders attachment chips and replay restores them.
	msg := agent.BuildUserMessage("check this bug", imgs[:1], "openai")
	m.replayUser(msg)
	if len(m.blocks) != 1 || m.blocks[0].kind != blockUser || len(m.blocks[0].attachments) != 1 {
		t.Fatalf("replayUser failed to restore multimodal user block: %+v", m.blocks)
	}
	rendered := stripANSI(m.blocks[0].render(80, ""))
	if !strings.Contains(rendered, "check this bug") || !strings.Contains(rendered, "image-1") {
		t.Fatalf("rendered user block missing text or attachment badge:\n%s", rendered)
	}
}

func TestWindowsTerminalRawKeyRuneDragDropAutoAbsorbs(t *testing.T) {
	root := t.TempDir()
	imgPath := filepath.Join(root, "mascot_2K.jpg")
	if err := os.WriteFile(imgPath, testPNGBytes, 0644); err != nil {
		t.Fatal(err)
	}

	m := newTestModel(110, 34)
	m.root = root

	// Simulate Windows Terminal drag-and-drop delivering each rune individually (Paste=false).
	for _, r := range imgPath {
		_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	// Trailing space immediately after drop should be swallowed cleanly.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeySpace})

	if len(m.pendingImages) != 1 || m.pendingImages[0].Name != "mascot_2K.jpg" {
		t.Fatalf("raw keystroke drag-drop did not attach image: %+v (composer=%q)", m.pendingImages, m.input.Value())
	}
	if m.input.Value() != "" {
		t.Fatalf("composer should be clean after drag-drop absorption, got %q", m.input.Value())
	}

	// Drag-and-drop appended after existing prompt text preserves the text.
	m.pendingImages = nil
	m.input.SetValue("fix colors in ")
	for _, r := range imgPath {
		_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	if len(m.pendingImages) != 1 {
		t.Fatalf("trailing drag-drop did not attach image: %+v (composer=%q)", m.pendingImages, m.input.Value())
	}
	if got := m.input.Value(); got != "fix colors in " {
		t.Fatalf("prompt prefix damaged after drag-drop: %q", got)
	}
}

func TestChunkedPasteControlCharsInlinePathAndF2Clipboard(t *testing.T) {
	root := t.TempDir()
	imgPath := filepath.Join(root, "logo_2K.jpg")
	if err := os.WriteFile(imgPath, testPNGBytes, 0644); err != nil {
		t.Fatal(err)
	}

	m := newTestModel(110, 34)
	m.root = root

	// 1. Chunked bracketed paste split into two Paste KeyMsgs + leading NUL.
	half := len(imgPath) / 2
	chunk1 := "\x00" + imgPath[:half]
	chunk2 := imgPath[half:]
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(chunk1), Paste: true})
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(chunk2), Paste: true})
	if len(m.pendingImages) != 1 || m.pendingImages[0].Name != "logo_2K.jpg" {
		t.Fatalf("chunked paste did not absorb image: %+v (composer=%q)", m.pendingImages, m.input.Value())
	}
	if m.input.Value() != "" {
		t.Fatalf("composer should be empty after chunked image drop, got %q", m.input.Value())
	}

	// 2. Inline image path extraction on submit strips path and attaches image.
	cleaned, imgs, warns := extractInlineImagePaths("describe "+imgPath+" please", root, nil)
	if len(warns) != 0 || len(imgs) != 1 || cleaned != "describe  please" {
		t.Fatalf("extractInlineImagePaths = (%q, %d imgs, warns=%v)", cleaned, len(imgs), warns)
	}

	// 3. F2 and Persian Alt+ر both trigger clipboard image paste.
	oldClip := readClipboardImageFn
	readClipboardImageFn = func() ([]byte, string, error) {
		return testPNGBytes, "", nil
	}
	t.Cleanup(func() { readClipboardImageFn = oldClip })

	m.pendingImages = nil
	m.handleKey(tea.KeyMsg{Type: tea.KeyF2})
	if len(m.pendingImages) != 1 {
		t.Fatalf("F2 did not attach clipboard image: %+v", m.pendingImages)
	}
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'ر'}, Alt: true})
	if len(m.pendingImages) != 2 {
		t.Fatalf("Alt+ر (Persian V) did not attach clipboard image: %+v", m.pendingImages)
	}
}
