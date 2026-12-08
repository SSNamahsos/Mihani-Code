package ui

import (
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/SSNamahsos/Mihani-Code/internal/config"
	"github.com/SSNamahsos/Mihani-Code/internal/providers"
	"github.com/SSNamahsos/Mihani-Code/internal/secrets"
)

var connectPlaceholders = [3]string{
	"Provider ID, e.g. local-qwen",
	"Base URL, e.g. https://api.example.com/v1",
	"API key (leave blank for local providers)",
}

var connectLabels = [3]string{"Provider ID", "Base URL", "API key"}

// sanitizeField cleans a value typed (or pasted) into a single-line field.
// The classic Windows console delivers a clipboard paste with a leading NUL
// byte, so the pasted base URL arrived as "\x00https://…" and net/url rejected
// it with `invalid control character in URL` — dead-ending /connect. Strip
// every control character (line breaks and tabs included, this is one line)
// and trim spaces, so whatever the terminal hands over cannot corrupt it.
func sanitizeField(s string) string {
	return strings.TrimSpace(stripControls(s, true))
}

// stripControls removes control characters that never belong in typed text.
// With strictLines (single-line fields) it also removes \n, \r and \t;
// otherwise newlines and tabs are preserved so multi-line pastes into the
// composer keep their shape.
func stripControls(s string, strictLines bool) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\n' || r == '\t' {
			if strictLines {
				continue
			}
			b.WriteRune(r)
			continue
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (m *Model) openConnect() {
	m.closeOverlay()
	m.connectOpen = true
	m.connecting = false
	m.connectField = 0
	m.connectFields = [3]string{"", "", ""}
	m.connectName, m.connectURL = "", ""
	m.connectError = ""
	m.connectInput.Reset()
	m.connectInput.Placeholder = connectPlaceholders[0]
	m.connectInput.SetWidth(minInt(58, maxInt(20, m.width-20)))
	m.connectInput.Focus()
}

func (m *Model) closeConnect() {
	m.connectOpen = false
	m.connecting = false
	m.connectField = 0
	m.connectFields = [3]string{"", "", ""}
	m.connectError = ""
	m.connectInput.Blur()
	m.connectInput.Reset()
}

func (m *Model) updateConnectKey(key tea.KeyMsg) tea.Cmd {
	if m.connecting {
		return nil
	}
	switch key.String() {
	case "esc":
		m.closeConnect()
		return nil
	case "tab", "down":
		m.saveConnectField()
		m.connectField = mod(m.connectField+1, len(connectLabels))
		m.loadConnectField()
		return nil
	case "shift+tab", "up":
		m.saveConnectField()
		m.connectField = mod(m.connectField-1, len(connectLabels))
		m.loadConnectField()
		return nil
	case "enter":
		m.saveConnectField()
		if m.connectField < len(connectLabels)-1 {
			m.connectField++
			m.loadConnectField()
			return nil
		}
		return m.startConnect()
	}
	var cmd tea.Cmd
	m.connectInput, cmd = m.connectInput.Update(key)
	return cmd
}

func (m *Model) saveConnectField() {
	// Sanitize here, not only at submit: the raw textarea keeps whatever the
	// terminal delivered (NUL-prefixed conhost paste), so the value shown for
	// other fields and reloaded on tab-back would still be poisoned.
	m.connectFields[m.connectField] = sanitizeField(m.connectInput.Value())
	m.connectInput.SetValue(m.connectFields[m.connectField])
}

func (m *Model) loadConnectField() {
	m.connectInput.Reset()
	m.connectInput.SetValue(m.connectFields[m.connectField])
	m.connectInput.Placeholder = connectPlaceholders[m.connectField]
	m.connectInput.SetWidth(minInt(58, maxInt(20, m.width-20)))
	m.connectInput.Focus()
}

// startConnect validates the form and discovers models from the endpoint.
func (m *Model) startConnect() tea.Cmd {
	name := sanitizeField(m.connectFields[0])
	base := sanitizeField(m.connectFields[1])
	key := sanitizeField(m.connectFields[2])
	if base == "" {
		m.connectError = "enter the provider base URL (e.g. https://api.example.com/v1)"
		return nil
	}
	// Validate with net/url so a malformed value gets a plain-language message
	// instead of a raw parse error leaking "net/url: invalid control
	// character in URL" or "first path segment in URL cannot contain colon"
	// from the HTTP layer.
	parsed, err := url.Parse(base)
	if err != nil {
		m.connectError = fmt.Sprintf("that is not a valid base URL: %v", err)
		return nil
	}
	switch {
	case parsed.Scheme != "http" && parsed.Scheme != "https":
		m.connectError = "the base URL must start with http:// or https://"
		return nil
	case parsed.Host == "":
		m.connectError = "the base URL needs a host, e.g. https://api.example.com/v1"
		return nil
	}
	if name == "" {
		m.connectError = "a provider id is required"
		return nil
	}
	m.connectName = name
	m.connectURL = strings.TrimRight(base, "/")
	m.connectError = ""
	m.connecting = true
	client := &http.Client{Timeout: 15 * time.Second}
	// Capture the URL now: the goroutine must not read Model state.
	baseURL := m.connectURL
	return safeCmd(func() tea.Msg {
		models, err := providers.DiscoverModels(client, baseURL, key)
		return modelsMsg{models: models, err: err}
	})
}

