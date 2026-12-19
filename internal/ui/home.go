package ui

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/SSNamahsos/Mihani-Code/internal/config"
)

type homeHit struct {
	row    int
	x0, x1 int
	id     string
}

func (m *Model) onHome() bool {
	return len(m.blocks) == 0 && !m.busy && m.overlay == "" &&
		m.pendingApproval == nil && m.pendingAsk == nil &&
		!m.connectOpen && !m.loginOpen && !m.keyEditOpen && !m.updateOpen
}

func (m *Model) welcome() string {
	card := m.homeCard()
	items := findHomeItems(card)
	cardLines := strings.Split(card, "\n")
	cardH := len(cardLines)
	h := m.view.Height
	if h < cardH+2 {
		h = cardH + 2
	}
	w := m.view.Width
	if m.width > w {
		w = m.width
	}
	if w < 20 {
		w = 20
	}
	cardW := 0
	for _, line := range cardLines {
		if n := lipgloss.Width(line); n > cardW {
			cardW = n
		}
	}
	left := 0
	if w > cardW {
		left = (w - cardW) / 2
	}
	top := 0
	if h > cardH+2 {
		top = (h - cardH) / 3
	}
	m.homeHits = m.homeHits[:0]
	for _, item := range items {
		m.homeHits = append(m.homeHits, homeHit{
			row: 1 + top + item.line,
			x0:  left + item.x0,
			x1:  left + item.x1,
			id:  item.id,
		})
	}
	lines := make([]string, h)
	pad := ""
	if left > 0 {
		pad = strings.Repeat(" ", left)
	}
	for i, line := range cardLines {
		if top+i >= h {
			break
		}
		lines[top+i] = pad + line
	}
	tip := lipgloss.NewStyle().Foreground(colFaint).Render("Tip: Click a row, or press Shift+Tab to toggle Mihani Mode.")
	tipRow := top + cardH + 1
	if tipRow < h {
		tipW := lipgloss.Width(tip)
		tipPad := 0
		if w > tipW {
			tipPad = (w - tipW) / 2
		}
		if tipPad > 0 {
			lines[tipRow] = strings.Repeat(" ", tipPad) + tip
		} else {
			lines[tipRow] = tip
		}
	}
	return strings.Join(lines, "\n")
}

// homeNewsRelease and homeNewsBody are the "what's new" blurb on the home card.
// Update both with every release; a test checks the release against the top of
// CHANGELOG.md so the card cannot go stale again.
const (
	homeNewsRelease = "1.6.1"
	homeNewsBody    = "Model errors now show what the server said instead of \"weekly quota used up\", /resume lists each conversation once, every folder remembers its last model, and flaky connections retry in the background."
)

func (m *Model) homeCard() string {
	const col = 48
	newsHead := "New in " + homeNewsRelease
	newsBody := homeNewsBody
	if m.updateReady() {
		newsHead = m.updateLatest.Tag + " is available"
		newsBody = "Click Changelog to read what is new and install it."
	}
	right := []string{
		lipgloss.NewStyle().Bold(true).Foreground(colBright).Render("Mihani Code") +
			lipgloss.NewStyle().Foreground(colFaint).Render("  "+m.version),
		"",
		lipgloss.NewStyle().Bold(true).Foreground(colAmber).Render(fitPlain(newsHead, col)),
	}
	for _, line := range wrapWords(newsBody, col) {
		right = append(right, lipgloss.NewStyle().Foreground(colDim).Render(line))
	}
	right = append(right, "")
	menu := []struct{ id, label, hint string }{
		{"new", "New session", "ctrl+n"},
		{"resume", "Resume session", "/resume"},
		{"changelog", "Changelog", "/update"},
		{"quit", "Quit", "ctrl+q"},
	}
	// The Mihani provider needs an account. Put the action first on the home
	// screen when there is none, so a fresh install is one click from working.
	if !m.cfg.SignedIn() {
		menu = append([]struct{ id, label, hint string }{
			{"login", "Sign in to Mihani", "/login"},
		}, menu...)
	}
	for _, item := range menu {
		right = append(right, menuRow(item.label, item.hint, col, item.id == m.homeHover))
	}
	right = append(right,
		"",
		lipgloss.NewStyle().Foreground(colFaint).Render(fitPlain(m.cfg.ProviderLabel()+" · "+m.cfg.CurrentModel, col)),
	)
	if !m.cfg.SignedIn() {
		right = append(right,
			lipgloss.NewStyle().Foreground(colAmber).Render(fitPlain("Sign in via browser ("+config.AISiteBaseURL+")", col)))
	} else {
		var parts []string
		if a := m.cfg.BuiltinAccount(); a != nil {
			if a.Email != "" {
				parts = append(parts, a.Email)
			}
			if a.Plan != "" {
				parts = append(parts, planLabel(a.Plan))
			}
		}
		if label := m.quotaLabel(); label != "" {
			parts = append(parts, stripANSI(label))
		}
		if len(parts) > 0 {
			right = append(right,
				lipgloss.NewStyle().Foreground(colFaint).Render(fitPlain(strings.Join(parts, " · "), col)))
		}
	}
	body := lipgloss.JoinHorizontal(lipgloss.Center, logoBlock(), "  ", strings.Join(right, "\n"))
	return lipgloss.NewStyle().
		Border(boxBorder()).
		BorderForeground(colBorder).
		Padding(0, 1).
		Render(body)
}

