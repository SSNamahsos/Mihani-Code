package ui

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/atotto/clipboard"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/reflow/truncate"

	"github.com/SSNamahsos/Mihani-Code/internal/agent"
)

var (
	errNoClipboardImage = errors.New("no image in clipboard")
	// Overridable in tests so clipboard unit tests never touch the OS clipboard.
	readClipboardImageFn = readSystemClipboardImage
)

// quotedAtMentionRe matches @"path with spaces/img.png" or @'path/img.png'
// as well as standard @path/to/img.png tokens.
var quotedAtMentionRe = regexp.MustCompile(`@"([^"]+)"|@'([^']+)'|@([A-Za-z0-9_\-./\\:]+)`)

// parseImageFilePath cleans a dragged-and-dropped or pasted local image path
// (stripping surrounding quotes, PowerShell "& " prefix, file:// URI encoding,
// and Unix backslash-escaped spaces) and returns the resolved path if it points
// to an existing supported image file.
func parseImageFilePath(raw, root string) (string, bool) {
	// Classic Windows console / ConPTY pastes can carry leading NUL or control
	// bytes; strip them before checking the filesystem.
	s := strings.TrimSpace(strings.TrimPrefix(stripControls(raw, false), "\ufeff"))
	if s == "" || strings.ContainsAny(s, "\r\n") {
		return "", false
	}
	// PowerShell drag-and-drop sometimes prepends "& " before a quoted path.
	if strings.HasPrefix(s, "& ") {
		s = strings.TrimSpace(strings.TrimPrefix(s, "& "))
	}
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			s = s[1 : len(s)-1]
		}
	}
	if strings.HasPrefix(strings.ToLower(s), "file://") {
		if u, err := url.Parse(s); err == nil {
			p := u.Path
			if unesc, uerr := url.PathUnescape(p); uerr == nil {
				p = unesc
			}
			// Windows file:///C:/... produces a leading slash before drive letter.
			if runtime.GOOS == "windows" && len(p) >= 3 && p[0] == '/' && p[2] == ':' {
				p = p[1:]
			}
			s = filepath.FromSlash(p)
		}
	}
	if runtime.GOOS != "windows" {
		s = strings.ReplaceAll(s, `\ `, " ")
	}
	s = strings.TrimSpace(s)
	if s == "" || !agent.IsImagePath(s) {
		return "", false
	}
	full := s
	if !filepath.IsAbs(full) && root != "" {
		full = filepath.Join(root, full)
	}
	full = filepath.Clean(full)
	info, err := os.Stat(full)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	return full, true
}

// extractImageMentions finds any @image.png / @"my image.png" references in
// prompt, loads them via agent.LoadImageFile, and returns the combined image
// list alongside any non-fatal warnings. Already-attached images (same path)
// are not duplicated.
func extractImageMentions(prompt, root string, existing []agent.ImageAttachment) ([]agent.ImageAttachment, []string) {
	out := make([]agent.ImageAttachment, 0, len(existing))
	seen := map[string]bool{}
	for _, img := range existing {
		out = append(out, img)
		if img.Path != "" {
			seen[filepath.Clean(img.Path)] = true
		}
	}
	if !strings.Contains(prompt, "@") {
		return out, nil
	}
	var warnings []string
	for _, m := range quotedAtMentionRe.FindAllStringSubmatch(prompt, -1) {
		raw := firstNonEmptyStr(m[1], m[2], m[3])
		if raw == "" || !agent.IsImagePath(raw) {
			continue
		}
		if len(out) >= agent.MaxImagesPerTurn {
			warnings = append(warnings, fmt.Sprintf("max %d images per message — skipped %s", agent.MaxImagesPerTurn, filepath.Base(raw)))
			continue
		}
		att, err := agent.LoadImageFile(raw, root)
		if err != nil {
			warnings = append(warnings, err.Error())
			continue
		}
		clean := filepath.Clean(att.Path)
		if seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, att)
	}
	return out, warnings
}

// trailingImagePathRe matches an absolute or quoted local image file path at
// the end of a prompt (e.g. dragged onto the terminal after some text).
var trailingImagePathRe = regexp.MustCompile(`(?i)(?:^|\s)((?:&\s+)?(?:"[^"]+\.(?:png|jpe?g|jfif|webp|gif)"|'[^']+\.(?:png|jpe?g|jfif|webp|gif)'|file://[^\s]+\.(?:png|jpe?g|jfif|webp|gif)|[A-Za-z]:[\\/][^\s"']+\.(?:png|jpe?g|jfif|webp|gif)|/[^\s"']+\.(?:png|jpe?g|jfif|webp|gif)))\s*$`)

