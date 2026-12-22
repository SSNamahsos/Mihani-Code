package ui

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"github.com/SSNamahsos/Mihani-Code/internal/agent"
)

const maxComposerLines = 8

// relayout recomputes component sizes from the terminal dimensions.
func (m *Model) relayout() {
	if m.width == 0 || m.height == 0 {
		return
	}
	sideW := 0
	if m.showSidebar() {
		sideW = sidebarWidth
	}
	m.view.Width = maxInt(20, m.width-3-sideW)
	m.view.Height = maxInt(3, m.height-1-m.composerHeight()-1-m.paletteHeight()-m.atPickerHeight()-m.attachmentStripHeight())
	if m.updateOpen {
		w := m.updateBoxWidth() - 6
		if w < 20 {
			w = 20
		}
		m.updateVp.Width = w
		if h := m.height - 13; h > 3 {
			m.updateVp.Height = h
		}
	}
	for _, b := range m.blocks {
		b.invalidate()
	}
	m.refreshView()
}

func (m *Model) composerHeight() int {
	return m.input.Height() + 2 // rounded border adds two rows
}

// resizeComposer grows the editor with its content up to a cap. Both explicit
// newlines and soft-wrapped overflow count, so long typing wraps upward (to
// the next row) instead of running off the right edge.
func (m *Model) resizeComposer() {
	lines := wrappedLineCount(m.input.Value(), maxInt(12, m.width-6))
	if lines > maxComposerLines {
		lines = maxComposerLines
	}
	if lines < 1 {
		lines = 1
	}
	if m.input.Height() != lines {
		m.input.SetHeight(lines)
		m.relayout()
	}
}

// wrappedLineCount estimates how many terminal rows value occupies, accounting
// for soft wrapping at the given width per logical line.
func wrappedLineCount(value string, width int) int {
	if width < 8 {
		width = 8
	}
	total := 0
	for _, line := range strings.Split(value, "\n") {
		display := lipgloss.Width(strings.TrimRight(line, " "))
		rows := 1 + display/width
		if display%width == 0 && display > 0 {
			rows = display / width
		}
		total += rows
	}
	return total
}

func (m *Model) paletteHeight() int {
	if !m.showCommands() {
		return 0
	}
	n := len(m.filteredCommands())
	if n == 0 {
		return 2 // "no matches" box
	}
	if n > 6 {
		n = 6
	}
	return n + 2
}

// View guards rendering: a render panic must never take the whole terminal
// down (the reported "terminal crash"). The last successful frame is
// re-shown and the stack lands in mihani-panic.log for diagnosis.
func (m *Model) View() (out string) {
	defer func() {
		if r := recover(); r != nil {
			logPanic(r)
			out = m.lastGoodView
			if out == "" {
				out = "mihani — render error caught (log: mihani-panic.log in TEMP)"
			}
		}
	}()
	out = m.viewInner()
	m.lastGoodView = out
	return out
}

func (m *Model) viewInner() string {
	if m.width == 0 || m.height == 0 {
		return lipgloss.NewStyle().Foreground(colDim).Render("starting mihani…")
	}
	switch {
	case m.connectOpen:
		return m.connectView()
	case m.loginOpen:
		return m.loginView()
	case m.keyEditOpen:
		return m.keyEditorView()
	case m.updateOpen:
		return m.updateView()
	case m.diffOpen:
		return m.diffView()
	case m.overlay != "":
		return m.overlayView()
	case m.pendingApproval != nil:
		return m.approvalOverlay()
	case m.pendingAsk != nil:
		return m.askView()
	}
	var b strings.Builder
	b.WriteString(m.headerRow())
	b.WriteString("\n")
	if len(m.blocks) == 0 && !m.busy && m.queued == "" {
		b.WriteString(m.welcome())
	} else {
		b.WriteString(m.transcriptView())
	}
	b.WriteString("\n")
	if m.showCommands() {
		b.WriteString(m.commandPalette())
		b.WriteString("\n")
	} else if m.showAtPicker() {
		b.WriteString(m.atPickerView())
		b.WriteString("\n")
	}
	if strip := m.attachmentStripView(); strip != "" {
		b.WriteString(strip)
		b.WriteString("\n")
	}
	b.WriteString(m.composerBox())
	b.WriteString("\n")
	b.WriteString(m.statusRow())
	return b.String()
}

