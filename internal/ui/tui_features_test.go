package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/SSNamahsos/Mihani-Code/internal/agent"
	"github.com/SSNamahsos/Mihani-Code/internal/config"
	"github.com/SSNamahsos/Mihani-Code/internal/tools"
)

func TestAtFilePickerFuzzyAndInsert(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "internal", "agent"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "internal", "agent", "subagent.go"), []byte("package agent\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("# readme\n"), 0644); err != nil {
		t.Fatal(err)
	}

	m := newTestModel(100, 32)
	m.root = root

	// Emails must not trigger the @ file picker.
	m.input.SetValue("email user@example.com")
	if m.showAtPicker() {
		t.Fatal("email address should not open @file picker")
	}

	// Typing @sub opens picker and matches internal/agent/subagent.go.
	m.input.SetValue("inspect @sub")
	if !m.showAtPicker() {
		t.Fatal("@sub should open @file picker")
	}
	matches := m.filteredAtFiles()
	if len(matches) == 0 || matches[0] != "internal/agent/subagent.go" {
		t.Fatalf("unexpected fuzzy matches: %v", matches)
	}
	if view := stripANSI(m.atPickerView()); !strings.Contains(view, "subagent.go") {
		t.Fatalf("picker view missing file: %s", view)
	}

	// Pressing Tab inserts the selected file path and closes the picker.
	_, _, handled := m.handleKey(tea.KeyMsg{Type: tea.KeyTab})
	if !handled {
		t.Fatal("tab should be handled by @file picker")
	}
	if got := m.input.Value(); got != "inspect @internal/agent/subagent.go " {
		t.Fatalf("unexpected composer value after insert: %q", got)
	}
	if m.showAtPicker() {
		t.Fatal("picker should close after inserting selection")
	}
}

func TestSearchableModelsOverlayFiltersAndSelects(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	m := newTestModel(100, 32)
	m.cfg.CurrentProvider = "test"
	m.cfg.Providers = map[string]config.Provider{
		"test": {
			Label:  "Test Provider",
			Models: []string{"alpha-1", "beta-2", "claude-sonnet-5", "deepseek-v4"},
		},
	}
	m.cfg.CurrentModel = "alpha-1"

	m.command("/models")
	if !strings.HasPrefix(m.overlay, "Models ·") {
		t.Fatalf("expected models overlay, got %q", m.overlay)
	}

	// Type "deep" to filter down to deepseek-v4.
	for _, r := range "deep" {
		m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	if m.overlayQuery != "deep" {
		t.Fatalf("overlayQuery = %q, want deep", m.overlayQuery)
	}
	if view := stripANSI(m.overlayView()); !strings.Contains(view, "deepseek-v4") || strings.Contains(view, "alpha-1") {
		t.Fatalf("filtered view wrong:\n%s", view)
	}

	// Pressing Enter selects the filtered model, not index 0 of the full list.
	m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})
	if m.overlay != "" {
		t.Fatal("overlay should close after selection")
	}
	if m.cfg.CurrentModel != "deepseek-v4" {
		t.Fatalf("CurrentModel = %q, want deepseek-v4", m.cfg.CurrentModel)
	}
}

func TestSidebarAutoWideToggleAndFileStats(t *testing.T) {
	m := newTestModel(120, 36)
	m.root = t.TempDir()
	// Hidden on empty home card.
	if m.showSidebar() {
		t.Fatal("sidebar should stay hidden on home card")
	}

	m.appendBlock(&block{kind: blockUser, content: "edit code"})
	if !m.showSidebar() {
		t.Fatal("sidebar should auto-open on wide terminal once session has blocks")
	}

	m.handle(agent.Event{Kind: "tool_start", Tool: tools.ToolEditFile, ToolCallID: "t1", Input: map[string]any{"path": "main.go"}})
	m.handle(agent.Event{
		Kind:       "tool_done",
		Tool:       tools.ToolEditFile,
		ToolCallID: "t1",
		ToolResult: "OK: edited main.go (1 replacement)",
		Change:     &tools.FileChange{Path: "main.go", Added: 5, Removed: 2, Diff: "--- main.go\n+++ main.go\n@@ -1,2 +1,5 @@\n+new"},
	})

	rendered := stripANSI(m.View())
	if !strings.Contains(rendered, "FILES (1)") || !strings.Contains(rendered, "main.go") || !strings.Contains(rendered, "+5") {
		t.Fatalf("sidebar missing modified file stats:\n%s", rendered)
	}

	// Ctrl+B hides the sidebar.
	m.handleKey(tea.KeyMsg{Type: tea.KeyCtrlB})
	if m.showSidebar() {
		t.Fatal("ctrl+b should hide sidebar")
	}

	// /diff opens scrollable diff viewer using tracked change.
	m.command("/diff")
	if !m.diffOpen {
		t.Fatal("/diff should open diff viewer")
	}
	if dv := stripANSI(m.View()); !strings.Contains(dv, "Workspace Diff") || !strings.Contains(dv, "main.go") {
		t.Fatalf("diff view missing content:\n%s", dv)
	}
	m.handleKey(tea.KeyMsg{Type: tea.KeyEsc})
	if m.diffOpen {
		t.Fatal("esc should close diff viewer")
	}
}