// inlineImagePathRe finds any quoted or absolute local image path embedded
// anywhere inside a submitted prompt.
var inlineImagePathRe = regexp.MustCompile(`(?i)(?:&\s+)?(?:"[^"]+\.(?:png|jpe?g|jfif|webp|gif)"|'[^']+\.(?:png|jpe?g|jfif|webp|gif)'|file://[^\s]+\.(?:png|jpe?g|jfif|webp|gif)|[A-Za-z]:[\\/][^\s"']+\.(?:png|jpe?g|jfif|webp|gif)|/[^\s"']+\.(?:png|jpe?g|jfif|webp|gif))`)

// extractInlineImagePaths finds bare local image file paths embedded in prompt
// (e.g. "fix this C:\Users\pc\Downloads\bug.jpg"), attaches them if they exist
// on disk, and removes the raw path text from the prompt.
func extractInlineImagePaths(prompt, root string, existing []agent.ImageAttachment) (string, []agent.ImageAttachment, []string) {
	out := make([]agent.ImageAttachment, 0, len(existing))
	seen := map[string]bool{}
	for _, img := range existing {
		out = append(out, img)
		if img.Path != "" {
			seen[filepath.Clean(img.Path)] = true
		}
	}
	var warnings []string
	cleaned := inlineImagePathRe.ReplaceAllStringFunc(prompt, func(match string) string {
		imgPath, ok := parseImageFilePath(match, root)
		if !ok {
			return match
		}
		if len(out) >= agent.MaxImagesPerTurn {
			warnings = append(warnings, fmt.Sprintf("max %d images per message — skipped %s", agent.MaxImagesPerTurn, filepath.Base(imgPath)))
			return ""
		}
		clean := filepath.Clean(imgPath)
		if seen[clean] {
			return ""
		}
		att, err := agent.LoadImageFile(imgPath, root)
		if err != nil {
			warnings = append(warnings, err.Error())
			return match
		}
		seen[clean] = true
		out = append(out, att)
		return ""
	})
	cleaned = strings.TrimSpace(cleaned)
	return cleaned, out, warnings
}

// absorbComposerImagePath inspects the live composer text after any keystroke
// or paste. On Windows Terminal, drag-and-drop delivers file paths as raw
// KeyRunes or chunked pastes, so inspecting the composer buffer catches
// dropped image paths immediately — both on an empty composer and appended
// after existing prompt text — and converts them into clean image attachments.
func (m *Model) absorbComposerImagePath() bool {
	if m.input == nil || m.showCommands() || m.showAtPicker() {
		return false
	}
	val := stripControls(m.input.Value(), false)
	if strings.TrimSpace(val) == "" {
		return false
	}
	// Case 0: multi-line drop where every non-empty line is a valid image path.
	if strings.Contains(val, "\n") {
		lines := strings.Split(val, "\n")
		var paths []string
		allImages := true
		for _, line := range lines {
			if strings.TrimSpace(line) == "" {
				continue
			}
			if p, ok := parseImageFilePath(line, m.root); ok {
				paths = append(paths, p)
			} else {
				allImages = false
				break
			}
		}
		if allImages && len(paths) > 0 {
			m.input.Reset()
			m.resizeComposer()
			attached := false
			for _, p := range paths {
				if m.attachImagePath(p) {
					attached = true
				}
			}
			if attached {
				m.lastImageAbsorbAt = time.Now()
			}
			return attached
		}
	}
	// Case 1: entire composer is a dropped/pasted local image path.
	if imgPath, ok := parseImageFilePath(val, m.root); ok {
		m.input.Reset()
		m.resizeComposer()
		if m.attachImagePath(imgPath) {
			m.lastImageAbsorbAt = time.Now()
			return true
		}
		return false
	}
	// Case 2: user typed text first, then dragged an absolute/quoted image path at the end.
	loc := trailingImagePathRe.FindStringSubmatchIndex(val)
	if len(loc) < 4 {
		return false
	}
	candidate := val[loc[2]:loc[3]]
	// Never hijack an explicit @file mention — those are handled cleanly on send.
	if loc[2] > 0 && val[loc[2]-1] == '@' {
		return false
	}
	imgPath, ok := parseImageFilePath(candidate, m.root)
	if !ok {
		return false
	}
	prefix := strings.TrimRight(val[:loc[2]], " \t")
	if prefix != "" {
		prefix += " "
	}
	m.input.SetValue(prefix)
	m.resizeComposer()
	if m.attachImagePath(imgPath) {
		m.lastImageAbsorbAt = time.Now()
		return true
	}
	return false
}