func (m *Model) transcriptView() string {
	body := m.view.View()
	bar := m.scrollBar()
	if bar != "" {
		body = lipgloss.JoinHorizontal(lipgloss.Top, body, bar)
	}
	if m.showSidebar() {
		body = lipgloss.JoinHorizontal(lipgloss.Top, body, m.sidebarView())
	}
	return body
}

func (m *Model) scrollBar() string {
	h := m.view.Height
	if h <= 0 || len(m.blocks) == 0 {
		return ""
	}
	total := m.view.TotalLineCount()
	track := lipgloss.NewStyle().Foreground(colBorder).Render("│")
	thumbStyle := lipgloss.NewStyle().Foreground(colAccent).Render("┃")
	lines := make([]string, h)
	if total <= h {
		for i := range lines {
			lines[i] = track
		}
		return strings.Join(lines, "\n")
	}
	thumb := h * h / total
	if thumb < 1 {
		thumb = 1
	}
	if thumb > h {
		thumb = h
	}
	maxOff := total - h
	if maxOff < 1 {
		maxOff = 1
	}
	top := m.view.YOffset * (h - thumb) / maxOff
	if top < 0 {
		top = 0
	}
	if top > h-thumb {
		top = h - thumb
	}
	for i := 0; i < h; i++ {
		if i >= top && i < top+thumb {
			lines[i] = thumbStyle
		} else {
			lines[i] = track
		}
	}
	return strings.Join(lines, "\n")
}

func (m *Model) onScrollBar(x, y int) bool {
	if len(m.blocks) == 0 || m.view.Height <= 0 {
		return false
	}
	if y < 1 || y >= 1+m.view.Height {
		return false
	}
	return x >= m.view.Width
}

func (m *Model) scrollToBar(y int) {
	h := m.view.Height
	total := m.view.TotalLineCount()
	if h <= 1 || total <= h {
		return
	}
	row := y - 1
	if row < 0 {
		row = 0
	}
	if row > h-1 {
		row = h - 1
	}
	off := row * (total - h) / (h - 1)
	m.view.SetYOffset(off)
	m.stickBottom = m.view.AtBottom()
	m.refreshView()
}

func (m *Model) headerRow() string {
	if m.onHome() {
		branch := m.branch
		if branch == "" {
			branch = "main"
		}
		mark := lipgloss.NewStyle().Foreground(colDim).Render("≡ ")
		name := lipgloss.NewStyle().Foreground(colText).Render(branch)
		path := lipgloss.NewStyle().Foreground(colFaint).Render("  " + shortPath(m.root))
		left := mark + name + path
		var right string
		if m.mihaniMode {
			right = lipgloss.NewStyle().Bold(true).Background(colRed).Foreground(colBright).Padding(0, 1).Render("⚡ MIHANI")
		}
		if m.updateReady() {
			note := lipgloss.NewStyle().Foreground(colAmber).Render("⟳ " + m.updateLatest.Tag)
			if right != "" {
				right += " " + note
			} else {
				right = note
			}
		}
		if right == "" {
			return left
		}
		gap := maxInt(1, m.width-lipgloss.Width(left)-lipgloss.Width(right))
		return left + strings.Repeat(" ", gap) + right
	}
	logo := lipgloss.NewStyle().Bold(true).Foreground(colAccent).Render("⯈ mihani")
	version := lipgloss.NewStyle().Foreground(colFaint).Render(" " + m.version)
	if m.updateReady() {
		version += lipgloss.NewStyle().Foreground(colAmber).Render(" · ⟳ " + m.updateLatest.Tag)
	}
	modelLabel := fmt.Sprintf("%s · %s", m.cfg.ProviderLabel(), m.cfg.CurrentModel)
	if effort := m.cfg.CurrentEffort(); effort != "" {
		modelLabel += " · effort:" + effort
	}
	model := lipgloss.NewStyle().Foreground(colDim).Render(modelLabel)
	mode := currentMode(m.modeIndex)
	pillStyle := lipgloss.NewStyle().Bold(true).
		Background(mode.color).
		Foreground(lipgloss.Color("#101216")).
		Padding(0, 1)
	pillText := strings.ToUpper(mode.name)
	if m.mihaniMode {
		pillStyle = pillStyle.Background(colRed).Foreground(colBright)
		pillText = "⚡ MIHANI"
	}
	pill := pillStyle.Render(pillText)
	right := pill + " " + model
	left := logo + version
	gap := maxInt(1, m.width-lipgloss.Width(left)-lipgloss.Width(right))
	return left + strings.Repeat(" ", gap) + right
}