func menuRow(label, hint string, width int, hot bool) string {
	gap := width - len(label) - len(hint)
	if gap < 2 {
		gap = 2
	}
	if hot {
		return lipgloss.NewStyle().Bold(true).Foreground(colAccent).Render(label + strings.Repeat(" ", gap) + hint)
	}
	return lipgloss.NewStyle().Foreground(colBright).Render(label) +
		lipgloss.NewStyle().Foreground(colFaint).Render(strings.Repeat(" ", gap)+hint)
}

func wrapWords(s string, width int) []string {
	var lines []string
	var cur string
	for _, word := range strings.Fields(s) {
		if cur == "" {
			cur = word
			continue
		}
		if len(cur)+1+len(word) > width {
			lines = append(lines, cur)
			cur = word
			continue
		}
		cur += " " + word
	}
	if cur != "" {
		lines = append(lines, cur)
	}
	if len(lines) == 0 {
		return []string{""}
	}
	return lines
}

func fitPlain(s string, width int) string {
	if len(s) <= width {
		return s
	}
	if width < 4 {
		return s[:width]
	}
	return s[:width-3] + "..."
}

type homeItem struct {
	line   int
	x0, x1 int
	id     string
}

func findHomeItems(card string) []homeItem {
	specs := []struct{ id, label string }{
		{"login", "Sign in to Mihani"},
		{"new", "New session"},
		{"resume", "Resume session"},
		{"changelog", "Changelog"},
		{"quit", "Quit"},
	}
	var items []homeItem
	for i, line := range strings.Split(card, "\n") {
		plain := stripANSI(line)
		for _, spec := range specs {
			idx := strings.Index(plain, spec.label)
			if idx < 0 {
				continue
			}
			items = append(items, homeItem{
				line: i,
				x0:   lipgloss.Width(plain[:idx]),
				x1:   lipgloss.Width(strings.TrimRight(plain, " ")),
				id:   spec.id,
			})
		}
	}
	return items
}

func (m *Model) homeHitAt(x, y int) string {
	if !m.onHome() {
		return ""
	}
	for _, hit := range m.homeHits {
		if y == hit.row && x >= hit.x0 && x < hit.x1 {
			return hit.id
		}
	}
	return ""
}

func (m *Model) hoverHome(x tea.MouseMsg) {
	if !m.onHome() {
		if m.homeHover != "" {
			m.homeHover = ""
		}
		return
	}
	id := m.homeHitAt(x.X, x.Y)
	if id == m.homeHover {
		return
	}
	m.homeHover = id
}

func (m *Model) activateHome(id string) tea.Cmd {
	switch id {
	case "login":
		return m.command("/login")
	case "new":
		return m.command("/new")
	case "resume":
		return m.command("/resume")
	case "changelog":
		return m.command("/update")
	case "quit":
		return m.command("/quit")
	default:
		return nil
	}
}