func (m *Model) attachImage(att agent.ImageAttachment) bool {
	if len(m.pendingImages) >= agent.MaxImagesPerTurn {
		m.notify(fmt.Sprintf("max %d images per message (/image clear to reset)", agent.MaxImagesPerTurn))
		return false
	}
	if att.Path != "" {
		clean := filepath.Clean(att.Path)
		for _, prev := range m.pendingImages {
			if prev.Path != "" && filepath.Clean(prev.Path) == clean {
				m.notify("already attached: " + att.Name)
				return true
			}
		}
	}
	m.pendingImages = append(m.pendingImages, att)
	m.relayout()
	m.notify(fmt.Sprintf("Attached %s — type your prompt and press Enter", att.DisplayLabel()))
	return true
}

func (m *Model) attachImagePath(raw string) bool {
	cleaned := strings.TrimSpace(raw)
	if p, ok := parseImageFilePath(cleaned, m.root); ok {
		cleaned = p
	}
	att, err := agent.LoadImageFile(cleaned, m.root)
	if err != nil {
		m.notify("image: " + err.Error())
		return false
	}
	return m.attachImage(att)
}

// attachClipboardImage tries to grab an image (or copied image file) from the
// OS clipboard and attach it to pendingImages. Returns attached=false when the
// clipboard does not hold an image so callers can fall back to text paste.
func (m *Model) attachClipboardImage() (attached bool, err error) {
	data, name, err := readClipboardImageFn()
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(name) == "" {
		m.pendingImageSeq++
		name = fmt.Sprintf("clipboard-%d.png", m.pendingImageSeq)
	}
	att, err := agent.ImageFromBytes(name, data)
	if err != nil {
		return false, err
	}
	return m.attachImage(att), nil
}

// handleSmartPaste handles Ctrl+V / Alt+V / /paste: checks for a clipboard
// image (or copied image file) first, then checks if clipboard text is a single
// dragged/copied local image path, and otherwise pastes text into the composer.
func (m *Model) handleSmartPaste(fromCommand bool) {
	if ok, err := m.attachClipboardImage(); ok {
		return
	} else if err != nil && !errors.Is(err, errNoClipboardImage) && fromCommand {
		// Only surface hard clipboard-image errors if text clipboard is also empty.
		_ = err
	}
	text, err := clipboard.ReadAll()
	if err != nil {
		if fromCommand {
			m.appendBlock(&block{kind: blockError, content: "clipboard: " + err.Error()})
		} else {
			m.notify("clipboard unavailable: " + err.Error())
		}
		return
	}
	if strings.TrimSpace(text) == "" {
		m.notify("clipboard is empty (no text or image)")
		return
	}
	if imgPath, ok := parseImageFilePath(text, m.root); ok {
		m.attachImagePath(imgPath)
		return
	}
	cleaned := strings.TrimRight(stripControls(text, false), "\r\n")
	m.input.InsertString(cleaned)
	m.resizeComposer()
	if lines := strings.Count(cleaned, "\n") + 1; lines > 1 {
		m.notify(fmt.Sprintf("pasted %d lines — enter sends the whole thing", lines))
	}
}

func (m *Model) attachmentStripHeight() int {
	if len(m.pendingImages) == 0 {
		return 0
	}
	return 1
}

func (m *Model) attachmentStripView() string {
	if len(m.pendingImages) == 0 {
		return ""
	}
	badgeStyle := lipgloss.NewStyle().
		Foreground(colBright).
		Background(lipgloss.Color("#2a2f3a")).
		Padding(0, 1)
	chips := make([]string, 0, len(m.pendingImages))
	for i, img := range m.pendingImages {
		chips = append(chips, badgeStyle.Render(fmt.Sprintf("📎 [%d] %s", i+1, img.DisplayLabel())))
	}
	hint := lipgloss.NewStyle().Foreground(colFaint).Render("  bksp remove · /image clear")
	line := " " + strings.Join(chips, " ") + hint
	return truncate.String(line, uint(maxInt(20, m.width-2)))
}

