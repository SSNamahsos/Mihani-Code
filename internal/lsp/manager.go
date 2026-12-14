package lsp

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Manager lazily starts and caches one LSP Client per language for a workspace.
type Manager struct {
	root string

	mu      sync.Mutex
	clients map[string]*Client // language -> active client
	failed  map[string]time.Time
}

// NewManager creates an idle LSP manager bound to workspace root.
// No subprocess is spawned until a file is edited or Mihani_LSP is called.
func NewManager(root string) *Manager {
	return &Manager{
		root:    root,
		clients: map[string]*Client{},
		failed:  map[string]time.Time{},
	}
}

// Close shuts down every active language server cleanly.
func (m *Manager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	clients := make([]*Client, 0, len(m.clients))
	for lang, cl := range m.clients {
		clients = append(clients, cl)
		delete(m.clients, lang)
	}
	m.mu.Unlock()
	for _, cl := range clients {
		cl.Close()
	}
}

// ActiveLanguages returns a sorted list of languages with a live LSP server.
func (m *Manager) ActiveLanguages() []string {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.clients))
	for lang, cl := range m.clients {
		if cl != nil && cl.Alive() {
			out = append(out, lang)
		}
	}
	sort.Strings(out)
	return out
}

// Status reports detected workspace languages, installed servers, and running state.
func (m *Manager) Status() []ServerStatus {
	active := map[string]bool{}
	if m != nil {
		for _, lang := range m.ActiveLanguages() {
			active[lang] = true
		}
		return DetectWorkspace(m.root, active)
	}
	return nil
}

// ClientForFile returns (or lazily starts) the LSP Client for filePath.
// Returns (nil, nil) if no language server is installed for that file's language.
func (m *Manager) ClientForFile(ctx context.Context, filePath string) (*Client, string, error) {
	if m == nil {
		return nil, "", nil
	}
	lang := ServerKeyForFile(filePath)
	if lang == "" {
		return nil, "", nil
	}
	return m.clientForLanguage(ctx, lang)
}

func (m *Manager) clientForLanguage(ctx context.Context, lang string) (*Client, string, error) {
	m.mu.Lock()
	if cl, ok := m.clients[lang]; ok && cl != nil && cl.Alive() {
		name := cl.spec.Name
		m.mu.Unlock()
		return cl, name, nil
	}
	// Back off briefly if a server just failed to start so edits stay snappy.
	if failedAt, ok := m.failed[lang]; ok && time.Since(failedAt) < 30*time.Second {
		m.mu.Unlock()
		return nil, "", nil
	}
	m.mu.Unlock()

	spec, bin, ok := ResolveServerForLanguage(lang)
	if !ok {
		return nil, RecommendedServerName(lang), nil
	}
	cl, err := StartClient(ctx, spec, bin, m.root)
	if err != nil {
		m.mu.Lock()
		m.failed[lang] = time.Now()
		m.mu.Unlock()
		return nil, spec.Name, err
	}
	m.mu.Lock()
	if prev, exists := m.clients[lang]; exists && prev != nil && prev.Alive() {
		m.mu.Unlock()
		cl.Close()
		return prev, prev.spec.Name, nil
	}
	m.clients[lang] = cl
	delete(m.failed, lang)
	m.mu.Unlock()
	return cl, spec.Name, nil
}

// DiagnosticsForFile returns formatted error/warning diagnostics for filePath
// from its language server, or "" when no server is installed or no errors exist.
func (m *Manager) DiagnosticsForFile(ctx context.Context, filePath string, wait time.Duration) string {
	if m == nil {
		return ""
	}
	dctx, cancel := context.WithTimeout(ctx, maxDuration(wait+2*time.Second, 4*time.Second))
	defer cancel()
	cl, _, err := m.ClientForFile(dctx, filePath)
	if err != nil || cl == nil {
		return ""
	}
	diags, err := cl.Diagnostics(dctx, filePath, wait)
	if err != nil || len(diags) == 0 {
		return ""
	}
	return FormatDiagnostics(diags, m.root, 12)
}