// finishConnect persists a discovered provider or keeps the form open on error.
func (m *Model) finishConnect(x modelsMsg) tea.Cmd {
	m.connecting = false
	if x.err != nil {
		m.connectError = x.err.Error()
		m.connectOpen = true
		return nil
	}
	name := m.connectName
	provider := providers.NormalizeProvider(name, m.connectURL, m.connectFields[2], x.models)
	if key := strings.TrimSpace(m.connectFields[2]); key != "" {
		// The runtime APIKey field is never persisted; the only key field that
		// survives a save is PersonalKey, which Key() falls back to.
		provider.PersonalKey = key
		secrets.Register(key)
	}
	if m.cfg.Providers == nil {
		m.cfg.Providers = map[string]config.Provider{}
	}
	m.cfg.Providers[name] = provider
	m.cfg.CurrentProvider = name
	if len(x.models) > 0 {
		m.cfg.CurrentModel = x.models[0]
	}
	err := m.cfg.Save()
	m.closeConnect()
	m.syncAgentCfg()
	switch {
	case err != nil:
		m.appendBlock(&block{kind: blockError, content: fmt.Sprintf("connected %s but could not save config: %v", name, err)})
	case len(x.models) == 0:
		m.appendBlock(&block{kind: blockInfo, content: fmt.Sprintf("connected %s — no models were listed by the endpoint", name)})
	default:
		m.appendBlock(&block{kind: blockInfo, content: fmt.Sprintf("connected %s — %d models available", name, len(x.models))})
	}
	m.relayout()
	return nil
}

// refreshResult carries one provider's re-discovery outcome.
type refreshResult struct {
	models []string
	err    string
}

type refreshMsg struct {
	results map[string]refreshResult
	silent  bool
}

// refreshProvidersCmd re-discovers models for providers in the background and
// reports back over refreshMsg.
func (m *Model) refreshProvidersCmd(targets []string) tea.Cmd {
	return m.refreshProviders(targets, false)
}

// refreshProvidersSilentCmd re-discovers models in the background without
// appending a transcript block (used on startup so the welcome card stays intact).
func (m *Model) refreshProvidersSilentCmd(targets []string) tea.Cmd {
	return m.refreshProviders(targets, true)
}

func (m *Model) refreshProviders(targets []string, silent bool) tea.Cmd {
	// Snapshot everything the goroutine needs: reading m.cfg (a map) from the
	// background goroutine races with UI mutations and crashes the process.
	type target struct {
		name, baseURL, key string
	}
	snap := make([]target, 0, len(targets))
	for _, name := range targets {
		p := m.cfg.Providers[name]
		snap = append(snap, target{name: name, baseURL: p.BaseURL, key: m.cfg.Key(name)})
	}
	return safeCmd(func() tea.Msg {
		client := &http.Client{Timeout: 15 * time.Second}
		results := make(map[string]refreshResult, len(snap))
		for _, t := range snap {
			models, err := providers.DiscoverModels(client, t.baseURL, t.key)
			if err != nil {
				results[t.name] = refreshResult{err: err.Error()}
				continue
			}
			results[t.name] = refreshResult{models: models}
		}
		return refreshMsg{results: results, silent: silent}
	})
}