// readSystemClipboardImage attempts to read an image (PNG/JPEG/WebP/GIF) or a
// copied image file path from the OS clipboard without requiring CGO.
func readSystemClipboardImage() ([]byte, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	switch runtime.GOOS {
	case "windows":
		return readWindowsClipboardImage(ctx)
	case "darwin":
		return readMacClipboardImage(ctx)
	default:
		return readLinuxClipboardImage(ctx)
	}
}

func readWindowsClipboardImage(ctx context.Context) ([]byte, string, error) {
	script := `
Add-Type -AssemblyName System.Windows.Forms
Add-Type -AssemblyName System.Drawing
if ([System.Windows.Forms.Clipboard]::ContainsImage()) {
  $img = [System.Windows.Forms.Clipboard]::GetImage()
  $ms = New-Object System.IO.MemoryStream
  $img.Save($ms, [System.Drawing.Imaging.ImageFormat]::Png)
  [Console]::Out.Write("IMG:" + [Convert]::ToBase64String($ms.ToArray()))
  $ms.Dispose()
  $img.Dispose()
  exit 0
}
if ([System.Windows.Forms.Clipboard]::ContainsFileDropList()) {
  $files = [System.Windows.Forms.Clipboard]::GetFileDropList()
  foreach ($f in $files) {
    if ($f -match '\.(png|jpe?g|webp|gif)$') {
      [Console]::Out.Write("FILE:" + $f)
      exit 0
    }
  }
}
exit 3
`
	cmd := exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-STA", "-Command", script)
	out, err := cmd.Output()
	if err != nil {
		return nil, "", errNoClipboardImage
	}
	s := strings.TrimSpace(string(out))
	if strings.HasPrefix(s, "IMG:") {
		raw, decErr := base64.StdEncoding.DecodeString(strings.TrimPrefix(s, "IMG:"))
		if decErr != nil || len(raw) == 0 {
			return nil, "", errNoClipboardImage
		}
		return raw, "", nil
	}
	if strings.HasPrefix(s, "FILE:") {
		p := strings.TrimSpace(strings.TrimPrefix(s, "FILE:"))
		data, rerr := os.ReadFile(p)
		if rerr != nil || len(data) == 0 {
			return nil, "", rerr
		}
		return data, filepath.Base(p), nil
	}
	return nil, "", errNoClipboardImage
}

func readMacClipboardImage(ctx context.Context) ([]byte, string, error) {
	if p, err := exec.LookPath("pngpaste"); err == nil {
		if out, runErr := exec.CommandContext(ctx, p, "-").Output(); runErr == nil && len(out) > 0 {
			return out, "", nil
		}
	}
	tmp := filepath.Join(os.TempDir(), fmt.Sprintf("mihani-clip-%d.png", time.Now().UnixNano()))
	defer os.Remove(tmp)
	script := fmt.Sprintf(`set f to POSIX file %q
try
  set d to the clipboard as «class PNGf»
  set h to open for access f with write permission
  write d to h
  close access h
on error
  error "no_image"
end try`, tmp)
	if err := exec.CommandContext(ctx, "osascript", "-e", script).Run(); err != nil {
		return nil, "", errNoClipboardImage
	}
	data, err := os.ReadFile(tmp)
	if err != nil || len(data) == 0 {
		return nil, "", errNoClipboardImage
	}
	return data, "", nil
}

func readLinuxClipboardImage(ctx context.Context) ([]byte, string, error) {
	if p, err := exec.LookPath("wl-paste"); err == nil {
		if out, runErr := exec.CommandContext(ctx, p, "--no-newline", "--type", "image/png").Output(); runErr == nil && len(out) > 0 {
			return out, "", nil
		}
	}
	if p, err := exec.LookPath("xclip"); err == nil {
		if out, runErr := exec.CommandContext(ctx, p, "-selection", "clipboard", "-t", "image/png", "-o").Output(); runErr == nil && len(out) > 0 {
			return out, "", nil
		}
	}
	return nil, "", errNoClipboardImage
}