func TestParallelToolCardsUpdateIndependently(t *testing.T) {
	m := newTestModel(100, 30)
	m.handle(agent.Event{Kind: "tool_start", Tool: tools.ToolReadFile, ToolCallID: "call-a", Input: map[string]any{"path": "a.go"}})
	m.handle(agent.Event{Kind: "tool_start", Tool: tools.ToolReadFile, ToolCallID: "call-b", Input: map[string]any{"path": "b.go"}})

	// Finish call-a BEFORE call-b (out of LIFO order).
	m.handle(agent.Event{Kind: "tool_done", Tool: tools.ToolReadFile, ToolCallID: "call-a", ToolResult: "ok a"})
	if m.blocks[0].status != statusDone || m.blocks[1].status != statusRunning {
		t.Fatalf("expected block 0 done and block 1 running, got %s / %s", m.blocks[0].status, m.blocks[1].status)
	}
	m.handle(agent.Event{Kind: "tool_done", Tool: tools.ToolReadFile, ToolCallID: "call-b", ToolResult: "ok b"})
	if m.blocks[1].status != statusDone {
		t.Fatalf("expected block 1 done, got %s", m.blocks[1].status)
	}
}

func TestExpandToolsAndCustomCommandsInPalette(t *testing.T) {
	root := t.TempDir()
	cmdDir := filepath.Join(root, ".mihani", "commands")
	if err := os.MkdirAll(cmdDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cmdDir, "audit.md"), []byte("---\ndescription: Security audit\n---\nAudit $ARGUMENTS"), 0644); err != nil {
		t.Fatal(err)
	}

	m := newTestModel(100, 30)
	m.root = root
	m.input.SetValue("/au")
	items := m.filteredCommands()
	if len(items) != 1 || items[0].name != "/audit" {
		t.Fatalf("expected custom /audit command in palette, got %+v", items)
	}

	prev := expandToolOutput
	defer func() { expandToolOutput = prev }()
	expandToolOutput = false
	m.handleKey(tea.KeyMsg{Type: tea.KeyCtrlO})
	if !expandToolOutput {
		t.Fatal("ctrl+o should toggle expandToolOutput on")
	}
}

func TestGranularPermissionSaveFromApprovalModal(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	m := newTestModel(100, 30)
	ch := make(chan bool, 1)
	m.handle(agent.Event{
		Kind:     "permission",
		Tool:     tools.ToolBash,
		Input:    map[string]any{"command": "go test ./..."},
		Approval: ch,
	})
	if m.approvalPattern != "Mihani_Bash:go test" {
		t.Fatalf("approvalPattern = %q", m.approvalPattern)
	}
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'p'}})
	if ok := <-ch; !ok {
		t.Fatal("p should approve the pending call")
	}
	if !m.cfg.AllowsTool(tools.ToolBash, map[string]any{"command": "go test ./internal/tools"}) {
		t.Fatal("saved pattern should authorize subsequent matching command")
	}
}

func TestSettingsEditsContextWindowOutputAndIterations(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	m := newTestModel(100, 34)
	m.cfg.ContextWindow = 200_000
	m.cfg.MaxTokens = 16_384
	m.cfg.MaxIterations = 40

	m.command("/settings")
	if m.overlay != "Settings" {
		t.Fatalf("expected Settings overlay, got %q", m.overlay)
	}
	// Select "Context window"
	ctxIdx := -1
	for i, it := range m.overlayItems {
		if it.label == "Context window" {
			ctxIdx = i
			break
		}
	}
	if ctxIdx < 0 {
		t.Fatal("Context window row missing from settings")
	}
	m.overlayIndex = ctxIdx
	m.selectOverlayItem()
	if m.overlay != "Context window" {
		t.Fatalf("expected Context window submenu, got %q", m.overlay)
	}
	// Pick 4M from contextWindowPresets
	fourM := -1
	for i, p := range contextWindowPresets {
		if p.tokens == 4_000_000 {
			fourM = i
			break
		}
	}
	if fourM < 0 {
		t.Fatal("4M preset missing")
	}
	m.overlayIndex = fourM
	m.selectOverlayItem()
	if m.cfg.ContextWindow != 4_000_000 {
		t.Fatalf("ContextWindow = %d, want 4000000", m.cfg.ContextWindow)
	}
	if m.overlay != "Settings" {
		t.Fatalf("should return to Settings after picking context window, got %q", m.overlay)
	}

	// Verify Max output tokens and Max iterations submenus also open and save.
	for i, it := range m.overlayItems {
		if it.label == "Max output tokens" {
			m.overlayIndex = i
			break
		}
	}
	m.selectOverlayItem()
	if m.overlay != "Max output tokens" {
		t.Fatalf("expected Max output tokens submenu, got %q", m.overlay)
	}
	m.overlayIndex = 3 // 32K
	m.selectOverlayItem()
	if m.cfg.MaxTokens != 32_768 {
		t.Fatalf("MaxTokens = %d, want 32768", m.cfg.MaxTokens)
	}

	for i, it := range m.overlayItems {
		if it.label == "Max iterations" {
			m.overlayIndex = i
			break
		}
	}
	m.selectOverlayItem()
	if m.overlay != "Max iterations" {
		t.Fatalf("expected Max iterations submenu, got %q", m.overlay)
	}
	m.overlayIndex = 3 // 100
	m.selectOverlayItem()
	if m.cfg.MaxIterations != 100 {
		t.Fatalf("MaxIterations = %d, want 100", m.cfg.MaxIterations)
	}
}

