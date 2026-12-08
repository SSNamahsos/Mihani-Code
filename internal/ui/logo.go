package ui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// logoBlock renders the Mihani Code terminal emblem on the home screen.
// Every row is padded to an identical cell width so lipgloss joins it cleanly
// beside the welcome menu.
func logoBlock() string {
	border := lipgloss.NewStyle().Foreground(colBorder)
	g1 := lipgloss.NewStyle().Foreground(lipgloss.Color("#fab283")).Bold(true)
	g2 := lipgloss.NewStyle().Foreground(lipgloss.Color("#f5a742")).Bold(true)
	g3 := lipgloss.NewStyle().Foreground(lipgloss.Color("#e88c6a")).Bold(true)
	g4 := lipgloss.NewStyle().Foreground(lipgloss.Color("#d4745c")).Bold(true)
	g5 := lipgloss.NewStyle().Foreground(lipgloss.Color("#b5604e")).Bold(true)
	prompt := lipgloss.NewStyle().Foreground(colAccent).Bold(true)
	word := lipgloss.NewStyle().Foreground(colBright).Bold(true)

	if plainUI {
		rows := []string{
			border.Render("+----------------+"),
			border.Render("|") + "                " + border.Render("|"),
			border.Render("|") + "    " + g1.Render("|\\    /|") + "    " + border.Render("|"),
			border.Render("|") + "    " + g2.Render("| \\  / |") + "    " + border.Render("|"),
			border.Render("|") + "    " + g3.Render("|  \\/  |") + "    " + border.Render("|"),
			border.Render("|") + "    " + g4.Render("|      |") + "    " + border.Render("|"),
			border.Render("|") + "    " + g5.Render("|      |") + "    " + border.Render("|"),
			border.Render("|") + "   " + prompt.Render(">_") + " " + word.Render("mihani") + "    " + border.Render("|"),
			border.Render("+----------------+"),
		}
		return strings.Join(rows, "\n")
	}

	bL := border.Render("│")
	bR := border.Render("│")
	rows := []string{
		border.Render("╭────────────────╮"),
		bL + "                " + bR,
		bL + "  " + g1.Render("██▄      ▄██") + "  " + bR,
		bL + "  " + g2.Render("████▄  ▄████") + "  " + bR,
		bL + "  " + g3.Render("██ ▀████▀ ██") + "  " + bR,
		bL + "  " + g4.Render("██   ▀▀   ██") + "  " + bR,
		bL + "  " + g5.Render("██        ██") + "  " + bR,
		bL + "   " + prompt.Render("›_") + " " + word.Render("mihani") + "    " + bR,
		border.Render("╰────────────────╯"),
	}
	return strings.Join(rows, "\n")
}
