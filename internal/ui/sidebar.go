package ui

import (
	"fmt"
	"github.com/SSNamahsos/Mihani-Code/internal/rtl"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/reflow/truncate"

	customcmds "github.com/SSNamahsos/Mihani-Code/internal/commands"
	"github.com/SSNamahsos/Mihani-Code/internal/lsp"
	"github.com/SSNamahsos/Mihani-Code/internal/mcp"
	"github.com/SSNamahsos/Mihani-Code/internal/skills"
	"github.com/SSNamahsos/Mihani-Code/internal/tools"
)

const (
	sidebarWidth        = 32
	sidebarAutoMinWidth = 110
	sidebarHardMinWidth = 88
)

// hasChat reports whether the session has started an actual conversation
// (at least one user or assistant message, or a turn currently running).
func (m *Model) hasChat() bool {
	if m.busy {
		return true
	}
	for _, b := range m.blocks {
		if b.kind == blockUser || b.kind == blockAssistant {
			return true
		}
	}
	return false
}

// showSidebar reports whether the collapsible right sidebar is visible.
// It stays hidden on the home card and before the user starts chatting,
// auto-opening on wide terminals once a conversation begins unless toggled
// off via Ctrl+B.
func (m *Model) showSidebar() bool {
	if m.width < sidebarHardMinWidth || m.onHome() {
		return false
	}
	if m.sidebarUserToggled {
		return m.sidebarOpen
	}
	return m.hasChat() && m.width >= sidebarAutoMinWidth
}

func (m *Model) toggleSidebar() {
	next := !m.showSidebar()
	if next && m.width < sidebarHardMinWidth {
		m.notify(fmt.Sprintf("terminal too narrow for sidebar (need %d+ cols)", sidebarHardMinWidth))
		return
	}
	m.sidebarUserToggled = true
	m.sidebarOpen = next
	m.relayout()
	if next {
		m.notify("Sidebar opened (ctrl+b to hide)")
	} else {
		m.notify("Sidebar hidden (ctrl+b to show)")
	}
}

// recordFileChange updates the session's modified-files tracker from a
// completed file tool event so both the sidebar and /diff stay live.
func (m *Model) recordFileChange(ch tools.FileChange) {
	if ch.Path == "" {
		return
	}
	if m.sessionChanges == nil {
		m.sessionChanges = map[string]tools.FileChange{}
	}
	if prev, exists := m.sessionChanges[ch.Path]; exists {
		prev.Added += ch.Added
		prev.Removed += ch.Removed
		if ch.Deleted {
			prev.Deleted = true
		}
		if ch.Diff != "" {
			prev.Diff = ch.Diff
		}
		m.sessionChanges[ch.Path] = prev
		return
	}
	m.sessionChanges[ch.Path] = ch
	m.changeOrder = append(m.changeOrder, ch.Path)
}