func (m *Model) composerBox() string {
	mode := currentMode(m.modeIndex)
	border := mode.color
	if m.mihaniMode {
		border = colRed
	}
	chevron := lipgloss.NewStyle().Foreground(colAccent).Bold(true).Render("› ")
	body := chevron + m.input.View()
	inner := maxInt(10, m.width-4)
	if m.input.Height() <= 1 && !m.showCommands() {
		metaPlain := m.cfg.CurrentModel
		if effort := m.cfg.CurrentEffort(); effort != "" {
			metaPlain += " (" + effort + ")"
		}
		metaPlain += " · " + mode.name
		if m.mihaniMode {
			metaPlain += " · mihani"
		}
		meta := lipgloss.NewStyle().Foreground(colFaint).Render(metaPlain)
		if lipgloss.Width(body)+1+lipgloss.Width(meta) <= inner {
			gap := inner - lipgloss.Width(body) - lipgloss.Width(meta)
			if gap < 1 {
				gap = 1
			}
			body += strings.Repeat(" ", gap) + meta
		}
	}
	return lipgloss.NewStyle().
		Border(boxBorder()).
		BorderForeground(border).
		Padding(0, 1).
		Width(maxInt(10, m.width-2)).
		Render(body)
}

func (m *Model) statusRow() string {
	var left string
	switch {
	case !m.toastUntil.IsZero() && time.Now().Before(m.toastUntil):
		left = lipgloss.NewStyle().Foreground(colGreen).Bold(true).
			Render("✓ " + m.toast)
	case m.pendingApproval != nil:
		left = lipgloss.NewStyle().Foreground(colAmber).Render(
			fmt.Sprintf("%s approve %s? [y]es [n]o [a]lways", m.spinnerGlyph(), m.approvalTool))
	case m.busy:
		label := m.activity
		if label == "" {
			label = "thinking"
		}
		// While the model is reasoning, surface the effort state (off =
		// provider default) for models that actually expose one.
		if label == "thinking" && len(agent.EffortLevels(m.cfg.CurrentModel)) > 1 {
			if effort := m.cfg.CurrentEffort(); effort == "" {
				label += " · effort:off"
			} else {
				label += " · effort:" + effort
			}
		}
		if strings.HasPrefix(label, "thinking") {
			label = "planning the next step" + strings.TrimPrefix(label, "thinking")
		}
		left = lipgloss.NewStyle().Foreground(colAccent).
			Render(fmt.Sprintf("%s %s", m.spinnerGlyph(), label))
	case m.queued != "":
		left = lipgloss.NewStyle().Foreground(colCyan).Render("… message queued")
	default:
		if m.onHome() {
			id := shortID(m.sessionID)
			if id == "" {
				return ""
			}
			rightID := lipgloss.NewStyle().Foreground(colFaint).Render(id)
			return strings.Repeat(" ", maxInt(1, m.width-lipgloss.Width(rightID))) + rightID
		}
		left = lipgloss.NewStyle().Foreground(colFaint).
			Render("ctrl+b sidebar · f2/alt+v img · @ files · esc stop")
	}
	window := m.cfg.ContextWindow
	if window <= 0 {
		window = 200_000
	}
	pct := float64(m.tokens) / float64(window) * 100
	ctxBar := contextBar(pct)
	loc := shortPath(m.root)
	if m.branch != "" {
		loc += " (" + m.branch + ")"
	}
	right := fmt.Sprintf("%s · %s · %sk tokens (%.0f%%) · %s",
		loc, ctxBar, formatK(m.tokens), pct, m.status)
	if perf := m.perfLabel(); perf != "" {
		right = perf + " · " + right
	}
	spendPart := m.spendLabel()
	if spendPart != "" {
		right = spendPart + " · " + right
	}
	return lipgloss.JoinHorizontal(lipgloss.Left,
		left,
		strings.Repeat(" ", maxInt(1, m.width-lipgloss.Width(stripANSI(left))-lipgloss.Width(stripANSI(right)))),
		lipgloss.NewStyle().Foreground(colFaint).Render(right),
	)
}