// WorkspaceSymbols searches symbols across running servers, or starts the
// primary installed server for the workspace if none is running yet.
func (m *Manager) WorkspaceSymbols(ctx context.Context, query string) ([]Symbol, error) {
	if m == nil {
		return nil, nil
	}
	langs := m.ActiveLanguages()
	if len(langs) == 0 {
		for _, st := range DetectWorkspace(m.root, nil) {
			if st.Installed {
				langs = append(langs, st.Language)
				break
			}
		}
	}
	var all []Symbol
	for _, lang := range langs {
		cl, _, err := m.clientForLanguage(ctx, lang)
		if err != nil || cl == nil {
			continue
		}
		syms, err := cl.WorkspaceSymbols(ctx, query)
		if err == nil {
			all = append(all, syms...)
		}
	}
	return all, nil
}

// FormatDiagnostics renders LSP diagnostics concisely (Errors & Warnings first).
func FormatDiagnostics(diags []Diagnostic, root string, maxItems int) string {
	filtered := make([]Diagnostic, 0, len(diags))
	for _, d := range diags {
		// Keep Errors (1) and Warnings (2); drop noisy Info/Hints in edit output.
		if d.Severity <= 2 {
			filtered = append(filtered, d)
		}
	}
	if len(filtered) == 0 {
		return ""
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		if filtered[i].Severity != filtered[j].Severity {
			return filtered[i].Severity < filtered[j].Severity
		}
		return filtered[i].Line < filtered[j].Line
	})
	if maxItems <= 0 {
		maxItems = 15
	}
	shown := filtered
	extra := 0
	if len(shown) > maxItems {
		extra = len(shown) - maxItems
		shown = shown[:maxItems]
	}
	var b strings.Builder
	for _, d := range shown {
		sev := "error"
		if d.Severity == 2 {
			sev = "warning"
		}
		rel := displayRel(root, d.File)
		src := ""
		if d.Source != "" {
			src = " [" + d.Source + "]"
		}
		fmt.Fprintf(&b, "%s:%d:%d: %s: %s%s\n", rel, d.Line, d.Col, sev, firstSingleLine(d.Message), src)
	}
	if extra > 0 {
		fmt.Fprintf(&b, "… and %d more diagnostic(s)\n", extra)
	}
	return strings.TrimRight(b.String(), "\n")
}

// FormatLocations renders definition/reference results concisely.
func FormatLocations(locs []Location, root string, maxItems int) string {
	if len(locs) == 0 {
		return "No locations found."
	}
	if maxItems <= 0 {
		maxItems = 40
	}
	shown := locs
	extra := 0
	if len(shown) > maxItems {
		extra = len(shown) - maxItems
		shown = shown[:maxItems]
	}
	var b strings.Builder
	for _, loc := range shown {
		fmt.Fprintf(&b, "%s:%d:%d\n", displayRel(root, loc.File), loc.Line, loc.Col)
	}
	if extra > 0 {
		fmt.Fprintf(&b, "… and %d more location(s)\n", extra)
	}
	return strings.TrimRight(b.String(), "\n")
}

// FormatSymbols renders document or workspace symbols cleanly.
func FormatSymbols(syms []Symbol, root string, maxItems int) string {
	if len(syms) == 0 {
		return "No symbols found."
	}
	if maxItems <= 0 {
		maxItems = 60
	}
	shown := syms
	extra := 0
	if len(shown) > maxItems {
		extra = len(shown) - maxItems
		shown = shown[:maxItems]
	}
	var b strings.Builder
	for _, s := range shown {
		name := s.Name
		if s.Container != "" {
			name = s.Container + "." + name
		}
		if s.File != "" {
			fmt.Fprintf(&b, "%-10s %-34s %s:%d\n", s.Kind, name, displayRel(root, s.File), s.Line)
		} else {
			fmt.Fprintf(&b, "%-10s %-34s L%d\n", s.Kind, name, s.Line)
		}
	}
	if extra > 0 {
		fmt.Fprintf(&b, "… and %d more symbol(s)\n", extra)
	}
	return strings.TrimRight(b.String(), "\n")
}

func displayRel(root, p string) string {
	if root != "" && p != "" {
		if rel, err := filepath.Rel(root, p); err == nil && !strings.HasPrefix(rel, "..") {
			return filepath.ToSlash(rel)
		}
	}
	return p
}

func firstSingleLine(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return strings.TrimSpace(s)
}

func maxDuration(a, b time.Duration) time.Duration {
	if a > b {
		return a
	}
	return b
}
