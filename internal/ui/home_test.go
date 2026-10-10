package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/SSNamahsos/Mihani-Code/internal/config"
)

func TestHomeMenuClickQuits(t *testing.T) {
	m := newTestModel(100, 40)
	m.version = "v1.0.0"
	m.sessionID = "session-id"
	m.cfg = config.Config{CurrentProvider: "mihani", CurrentModel: "test-model"}
	m.view.Width = 98
	m.view.Height = 30
	view := m.welcome()
	plain := stripANSI(view)
	for _, want := range []string{"Mihani Code", "v1.0.0", "New session", "Resume session", "Changelog", "Quit", "ctrl+n", "ctrl+q"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("home missing %q\n%s", want, plain)
		}
	}
	if len(m.homeHits) != 4 {
		t.Fatalf("home hits = %+v", m.homeHits)
	}
	var hit homeHit
	for _, h := range m.homeHits {
		if h.id == "quit" {
			hit = h
		}
	}
	if hit.id == "" {
		t.Fatal("quit row was not clickable")
	}
	x := hit.x0 + 1
	m.mousePress(tea.MouseMsg{X: x, Y: hit.row, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	cmd := m.mouseRelease(tea.MouseMsg{X: x, Y: hit.row, Button: tea.MouseButtonLeft, Action: tea.MouseActionRelease})
	if cmd == nil || !m.quitting {
		t.Fatalf("clicking Quit did not quit (quitting=%v cmd=%v)", m.quitting, cmd != nil)
	}
}

func TestCtrlNStartsNewSessionFromHome(t *testing.T) {
	m := newTestModel(100, 40)
	m.sessionID = "old"
	m.cfg = config.Config{ContextWindow: 200_000, BudgetUSD: -1}
	_, cmd, handled := m.handleKey(tea.KeyMsg{Type: tea.KeyCtrlN})
	if !handled || cmd != nil {
		t.Fatalf("ctrl+n handled=%v cmd=%v", handled, cmd != nil)
	}
	if len(m.blocks) != 1 || !strings.Contains(m.blocks[0].content, "started new session") {
		t.Fatalf("ctrl+n did not start a session: %+v", m.blocks)
	}
}
