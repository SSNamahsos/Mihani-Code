package ui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
)

func logoBlock() string {
	lines := []string{
		`      .----.      `,
		`   .-'  \  /  '-.  `,
		`  /    .----.    \ `,
		` |    / #### \    |`,
		`<----| #    # |--->`,
		` |    \ #### /    |`,
		`  \    '----'    / `,
		`   '-.  /  \  .-'  `,
		`      '----'      `,
	}
	red := lipgloss.NewStyle().Foreground(lipgloss.Color("#ff2a2a")).Bold(true)
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("#8a1018"))
	for i, line := range lines {
		if strings.Contains(line, "#") {
			lines[i] = red.Render(line)
			continue
		}
		lines[i] = dim.Render(line)
	}
	return strings.Join(lines, "\n")
}
