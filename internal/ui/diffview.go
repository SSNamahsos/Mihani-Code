package ui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/SSNamahsos/Mihani-Code/internal/gitx"
)

// openDiffViewer loads the workspace git diff (plus any tracked session diffs
// for untracked files or non-git workspaces) into a scrollable modal viewer.
func (m *Model) openDiffViewer() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var sections []string
	if gitOut, err := gitx.Diff(ctx, m.root); err == nil {
		cleaned := stripGitCRLFWarnings(gitOut)
		if strings.TrimSpace(cleaned) != "" {
			sections = append(sections, cleaned)
		}
	}
	// Include tracked session diffs for files not already shown in git diff
	// (e.g. newly created untracked files or non-git folders).
	joined := strings.Join(sections, "\n")
	for _, path := range m.changeOrder {
		ch := m.sessionChanges[path]
		if ch.Diff == "" {
			continue
		}
		if strings.Contains(joined, "+++ b/"+path) || strings.Contains(joined, "+++ "+path) {
			continue
		}
		sections = append(sections, ch.Diff)
	}

	raw := strings.TrimSpace(strings.Join(sections, "\n\n"))
	if raw == "" {
		m.appendBlock(&block{kind: blockInfo, content: "no workspace changes to diff"})
		return
	}

	w := maxInt(40, m.width-8)
	h := maxInt(6, m.height-8)
	vp := viewport.New(w, h)
	vp.SetContent(colorizeDiffFull(raw, w))
	m.diffVp = vp
	m.diffOpen = true
}

func (m *Model) closeDiffViewer() {
	m.diffOpen = false
}

func (m *Model) updateDiffKey(key tea.KeyMsg) tea.Cmd {
	switch key.String() {
	case "esc", "q", "ctrl+c":
		m.closeDiffViewer()
	case "up", "k":
		m.diffVp.LineUp(1)
	case "down", "j":
		m.diffVp.LineDown(1)
	case "pgup", "b":
		m.diffVp.HalfViewUp()
	case "pgdown", "f", " ":
		m.diffVp.HalfViewDown()
	case "g", "home":
		m.diffVp.GotoTop()
	case "G", "end":
		m.diffVp.GotoBottom()
	}
	return nil
}

func (m *Model) diffView() string {
	boxW := maxInt(46, m.width-4)
	m.diffVp.Width = maxInt(20, boxW-4)
	m.diffVp.Height = maxInt(6, m.height-8)

	title := lipgloss.NewStyle().Bold(true).Foreground(colAccent).Render("Workspace Diff")
	pct := fmt.Sprintf("%.0f%%", m.diffVp.ScrollPercent()*100)
	meta := lipgloss.NewStyle().Foreground(colFaint).Render("  " + pct)
	hint := lipgloss.NewStyle().Foreground(colFaint).Render("↑↓/jk scroll · pgup/pgdn page · g/G top/bottom · esc/q close")

	body := lipgloss.JoinVertical(lipgloss.Left,
		title+meta,
		"",
		m.diffVp.View(),
		"",
		hint,
	)
	box := lipgloss.NewStyle().
		Border(boxBorder()).
		BorderForeground(colBorder).
		Padding(1, 2).
		Width(boxW).
		Render(body)
	return lipgloss.Place(m.width, maxInt(1, m.height), lipgloss.Center, lipgloss.Center, box)
}

func colorizeDiffFull(diff string, w int) string {
	return colorizeDiffLimit(diff, w, 0)
}

func stripGitCRLFWarnings(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		if strings.HasPrefix(l, "warning: in the working copy of ") ||
			strings.HasPrefix(l, "warning: LF will be replaced by CRLF") ||
			strings.HasPrefix(l, "warning: CRLF will be replaced by LF") ||
			strings.HasPrefix(l, "The file will have its original line endings") {
			continue
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}
