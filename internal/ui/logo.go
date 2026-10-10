package ui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
)

func logoBlock() string {
	raw := []string{
		`     ▄▄▄▄▄`,
		`   ▄██▀▀▀██▄`,
		`  ██   ▄▄   ██`,
		` ██  ██  ██  ██`,
		`██←██████████→██`,
		` ██  ██  ██  ██`,
		`  ██   ▀▀   ██`,
		`   ▀██▄▄▄██▀`,
		`     ▀▀▀▀▀`,
	}
	maxW := 0
	for _, line := range raw {
		if w := lipgloss.Width(line); w > maxW {
			maxW = w
		}
	}
	core := lipgloss.NewStyle().Foreground(lipgloss.Color("#ff2a2a")).Bold(true)
	ring := lipgloss.NewStyle().Foreground(lipgloss.Color("#ffd0d0")).Bold(true)
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("#9a1c1c"))
	out := make([]string, len(raw))
	for i, line := range raw {
		pad := maxW - lipgloss.Width(line)
		left := pad / 2
		line = strings.Repeat(" ", left) + line + strings.Repeat(" ", pad-left)
		switch {
		case strings.Contains(line, "←") || strings.Contains(line, "→"):
			out[i] = ring.Render(line)
		case strings.Contains(line, "▄▄▄") || strings.Contains(line, "▀▀▀"):
			out[i] = dim.Render(line)
		default:
			out[i] = core.Render(line)
		}
	}
	return strings.Join(out, "\n")
}
