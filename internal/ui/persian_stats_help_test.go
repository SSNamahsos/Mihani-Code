package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// formatK always reports thousands: callers append "k", so a raw count
// under 1000 must not come back unscaled ("669" + "k" = "669k").
func TestFormatKScalesSmallCounts(t *testing.T) {
	cases := map[int]string{0: "0", 40: "0.1", 669: "0.7", 6400: "6.4", 200000: "200.0"}
	for n, want := range cases {
		if got := formatK(n); got != want {
			t.Fatalf("formatK(%d) = %q, want %q", n, got, want)
		}
	}
}

// /help typed on a fresh session must show the command list right away.
func TestHelpOnFreshSessionIsVisible(t *testing.T) {
	m := newTestModel(120, 32)
	m.input.SetValue("/help")
	next, _, _ := m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})
	if mp, ok := next.(*Model); ok && mp != nil {
		m = *mp
	}
	if v := m.View(); !strings.Contains(v, "Commands") {
		t.Fatalf("/help left the screen without the command list:\n%s", v)
	}
}

// Persian todos in the sidebar keep their status glyph on the left and are
// reordered for display instead of showing letter-reversed.
func TestSidebarTodoLinePersian(t *testing.T) {
	got := sidebarTodoLine("○ رفع باگ", 30)
	if got != "○ گاب عفر" {
		t.Fatalf("sidebarTodoLine = %q, want %q", got, "○ گاب عفر")
	}
	if got := sidebarTodoLine("✓ write tests", 30); got != "✓ write tests" {
		t.Fatalf("latin todo changed: %q", got)
	}
}