func TestSettingsMihaniServerSwitchesBetweenIranAndGlobal(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	m := newTestModel(100, 34)
	m.cfg = cfg

	m.command("/settings")
	idx := -1
	for i, it := range m.overlayItems {
		if it.label == "Mihani server" {
			idx = i
			break
		}
	}
	if idx < 0 {
		t.Fatal("Mihani server row missing from /settings")
	}
	m.overlayIndex = idx
	m.selectOverlayItem()
	if m.overlay != "Mihani server" {
		t.Fatalf("expected Mihani server submenu, got %q", m.overlay)
	}
	// Pick index 1 = Global (mihani-circle.ir)
	m.overlayIndex = 1
	m.selectOverlayItem()
	if m.cfg.Region() != config.RegionGlobal {
		t.Fatalf("Region = %q, want global", m.cfg.Region())
	}
	if got := m.cfg.Providers[config.BuiltinPrimary].BaseURL; got != config.APIBaseURLGlobal {
		t.Fatalf("BaseURL = %q, want %q", got, config.APIBaseURLGlobal)
	}
	if got := m.activeAISiteURL(); got != config.AISiteBaseURLGlobal {
		t.Fatalf("activeAISiteURL = %q, want %q", got, config.AISiteBaseURLGlobal)
	}

	// Reloading config from disk preserves Global region and BaseURL.
	reloaded, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Region() != config.RegionGlobal || reloaded.Providers[config.BuiltinPrimary].BaseURL != config.APIBaseURLGlobal {
		t.Fatalf("reloaded config did not persist global region: region=%q base=%q",
			reloaded.Region(), reloaded.Providers[config.BuiltinPrimary].BaseURL)
	}
}

func TestSlashLSPAndMapCommands(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "server.go"), []byte("package srv\n\ntype Server struct{}\nfunc StartServer() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	m := newTestModel(110, 34)
	m.root = root
	m.agent.Root = root

	m.command("/lsp")
	if len(m.blocks) == 0 || !strings.Contains(m.blocks[len(m.blocks)-1].content, "gopls") {
		t.Fatalf("/lsp did not report detected gopls: %+v", m.blocks)
	}

	m.command("/map")
	if len(m.blocks) < 2 || !strings.Contains(m.blocks[len(m.blocks)-1].content, "func StartServer()") {
		t.Fatalf("/map did not render workspace repo map: %+v", m.blocks)
	}

	m.command("/agents")
	last := m.blocks[len(m.blocks)-1].content
	for _, want := range []string{"explore", "reviewer", "architect", "coder", "worktree"} {
		if !strings.Contains(last, want) {
			t.Fatalf("/agents missing %q:\n%s", want, last)
		}
	}

	// Test /stats dashboard + composer invisible control-char sanitization + / reset.
	m.sessionStats = agent.SessionStats{
		Turns:          2,
		Steps:          5,
		TotalInputTok:  100000,
		CachedInputTok: 92000,
		TotalOutputTok: 400,
		CacheReported:  true,
		LastTPS:        34.5,
	}
	m.command("/stats")
	statsOut := m.blocks[len(m.blocks)-1].content
	for _, want := range []string{"2 turns · 5 steps", "Cache hit", "92%", "System prompt", "Tool definitions", "Messages"} {
		if !strings.Contains(statsOut, want) {
			t.Fatalf("/stats missing %q:\n%s", want, statsOut)
		}
	}

	// Invisible NUL/control bytes must never enter composer or block '/'.
	m.input.Reset()
	m.input.InsertString("\x00\x00\u200b\ufeff   ")
	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}})
	m.input.InsertString("/")
	if !m.showCommands() || m.input.Value() != "/" {
		t.Fatalf("slash command blocked by invisible chars: showCommands=%v value=%q", m.showCommands(), m.input.Value())
	}
}