// spendLabel renders the live usage meter for the status bar. For the Mihani
// provider it shows the dollar API credit left, refreshed from the site after
// each turn; user-added providers show their locally tracked spend.
func (m *Model) spendLabel() string {
	if m.cfg.IsBuiltinProvider(m.cfg.CurrentProvider) {
		if !m.cfg.SignedIn() {
			return lipgloss.NewStyle().Foreground(colAmber).Render("not signed in · /login")
		}
		plan := m.planName
		if plan == "" {
			if a := m.cfg.BuiltinAccount(); a != nil && a.Plan != "" {
				plan = planLabel(a.Plan)
			}
		}
		if label := m.creditLabel(); label != "" {
			if plan != "" {
				return lipgloss.NewStyle().Foreground(colDim).Render(plan) + " · " + label
			}
			return label
		}
		if plan != "" {
			return lipgloss.NewStyle().Foreground(colDim).Render(plan + " plan")
		}
		return lipgloss.NewStyle().Foreground(colDim).Render("API key active · /login for usage")
	}
	if m.spend <= 0 {
		return ""
	}
	return lipgloss.NewStyle().Foreground(colDim).Render(fmt.Sprintf("$%.2f tracked", m.spend))
}

func stripANSI(s string) string {
	var out strings.Builder
	inEscape := false
	for _, r := range s {
		if inEscape {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
				inEscape = false
			}
			continue
		}
		if r == '\x1b' {
			inEscape = true
			continue
		}
		out.WriteRune(r)
	}
	return out.String()
}

// formatK formats a token count in thousands, without the "k" suffix that
// every caller appends. Counts under 1000 used to come back unscaled, so a
// 669-token system prompt rendered as "669k".
func formatK(n int) string {
	if n <= 0 {
		return "0"
	}
	if n < 100 {
		return "0.1"
	}
	return fmt.Sprintf("%.1f", float64(n)/1000)
}

func shortPath(path string) string {
	home, err := os.UserHomeDir()
	if err == nil && strings.HasPrefix(path, home) {
		path = "~" + strings.TrimPrefix(path, home)
	}
	return path
}

// contextBar renders a visual context-usage indicator that changes color
// as the session fills the provider's context window. Green < 50%, yellow
// 50-80%, red > 80%.
func contextBar(pct float64) string {
	filled := int(pct / 10)
	if filled > 10 {
		filled = 10
	}
	empty := 10 - filled
	var color lipgloss.Color
	switch {
	case pct >= 80:
		color = colRed
	case pct >= 50:
		color = colAmber
	default:
		color = colGreen
	}
	bar := lipgloss.NewStyle().Foreground(color).Render("█")
	blank := lipgloss.NewStyle().Foreground(colDim).Render("░")
	return bar + strings.Repeat("█", maxInt(0, filled-1)) + strings.Repeat(blank, empty)
}

func (m *Model) commandPalette() string {
	items := m.filteredCommands()
	rows := make([]string, 0, len(items))
	start := 0
	end := len(items)
	const visible = 6
	if len(items) > visible {
		start = maxInt(0, minInt(len(items)-visible, m.commandIndex-visible/2))
		end = start + visible
	}
	if len(items) == 0 {
		rows = append(rows, lipgloss.NewStyle().Foreground(colDim).Render("  no matching commands"))
	}
	for i := start; i < end; i++ {
		item := items[i]
		style := lipgloss.NewStyle().Foreground(colDim)
		prefix := "  "
		if i == m.commandIndex {
			style = lipgloss.NewStyle().Foreground(colAccent).Bold(true)
			prefix = "› "
		}
		rows = append(rows, style.Render(prefix+fmt.Sprintf("%-11s %s", item.name, item.description)))
	}
	return lipgloss.NewStyle().
		Border(boxBorder()).
		BorderForeground(colBorder).
		Padding(0, 1).
		Width(maxInt(30, m.width-6)).
		Render(strings.Join(rows, "\n"))
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
