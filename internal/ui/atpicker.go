package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/reflow/truncate"
)

const (
	atPickerMaxFiles   = 3000
	atPickerMaxVisible = 6
	atCacheTTL         = 15 * time.Second
)

var atSkipDirs = map[string]bool{
	".git": true, "node_modules": true, "vendor": true,
	"dist": true, "build": true, ".mihani": true,
	"target": true, "__pycache__": true, ".venv": true, "venv": true,
}

// activeAtToken inspects the composer text at the cursor and returns the active
// @<query> token if the cursor is currently inside one. Emails like a@b.com are
// ignored because '@' must be at index 0 or immediately preceded by whitespace.
func (m *Model) activeAtToken() (query string, startCol int, ok bool) {
	if m.input == nil {
		return "", 0, false
	}
	if m.input.row < 0 || m.input.row >= len(m.input.lines) {
		return "", 0, false
	}
	line := m.input.lines[m.input.row]
	col := m.input.col
	if col > len(line) {
		col = len(line)
	}
	// Walk backward from cursor to find the start of the current word.
	i := col
	for i > 0 && line[i-1] != ' ' && line[i-1] != '\t' {
		i--
	}
	if i >= col || line[i] != '@' {
		return "", 0, false
	}
	token := string(line[i+1 : col])
	// Do not trigger if the user dismissed this exact cursor position.
	if m.atDismissed && m.atDismissRow == m.input.row && m.atDismissStart == i {
		return "", 0, false
	}
	return token, i, true
}

func (m *Model) showAtPicker() bool {
	if m.showCommands() {
		return false
	}
	_, _, ok := m.activeAtToken()
	return ok
}

func (m *Model) refreshAtFiles() {
	if m.root == "" {
		return
	}
	if len(m.atFiles) > 0 && time.Since(m.atFilesAt) < atCacheTTL {
		return
	}
	var files []string
	_ = filepath.Walk(m.root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info == nil {
			return nil
		}
		if info.IsDir() {
			if p != m.root && atSkipDirs[info.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		rel, rerr := filepath.Rel(m.root, p)
		if rerr != nil {
			return nil
		}
		files = append(files, filepath.ToSlash(rel))
		if len(files) >= atPickerMaxFiles {
			return filepath.SkipAll
		}
		return nil
	})
	sort.Strings(files)
	m.atFiles = files
	m.atFilesAt = time.Now()
}

func (m *Model) filteredAtFiles() []string {
	query, _, ok := m.activeAtToken()
	if !ok {
		return nil
	}
	m.refreshAtFiles()
	if query == "" {
		if len(m.atFiles) > 25 {
			return m.atFiles[:25]
		}
		return m.atFiles
	}
	type scored struct {
		path  string
		score int
	}
	var matches []scored
	for _, f := range m.atFiles {
		if sc, matched := fuzzyScore(query, f); matched {
			matches = append(matches, scored{path: f, score: sc})
		}
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].score != matches[j].score {
			return matches[i].score > matches[j].score
		}
		if len(matches[i].path) != len(matches[j].path) {
			return len(matches[i].path) < len(matches[j].path)
		}
		return matches[i].path < matches[j].path
	})
	limit := len(matches)
	if limit > 25 {
		limit = 25
	}
	out := make([]string, limit)
	for i := 0; i < limit; i++ {
		out[i] = matches[i].path
	}
	return out
}

// fuzzyScore returns a match score (higher is better) for query against target.
// It rewards exact basename matches, contiguous substrings, and path-boundary
// subsequence hits.
func fuzzyScore(query, target string) (int, bool) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return 1, true
	}
	t := strings.ToLower(target)
	base := strings.ToLower(filepath.Base(target))

	score := 0
	if base == q {
		return 1000, true
	}
	if strings.HasPrefix(base, q) {
		score += 400
	} else if strings.Contains(base, q) {
		score += 250
	} else if strings.Contains(t, q) {
		score += 150
	}

	// Subsequence match across the whole path.
	qi := 0
	streak := 0
	for ti := 0; ti < len(t) && qi < len(q); ti++ {
		if t[ti] == q[qi] {
			qi++
			streak++
			score += 10 + streak*3
			if ti == 0 || t[ti-1] == '/' || t[ti-1] == '_' || t[ti-1] == '-' || t[ti-1] == '.' {
				score += 15
			}
		} else {
			streak = 0
		}
	}
	if qi < len(q) {
		return 0, false
	}
	return score, true
}

// applyAtSelection replaces the active @<query> token in the composer with
// @<selected> followed by a trailing space.
func (m *Model) applyAtSelection(selected string) {
	_, startCol, ok := m.activeAtToken()
	if !ok {
		return
	}
	line := m.input.lines[m.input.row]
	col := m.input.col
	if col > len(line) {
		col = len(line)
	}
	replacement := []rune("@" + selected + " ")
	head := append([]rune{}, line[:startCol]...)
	tail := append([]rune{}, line[col:]...)
	m.input.lines[m.input.row] = append(append(head, replacement...), tail...)
	m.input.col = startCol + len(replacement)
	m.input.clampCursor()
	m.atIndex = 0
	m.atDismissed = false
	m.resizeComposer()
}

func (m *Model) atPickerHeight() int {
	if !m.showAtPicker() {
		return 0
	}
	n := len(m.filteredAtFiles())
	if n == 0 {
		return 3
	}
	if n > atPickerMaxVisible {
		n = atPickerMaxVisible
	}
	return n + 3 // border (2) + header (1) + rows
}

func (m *Model) atPickerView() string {
	query, _, _ := m.activeAtToken()
	items := m.filteredAtFiles()
	if m.atIndex >= len(items) {
		m.atIndex = 0
	}
	header := lipgloss.NewStyle().Bold(true).Foreground(colAccent).Render("@ files") +
		lipgloss.NewStyle().Foreground(colFaint).Render(fmt.Sprintf("  filter: %q · ↑↓ select · tab/enter insert · esc close", query))

	rows := []string{header}
	if len(items) == 0 {
		rows = append(rows, lipgloss.NewStyle().Foreground(colDim).Render("  no matching files"))
	} else {
		start := 0
		end := len(items)
		if len(items) > atPickerMaxVisible {
			start = maxInt(0, minInt(len(items)-atPickerMaxVisible, m.atIndex-atPickerMaxVisible/2))
			end = start + atPickerMaxVisible
		}
		maxW := maxInt(24, m.width-12)
		for i := start; i < end; i++ {
			style := lipgloss.NewStyle().Foreground(colDim)
			prefix := "  "
			if i == m.atIndex {
				style = lipgloss.NewStyle().Foreground(colAccent).Bold(true)
				prefix = "› "
			}
			rows = append(rows, style.Render(prefix+truncate.String(items[i], uint(maxW))))
		}
	}
	return lipgloss.NewStyle().
		Border(boxBorder()).
		BorderForeground(colBorder).
		Padding(0, 1).
		Width(maxInt(30, m.width-6)).
		Render(strings.Join(rows, "\n"))
}