func (m *Model) sidebarView() string {
	h := m.view.Height
	if h <= 0 {
		return ""
	}
	innerW := sidebarWidth - 3 // left border + 2 padding cols
	if innerW < 16 {
		innerW = 16
	}

	section := func(title string) string {
		return lipgloss.NewStyle().Bold(true).Foreground(colAccent).Render(title)
	}
	dim := lipgloss.NewStyle().Foreground(colDim)
	faint := lipgloss.NewStyle().Foreground(colFaint)
	bright := lipgloss.NewStyle().Foreground(colText)

	var lines []string

	// 1. Session & Model
	lines = append(lines, section("SESSION"))
	lines = append(lines, bright.Render(truncate.String(m.cfg.CurrentModel, uint(innerW))))
	mode := currentMode(m.modeIndex)
	modeLine := mode.name
	if m.mihaniMode {
		modeLine += " · ⚡ MIHANI"
	}
	lines = append(lines, dim.Render(truncate.String(modeLine+" · "+shortID(m.sessionID), uint(innerW))))

	// 2. Context window + breakdown
	window := m.cfg.ContextWindow
	if window <= 0 {
		window = 200_000
	}
	pct := float64(m.tokens) / float64(window) * 100
	lines = append(lines, "")
	lines = append(lines, section("CONTEXT"))
	lines = append(lines, contextBar(pct)+" "+dim.Render(fmt.Sprintf("%.0f%%", pct)))
	lines = append(lines, faint.Render(fmt.Sprintf("%sk / %sk tokens", formatK(m.tokens), formatK(window))))
	if m.agent != nil && m.tokens > 0 {
		bd := m.agent.ContextBreakdown()
		bdLine := fmt.Sprintf("sys %sk · tools %sk · msg %sk", formatK(bd.SystemTokens), formatK(bd.ToolSchemaTokens), formatK(bd.MessageTokens))
		lines = append(lines, faint.Render(truncate.String(bdLine, uint(innerW))))
	}

	// 2b. Live session telemetry (TPS, cache hit %, TTFT, cumulative tokens)
	st := m.sessionStats
	if st.Steps == 0 && m.agent != nil {
		st = m.agent.Stats()
	}
	if st.Steps > 0 {
		lines = append(lines, "")
		lines = append(lines, section("STATS"))
		tpsPart := ""
		if tps := st.AvgTPS(); tps > 0 {
			tpsPart = fmt.Sprintf(" · %.0f tok/s", tps)
		}
		lines = append(lines, dim.Render(truncate.String(fmt.Sprintf("%dt %ds%s", st.Turns, st.Steps, tpsPart), uint(innerW))))
		var row2 []string
		if st.CacheReported {
			cachePct := st.CacheHitPct()
			cStyle := dim
			switch {
			case cachePct >= 70:
				cStyle = lipgloss.NewStyle().Foreground(colGreen)
			case cachePct >= 30:
				cStyle = lipgloss.NewStyle().Foreground(colAmber)
			}
			row2 = append(row2, cStyle.Render(fmt.Sprintf("cache %.0f%%", cachePct)))
		}
		if ttft := st.AvgTTFT(); ttft > 0 {
			row2 = append(row2, faint.Render("ttft "+formatShortDuration(ttft)))
		}
		if len(row2) > 0 {
			lines = append(lines, strings.Join(row2, faint.Render(" · ")))
		}
		totLine := fmt.Sprintf("total %s tok", formatBigTokens(st.TotalTokens()))
		if st.CachedInputTok > 0 {
			totLine += fmt.Sprintf(" (%s cached)", formatBigTokens(st.CachedInputTok))
		}
		lines = append(lines, faint.Render(truncate.String(totLine, uint(innerW))))
	}

	// 3. Modified files
	lines = append(lines, "")
	totalAdd, totalDel := 0, 0
	for _, p := range m.changeOrder {
		if ch, ok := m.sessionChanges[p]; ok {
			totalAdd += ch.Added
			totalDel += ch.Removed
		}
	}
	if len(m.changeOrder) > 0 {
		stat := lipgloss.NewStyle().Foreground(colGreen).Render(fmt.Sprintf("+%d", totalAdd)) + " " +
			lipgloss.NewStyle().Foreground(colRed).Render(fmt.Sprintf("-%d", totalDel))
		lines = append(lines, section(fmt.Sprintf("FILES (%d)", len(m.changeOrder)))+"  "+stat)
		maxShow := 6
		start := 0
		if len(m.changeOrder) > maxShow {
			start = len(m.changeOrder) - maxShow
		}
		for _, p := range m.changeOrder[start:] {
			ch := m.sessionChanges[p]
			badge := lipgloss.NewStyle().Foreground(colGreen).Render(fmt.Sprintf("+%d", ch.Added)) +
				lipgloss.NewStyle().Foreground(colRed).Render(fmt.Sprintf(" -%d", ch.Removed))
			nameW := maxInt(8, innerW-lipgloss.Width(stripANSI(badge))-2)
			label := truncateMiddle(p, nameW)
			lines = append(lines, dim.Render(label)+" "+badge)
		}
		if start > 0 {
			lines = append(lines, faint.Render(fmt.Sprintf("… +%d earlier (/diff)", start)))
		}
	} else {
		lines = append(lines, section("FILES"))
		lines = append(lines, faint.Render("no edits this session"))
	}

	// 4. Todos
	if idx := m.lastTodoIndex(); idx >= 0 {
		lines = append(lines, "")
		detail := m.blocks[idx].detail
		if detail != "" {
			lines = append(lines, section("TODOS")+" "+faint.Render(detail))
		} else {
			lines = append(lines, section("TODOS"))
		}
		todoLines := strings.Split(strings.TrimRight(m.blocks[idx].content, "\n"), "\n")
		shown := 0
		for _, tl := range todoLines {
			if strings.TrimSpace(tl) == "" {
				continue
			}
			if shown >= 5 {
				lines = append(lines, faint.Render(fmt.Sprintf("… +%d more (/todos)", len(todoLines)-shown)))
				break
			}
			t := sidebarTodoLine(tl, innerW)
			switch {
			case strings.HasPrefix(tl, "✓"):
				lines = append(lines, lipgloss.NewStyle().Foreground(colGreen).Render(t))
			case strings.HasPrefix(tl, "◐"):
				lines = append(lines, lipgloss.NewStyle().Foreground(colAmber).Render(t))
			default:
				lines = append(lines, dim.Render(t))
			}
			shown++
		}
	}

	// 5. Workspace info
	lines = append(lines, "")
	lines = append(lines, section("WORKSPACE"))
	if m.branch != "" {
		lines = append(lines, dim.Render("⎇ "+truncate.String(m.branch, uint(innerW-2))))
	}
	skillCount := len(skills.Discover(m.root))
	mcpCount := len(mcp.Discover(m.root))
	cmdCount := len(customcmds.Discover(m.root))
	lines = append(lines, faint.Render(fmt.Sprintf("skills:%d · mcp:%d · cmds:%d", skillCount, mcpCount, cmdCount)))
	if m.agent != nil {
		if active := m.agent.LSP().ActiveLanguages(); len(active) > 0 {
			lines = append(lines, lipgloss.NewStyle().Foreground(colGreen).Render("lsp: "+truncate.String(strings.Join(active, ","), uint(maxInt(8, innerW-5)))))
		} else {
			if m.lspCheckedAt.IsZero() || time.Since(m.lspCheckedAt) > 30*time.Second {
				installed := 0
				for _, st := range lsp.DetectWorkspace(m.root, nil) {
					if st.Installed {
						installed++
					}
				}
				m.lspReadyCount = installed
				m.lspCheckedAt = time.Now()
			}
			if m.lspReadyCount > 0 {
				lines = append(lines, faint.Render(fmt.Sprintf("lsp: %d ready (/lsp)", m.lspReadyCount)))
			}
		}
	}
	if len(m.cfg.AllowPatterns) > 0 {
		lines = append(lines, faint.Render(fmt.Sprintf("allow rules: %d", len(m.cfg.AllowPatterns))))
	}
	lines = append(lines, "")
	lines = append(lines, faint.Render("ctrl+b hide · /diff · ctrl+o"))

	// Fit strictly to viewport height so JoinHorizontal aligns cleanly.
	if len(lines) > h {
		lines = lines[:h]
	}
	for len(lines) < h {
		lines = append(lines, "")
	}

	divider := lipgloss.NewStyle().Foreground(colBorder).Render("│")
	out := make([]string, h)
	for i := 0; i < h; i++ {
		cell := lines[i]
		pad := innerW - lipgloss.Width(cell)
		if pad < 0 {
			pad = 0
		}
		out[i] = divider + " " + cell + strings.Repeat(" ", pad) + " "
	}
	return strings.Join(out, "\n")
}

func truncateMiddle(s string, maxW int) string {
	if len(s) <= maxW || maxW < 6 {
		return truncate.String(s, uint(maxInt(1, maxW)))
	}
	tail := maxW - 2
	return "…" + s[len(s)-tail:]
}

// sidebarTodoLine truncates one todo row to the sidebar width and prepares
// it for display. The status glyph ("✓ ", "◐ ", "○ ") stays on the left;
// the task text after it goes through the RTL display transform so Persian
// todos read in the right order instead of letter-reversed. Truncation runs
// on the logical text first, so a long Persian todo loses its end, not its
// beginning.
func sidebarTodoLine(line string, width int) string {
	t := truncate.String(line, uint(maxInt(1, width)))
	prefix, rest := "", t
	if rs := []rune(t); len(rs) >= 2 && rs[1] == ' ' && !unicode.IsLetter(rs[0]) && !unicode.IsDigit(rs[0]) {
		prefix, rest = string(rs[:2]), string(rs[2:])
	}
	return prefix + rtl.Display(rest, rtlMode)
}