// finishRefresh applies refreshed model lists, persists them, and reports.
func (m *Model) finishRefresh(x refreshMsg) tea.Cmd {
	names := make([]string, 0, len(x.results))
	for name := range x.results {
		names = append(names, name)
	}
	sort.Strings(names)
	lines := []string{}
	updated := false
	for _, name := range names {
		res := x.results[name]
		if res.err != "" {
			lines = append(lines, fmt.Sprintf("%s: %s", name, res.err))
			continue
		}
		p := m.cfg.Providers[name]
		p.Models = res.models
		m.cfg.Providers[name] = p
		updated = true
		switch {
		case len(res.models) == 0:
			lines = append(lines, name+": endpoint listed no models")
		default:
			lines = append(lines, fmt.Sprintf("%s: %d models", name, len(res.models)))
		}
		if name == m.cfg.CurrentProvider && len(res.models) > 0 && !modelInList(res.models, m.cfg.CurrentModel) {
			m.cfg.CurrentModel = res.models[0]
			lines = append(lines, "active model reset to "+res.models[0])
		}
	}
	if x.silent {
		if updated {
			_ = m.cfg.Save()
			m.syncAgentCfg()
		}
		return nil
	}
	if err := m.cfg.Save(); err != nil {
		m.appendBlock(&block{kind: blockError, content: "refreshed but could not save config: " + err.Error()})
		return nil
	}
	m.syncAgentCfg()
	m.appendBlock(&block{kind: blockInfo, content: "model refresh\n" + strings.Join(lines, "\n")})
	m.relayout()
	return nil
}

func modelInList(models []string, model string) bool {
	for _, m := range models {
		if m == model {
			return true
		}
	}
	return false
}

// refreshLocalProviderModels re-fetches the active provider's model list when
// its endpoint is local (ollama etc.), so the app shows the models actually
// installed instead of a stale stored list. Remote providers keep their list;
// a stopped local server keeps the stored list.
func (m *Model) refreshLocalProviderModels() {
	p, ok := m.cfg.Providers[m.cfg.CurrentProvider]
	if !ok || p.BaseURL == "" {
		return
	}
	u, err := url.Parse(p.BaseURL)
	if err != nil {
		return
	}
	switch u.Hostname() {
	case "localhost", "127.0.0.1", "::1":
	default:
		return
	}
	client := &http.Client{Timeout: 2 * time.Second}
	models, err := providers.DiscoverModels(client, p.BaseURL, m.cfg.Key(m.cfg.CurrentProvider))
	if err != nil || len(models) == 0 {
		return
	}
	p.Models = models
	m.cfg.Providers[m.cfg.CurrentProvider] = p
	if !modelInList(models, m.cfg.CurrentModel) {
		m.cfg.CurrentModel = models[0]
	}
	_ = m.cfg.Save()
}

func (m *Model) connectView() string {
	boxWidth := minInt(72, maxInt(50, m.width-8))
	rows := make([]string, 0, len(connectLabels))
	for i, label := range connectLabels {
		labelStyle := lipgloss.NewStyle().Foreground(colFaint)
		borderColor := colBorder
		fieldStyle := lipgloss.NewStyle().Foreground(colDim)
		var inner string
		if i == m.connectField {
			labelStyle = lipgloss.NewStyle().Foreground(colAccent).Bold(true)
			borderColor = colAccent
			fieldStyle = lipgloss.NewStyle().Foreground(colBright)
			inner = m.connectInput.View()
		} else {
			value := m.connectFields[i]
			if value == "" {
				value = connectPlaceholders[i]
				fieldStyle = lipgloss.NewStyle().Foreground(colFaint)
			}
			inner = fieldStyle.Render(value)
		}
		rows = append(rows,
			labelStyle.Render(label),
			lipgloss.NewStyle().
				Border(boxBorder()).
				BorderForeground(borderColor).
				Padding(0, 1).
				Width(boxWidth-8).
				Render(inner),
		)
	}

	body := lipgloss.JoinVertical(lipgloss.Left,
		lipgloss.NewStyle().Bold(true).Foreground(colAccent).Render("Connect provider"),
		lipgloss.NewStyle().Foreground(colFaint).Render("Add an OpenAI-compatible endpoint and discover its models."),
		"",
		strings.Join(rows, "\n"),
	)

	statusLine := lipgloss.NewStyle().Foreground(colFaint).Render("enter connect · tab next field · esc cancel")
	if m.connecting {
		statusLine = lipgloss.NewStyle().Foreground(colAmber).
			Render(fmt.Sprintf("%s discovering models from %s…", m.spinnerGlyph(), m.connectURL))
	}
	if m.connectError != "" {
		body = lipgloss.JoinVertical(lipgloss.Left, body, "",
			lipgloss.NewStyle().Foreground(colRed).Render("✗ "+m.connectError))
	}
	body = lipgloss.JoinVertical(lipgloss.Left, body, "", statusLine)

	box := lipgloss.NewStyle().
		Border(boxBorderDouble()).
		BorderForeground(colAccent).
		Padding(1, 3).
		Width(boxWidth).
		Render(body)
	return lipgloss.Place(m.width, maxInt(1, m.height), lipgloss.Center, lipgloss.Center, box)
}
