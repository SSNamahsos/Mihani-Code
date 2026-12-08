package ui

import (
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/SSNamahsos/Mihani-Code/internal/agent"
	"github.com/SSNamahsos/Mihani-Code/internal/config"
	"github.com/SSNamahsos/Mihani-Code/internal/tools"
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
	for _, want := range []string{"Mihani Code", "v1.0.0", "Sign in to Mihani", "New session", "Resume session", "Changelog", "Quit", "ctrl+n", "ctrl+q"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("home missing %q\n%s", want, plain)
		}
	}
	// Signed out, the card also offers "Sign in to Mihani" above the usual rows.
	if len(m.homeHits) != 5 {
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

func TestLogoIsASolidMark(t *testing.T) {
	plain := stripANSI(logoBlock())
	lines := strings.Split(plain, "\n")
	if len(lines) < 7 {
		t.Fatalf("logo should read as a mark, got %d lines", len(lines))
	}
	if strings.Contains(plain, "#") {
		t.Fatalf("logo still uses hash blocks:\n%s", plain)
	}
	width := lipgloss.Width(lines[0])
	for _, line := range lines {
		if lipgloss.Width(line) != width {
			t.Fatalf("logo line widths differ: %q vs %d\n%s", line, width, plain)
		}
	}
}

func TestAskAnswerStopsTheSpinner(t *testing.T) {
	m := newTestModel(100, 40)
	m.busy = true
	m.blocks = append(m.blocks, &block{
		kind: blockTool, label: tools.ToolAskUser, status: statusRunning, detail: "Which DB?",
	})
	m.activeTool = 0
	ans := make(chan string, 1)
	m.handle(agent.Event{Kind: "ask", Text: "Which DB?", Input: map[string]any{
		"question": "Which DB?",
		"options":  []any{"postgres", "sqlite"},
	}, Answer: ans})
	_, _, _ = m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})
	if m.blocks[0].status != statusDone {
		t.Fatalf("ask card still loading: %s", m.blocks[0].status)
	}
	if !strings.Contains(m.blocks[0].content, "postgres") {
		t.Fatalf("answer not shown on the card: %q", m.blocks[0].content)
	}
	if m.activity != "continuing with your answer" {
		t.Fatalf("activity = %q", m.activity)
	}
	select {
	case got := <-ans:
		if got != "postgres" {
			t.Fatalf("delivered %q", got)
		}
	default:
		t.Fatal("answer was not delivered")
	}
}

func TestScrollbarRendersWhenTranscriptOverflows(t *testing.T) {
	m := newTestModel(80, 24)
	m.relayout()
	for i := 0; i < 40; i++ {
		m.appendBlock(&block{kind: blockAssistant, content: fmt.Sprintf("row %d of a long transcript", i), finalized: true})
	}
	m.refreshView()
	view := stripANSI(m.transcriptView())
	if !strings.Contains(view, "┃") {
		t.Fatalf("scrollbar missing from the transcript:\n%s", view)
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
