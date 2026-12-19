package ui

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/SSNamahsos/Mihani-Code/internal/agent"
	"github.com/SSNamahsos/Mihani-Code/internal/agents"
	customcmds "github.com/SSNamahsos/Mihani-Code/internal/commands"
	"github.com/SSNamahsos/Mihani-Code/internal/config"
	"github.com/SSNamahsos/Mihani-Code/internal/gitx"
	"github.com/SSNamahsos/Mihani-Code/internal/lsp"
	"github.com/SSNamahsos/Mihani-Code/internal/mcp"
	"github.com/SSNamahsos/Mihani-Code/internal/mihaniapi"
	"github.com/SSNamahsos/Mihani-Code/internal/repomap"
	"github.com/SSNamahsos/Mihani-Code/internal/rtl"
	"github.com/SSNamahsos/Mihani-Code/internal/secrets"
	"github.com/SSNamahsos/Mihani-Code/internal/session"
	"github.com/SSNamahsos/Mihani-Code/internal/skills"
	"github.com/SSNamahsos/Mihani-Code/internal/tools"
)

type overlayItem struct {
	label  string
	detail string
}

func (m *Model) openOverlay(title string, items []overlayItem) {
	m.overlay = title
	m.overlayItems = items
	m.overlayIndex = 0
	m.overlayQuery = ""
	m.refreshOverlayFilter()
}

func (m *Model) closeOverlay() {
	m.overlay = ""
	m.overlayItems = nil
	m.overlayIndex = 0
	m.overlayQuery = ""
	m.overlayFiltered = nil
	m.resumeRecords = nil
	m.msgMenuIndex = 0
}

func (m *Model) overlaySearchable() bool {
	return strings.HasPrefix(m.overlay, "Models ·") ||
		m.overlay == "Resume conversation" ||
		m.overlay == "Providers"
}

func (m *Model) refreshOverlayFilter() {
	m.overlayFiltered = m.overlayFiltered[:0]
	q := strings.TrimSpace(m.overlayQuery)
	for i, item := range m.overlayItems {
		if q == "" {
			m.overlayFiltered = append(m.overlayFiltered, i)
			continue
		}
		haystack := item.label + " " + item.detail
		if _, ok := fuzzyScore(q, haystack); ok {
			m.overlayFiltered = append(m.overlayFiltered, i)
		}
	}
	if m.overlayIndex >= len(m.overlayFiltered) {
		m.overlayIndex = 0
	}
}

func (m *Model) visibleOverlayIndices() []int {
	if len(m.overlayFiltered) > 0 || strings.TrimSpace(m.overlayQuery) != "" {
		return m.overlayFiltered
	}
	out := make([]int, len(m.overlayItems))
	for i := range m.overlayItems {
		out[i] = i
	}
	return out
}

func (m *Model) realOverlayIndex() (int, bool) {
	vis := m.visibleOverlayIndices()
	if m.overlayIndex < 0 || m.overlayIndex >= len(vis) {
		return -1, false
	}
	return vis[m.overlayIndex], true
}

// overlayItemRows returns the visible item window (start offset) and the
// screen rows the item list occupies, matching overlayView's layout:
// border, pad, title, [search], blank, items..., blank, hint, pad, border.
func (m *Model) overlayGeometry() (boxTop, itemTop, itemRows int) {
	lines := strings.Split(m.overlayView(), "\n")
	top := -1
	for y, l := range lines {
		if strings.TrimSpace(stripANSI(l)) != "" {
			top = y
			break
		}
	}
	if top < 0 {
		return -1, -1, 0
	}
	vis := m.visibleOverlayIndices()
	const visible = 12
	start := 0
	if len(vis) > visible {
		start = maxInt(0, minInt(len(vis)-visible, m.overlayIndex-visible/2))
	}
	headerRows := 4
	if m.overlaySearchable() {
		headerRows = 5
	}
	rows := len(vis) - start
	if rows > visible {
		rows = visible
	}
	return top, top + headerRows, rows
}

// mouseOverlayClick maps a left press onto the open menu: an item row
// selects that item, anything else closes the menu; a press outside the box
// additionally arms a drag selection at that point so the same click can
// start selecting text.
func (m *Model) mouseOverlayClick(x tea.MouseMsg) tea.Cmd {
	boxTop, itemTop, itemRows := m.overlayGeometry()
	if boxTop < 0 {
		m.closeOverlay()
		return nil
	}
	// Box bottom: item rows + blank + hint + pad + border.
	boxBottom := itemTop + itemRows + 3
	inBox := x.Y >= boxTop && x.Y <= boxBottom && x.X < m.width
	if !inBox {
		m.closeOverlay()
		if x.Y >= 1 {
			m.mousePress(x) // arm a possible drag selection now
		}
		return nil
	}
	if x.Y >= itemTop && x.Y < itemTop+itemRows {
		vis := m.visibleOverlayIndices()
		start := 0
		const visible = 12
		if len(vis) > visible {
			start = maxInt(0, minInt(len(vis)-visible, m.overlayIndex-visible/2))
		}
		idx := start + (x.Y - itemTop)
		if idx < len(vis) {
			m.overlayIndex = idx
			return m.selectOverlayItem()
		}
	}
	m.closeOverlay()
	return nil
}

// openMessageMenu shows Revert / Fork / Copy actions for a user message,
// reached by mouse-click on the message box.
func (m *Model) openMessageMenu(blockIdx int) {
	m.msgMenuIndex = blockIdx
	m.openOverlay("Message", []overlayItem{
		{label: "revert", detail: "load this message into the composer to edit and resend"},
		{label: "fork", detail: "branch a new conversation from this point"},
		{label: "copy", detail: "copy this message to the clipboard"},
	})
}

var (
	contextWindowPresets = []struct {
		tokens int
		label  string
		detail string
	}{
		{32_000, "32K", "32,000 tokens · compact / local models"},
		{64_000, "64K", "64,000 tokens · lightweight models"},
		{128_000, "128K", "128,000 tokens · standard models"},
		{200_000, "200K", "200,000 tokens · default"},
		{256_000, "256K", "256,000 tokens · extended context"},
		{400_000, "400K", "400,000 tokens · large context"},
		{500_000, "500K", "500,000 tokens · long-context models"},
		{1_000_000, "1M", "1,000,000 tokens · 1M context window"},
		{2_000_000, "2M", "2,000,000 tokens · 2M context window"},
		{4_000_000, "4M", "4,000,000 tokens · 4M context window"},
	}
	maxOutputPresets = []struct {
		tokens int
		label  string
		detail string
	}{
		{4_096, "4K", "4,096 max output tokens per reply"},
		{8_192, "8K", "8,192 max output tokens per reply"},
		{16_384, "16K", "16,384 max output tokens · default"},
		{32_768, "32K", "32,768 max output tokens · long writes"},
		{65_536, "64K", "65,536 max output tokens · very long writes"},
		{128_000, "128K", "128,000 max output tokens"},
	}
	maxIterPresets = []struct {
		count  int
		label  string
		detail string
	}{
		{20, "20", "20 tool loops per turn"},
		{40, "40", "40 tool loops per turn · default"},
		{60, "60", "60 tool loops per turn"},
		{100, "100", "100 tool loops per turn · long jobs"},
		{200, "200", "200 tool loops per turn · extended refactors"},
	}
)

func (m *Model) openContextWindowMenu() {
	cur := m.cfg.ContextWindow
	if cur <= 0 {
		cur = 200_000
	}
	items := make([]overlayItem, 0, len(contextWindowPresets))
	sel := 0
	for i, p := range contextWindowPresets {
		mark := " "
		if p.tokens == cur {
			mark = "●"
			sel = i
		}
		items = append(items, overlayItem{label: mark + " " + p.label, detail: p.detail})
	}
	m.openOverlay("Context window", items)
	m.overlayIndex = sel
}

func (m *Model) openMaxOutputMenu() {
	cur := m.cfg.MaxTokens
	items := make([]overlayItem, 0, len(maxOutputPresets))
	sel := 0
	for i, p := range maxOutputPresets {
		mark := " "
		if p.tokens == cur {
			mark = "●"
			sel = i
		}
		items = append(items, overlayItem{label: mark + " " + p.label, detail: p.detail})
	}
	m.openOverlay("Max output tokens", items)
	m.overlayIndex = sel
}

func (m *Model) openMaxIterMenu() {
	cur := effectiveIterations(m.cfg)
	items := make([]overlayItem, 0, len(maxIterPresets))
	sel := 0
	for i, p := range maxIterPresets {
		mark := " "
		if p.count == cur {
			mark = "●"
			sel = i
		}
		items = append(items, overlayItem{label: mark + " " + p.label, detail: p.detail})
	}
	m.openOverlay("Max iterations", items)
	m.overlayIndex = sel
}

func (m *Model) updateOverlayKey(key tea.KeyMsg) tea.Cmd {
	vis := m.visibleOverlayIndices()
	switch key.String() {
	case "esc":
		if m.overlayQuery != "" {
			m.overlayQuery = ""
			m.refreshOverlayFilter()
			return nil
		}
		if m.overlay == "Context window" || m.overlay == "Max output tokens" || m.overlay == "Max iterations" {
			m.openOverlay("Settings", m.settingsItems())
			return nil
		}
		m.closeOverlay()
	case "ctrl+c":
		m.closeOverlay()
	case "up", "shift+tab":
		if len(vis) > 0 {
			m.overlayIndex = mod(m.overlayIndex-1, len(vis))
		}
	case "down", "tab":
		if len(vis) > 0 {
			m.overlayIndex = mod(m.overlayIndex+1, len(vis))
		}
	case "enter":
		return m.selectOverlayItem()
	case "backspace":
		if m.overlaySearchable() && len(m.overlayQuery) > 0 {
			r := []rune(m.overlayQuery)
			m.overlayQuery = string(r[:len(r)-1])
			m.refreshOverlayFilter()
		}
	default:
		if m.overlaySearchable() {
			if key.Type == tea.KeyRunes && len(key.Runes) > 0 {
				m.overlayQuery += string(key.Runes)
				m.refreshOverlayFilter()
			} else if key.Type == tea.KeySpace {
				m.overlayQuery += " "
				m.refreshOverlayFilter()
			}
			return nil
		}
		switch key.String() {
		case "k":
			if len(vis) > 0 {
				m.overlayIndex = mod(m.overlayIndex-1, len(vis))
			}
		case "j":
			if len(vis) > 0 {
				m.overlayIndex = mod(m.overlayIndex+1, len(vis))
			}
		}
	}
	return nil
}

// selectOverlayItem applies the action bound to the active overlay.
func (m *Model) selectOverlayItem() tea.Cmd {
	realIdx, hasIdx := m.realOverlayIndex()
	if !hasIdx {
		m.closeOverlay()
		return nil
	}
	switch {
	case m.overlay == "Message":
		m.applyMessageAction(m.msgMenuIndex, realIdx)

	case m.overlay == "Modes":
		if realIdx < len(modes) {
			m.modeIndex = realIdx
			m.notify("mode: " + currentMode(m.modeIndex).name)
		}
		m.closeOverlay()

	case strings.HasPrefix(m.overlay, "Models ·"):
		provider := m.cfg.Providers[m.cfg.CurrentProvider]
		if realIdx < len(provider.Models) {
			m.cfg.SetSelectedModel(m.cfg.CurrentProvider, provider.Models[realIdx])
			_ = m.cfg.Save()
			m.syncAgentCfg()
			session.RememberModel(m.root, m.cfg.CurrentProvider, m.cfg.CurrentModel)
		}
		m.closeOverlay()

	case strings.HasPrefix(m.overlay, "Effort · "):
		levels := agent.EffortLevels(m.cfg.CurrentModel)
		if realIdx < len(levels) {
			value := levels[realIdx]
			if value == "none" {
				value = ""
			}
			m.setEffort(value)
		}
		m.closeOverlay()

	case m.overlay == "Providers":
		names := sortedProviderNames(m.cfg)
		if realIdx < len(names) {
			m.applyProviderSwitch(names[realIdx])
		}
		m.closeOverlay()

	case m.overlay == "Resume conversation":
		if realIdx < len(m.resumeRecords) {
			record := m.resumeRecords[realIdx]
			m.closeOverlay()
			m.blocks = nil
			m.activeAssistant, m.activeTool = -1, -1
			m.tokens = 0
			if ok := m.restore(record); ok {
				m.appendBlock(&block{kind: blockInfo, content: "resumed session " + shortID(record.ID)})
				if record.Mode != "" {
					for i, mode := range modes {
						if mode.name == record.Mode {
							m.modeIndex = i
							break
						}
					}
				}
			} else {
				m.appendBlock(&block{kind: blockError, content: "could not restore session " + record.ID})
			}
			m.relayout()
		} else {
			m.closeOverlay()
		}

	case m.overlay == "Export conversation":
		if realIdx < 3 {
			formats := []string{"markdown", "json", "text"}
			m.applyExport(formats[realIdx])
		}
		m.closeOverlay()

	case m.overlay == "Settings":
		if realIdx < len(m.overlayItems) {
			label := m.overlayItems[realIdx].label
			switch {
			case label == "Mihani Mode (no prompts)":
				m.toggleMihaniMode()
				m.openOverlay("Settings", m.settingsItems())
				return nil
			case label == "Auto confirm":
				m.cfg.AutoConfirm = !m.cfg.AutoConfirm
				_ = m.cfg.Save()
				m.openOverlay("Settings", m.settingsItems())
				return nil
			case label == "Plain UI (ASCII)":
				plainUI = !plainUI
				m.cfg.PlainUI = plainUI
				_ = m.cfg.Save()
				m.relayout()
				m.openOverlay("Settings", m.settingsItems())
				return nil
			case label == "Mihani server":
				m.openServerRegionMenu()
				return nil
			case label == "Mihani account":
				m.closeOverlay()
				if m.cfg.SignedIn() {
					m.appendBlock(&block{kind: blockInfo, content: m.usageReport()})
					return nil
				}
				return m.openLogin()
			case label == "Weekly usage":
				m.closeOverlay()
				m.appendBlock(&block{kind: blockInfo, content: m.usageReport()})
				if m.cfg.SignedIn() {
					return m.refreshUsageCmd()
				}
				return nil
			case label == "Max iterations":
				m.openMaxIterMenu()
				return nil
			case label == "Context window":
				m.openContextWindowMenu()
				return nil
			case label == "Max output tokens":
				m.openMaxOutputMenu()
				return nil
			}
		}
		m.closeOverlay()

	case m.overlay == "Mihani server":
		if realIdx == 0 || realIdx == 1 {
			region := config.RegionIran
			desc := "Iran (iran.mihani-circle.ir)"
			if realIdx == 1 {
				region = config.RegionGlobal
				desc = "Global (mihani-circle.ir)"
			}
			m.cfg.SetMihaniRegion(region)
			_ = m.cfg.Save()
			m.syncAgentCfg()
			m.notify("Mihani server: " + desc)
			m.openOverlay("Settings", m.settingsItems())
			var cmds []tea.Cmd
			if m.cfg.SignedIn() {
				if cmd := m.refreshUsageCmd(); cmd != nil {
					cmds = append(cmds, cmd)
				}
				cmds = append(cmds, m.refreshProvidersSilentCmd([]string{config.BuiltinPrimary}))
			}
			if len(cmds) > 0 {
				return tea.Batch(cmds...)
			}
			return nil
		}
		m.openOverlay("Settings", m.settingsItems())

	case m.overlay == "Context window":
		if realIdx < len(contextWindowPresets) {
			p := contextWindowPresets[realIdx]
			m.cfg.ContextWindow = p.tokens
			_ = m.cfg.Save()
			m.syncAgentCfg()
			m.notify("Context window: " + p.label + " tokens")
		}
		m.openOverlay("Settings", m.settingsItems())

	case m.overlay == "Max output tokens":
		if realIdx < len(maxOutputPresets) {
			p := maxOutputPresets[realIdx]
			m.cfg.MaxTokens = p.tokens
			_ = m.cfg.Save()
			m.syncAgentCfg()
			m.notify("Max output tokens: " + p.label)
		}
		m.openOverlay("Settings", m.settingsItems())

	case m.overlay == "Max iterations":
		if realIdx < len(maxIterPresets) {
			p := maxIterPresets[realIdx]
			m.cfg.MaxIterations = p.count
			_ = m.cfg.Save()
			m.syncAgentCfg()
			m.notify("Max iterations: " + p.label)
		}
		m.openOverlay("Settings", m.settingsItems())

	default:
		m.closeOverlay()
	}
	return nil
}

func (m *Model) overlayView() string {
	// Full width: a narrow centered box clips the detail column mid-word and
	// the terminal paints the cut as broken fragments ("e....", "poin...").
	boxWidth := maxInt(60, m.width-2)
	vis := m.visibleOverlayIndices()
	rows := make([]string, 0, len(vis))
	if len(vis) == 0 {
		msg := "nothing to show"
		if m.overlayQuery != "" {
			msg = fmt.Sprintf("no matches for %q", m.overlayQuery)
		}
		rows = append(rows, lipgloss.NewStyle().Foreground(colDim).Render(msg))
	}
	start := 0
	end := len(vis)
	const visible = 12
	if len(vis) > visible {
		start = maxInt(0, minInt(len(vis)-visible, m.overlayIndex-visible/2))
		end = start + visible
	}
	for i := start; i < end; i++ {
		item := m.overlayItems[vis[i]]
		style := lipgloss.NewStyle().Foreground(colDim)
		prefix := "  "
		if i == m.overlayIndex {
			style = lipgloss.NewStyle().Foreground(colAccent).Bold(true)
			prefix = "› "
		}
		line := prefix + item.label
		if item.detail != "" {
			pad := maxInt(2, 34-lipgloss.Width(item.label))
			detailStyle := lipgloss.NewStyle().Foreground(colFaint)
			if i == m.overlayIndex {
				detailStyle = lipgloss.NewStyle().Foreground(colDim)
			}
			line += strings.Repeat(" ", pad) + detailStyle.Render(truncateWord(item.detail, boxWidth-40))
		}
		rows = append(rows, style.Render(line))
	}
	hintText := "↑↓ navigate · enter select · esc close"
	if m.overlaySearchable() {
		hintText = "type to filter · ↑↓ navigate · enter select · esc clear/close"
	}
	hint := lipgloss.NewStyle().Foreground(colFaint).Render(hintText)
	parts := []string{
		lipgloss.NewStyle().Bold(true).Foreground(colAccent).Render(m.overlay),
	}
	if m.overlaySearchable() {
		var searchLine string
		if m.overlayQuery == "" {
			searchLine = lipgloss.NewStyle().Foreground(colFaint).Render(
				fmt.Sprintf("filter: (type to search %d items)", len(m.overlayItems)))
		} else {
			searchLine = lipgloss.NewStyle().Foreground(colBright).Render("filter: "+m.overlayQuery+"▎") +
				lipgloss.NewStyle().Foreground(colFaint).Render(fmt.Sprintf("  (%d/%d)", len(vis), len(m.overlayItems)))
		}
		parts = append(parts, searchLine)
	}
	parts = append(parts, "", strings.Join(rows, "\n"), "", hint)
	body := lipgloss.JoinVertical(lipgloss.Left, parts...)
	box := lipgloss.NewStyle().
		Border(boxBorder()).
		BorderForeground(colBorder).
		Padding(1, 2).
		Width(boxWidth).
		Render(displayLines(body, 0))
	return lipgloss.Place(m.width, maxInt(1, m.height), lipgloss.Center, lipgloss.Center, box)
}

// command executes a slash command and returns any follow-up command.
func (m *Model) command(s string) tea.Cmd {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return nil
	}
	switch fields[0] {
	case "/help":
		var rows []string
		for _, item := range commands {
			rows = append(rows, fmt.Sprintf("%-11s %s", item.name, item.description))
		}
		keys := "enter send · ctrl+j newline · tab cycle modes · shift+tab Mihani Mode (no prompts) · esc (twice) stop request\n" +
			"ctrl+b toggle sidebar · ctrl+o expand/collapse tool output · ctrl+n new session · ctrl+q quit\n" +
			"ctrl+r cycle reasoning effort · ctrl+up/ctrl+down prompt history · @file / @image.png fuzzy picker\n" +
			"f2 / alt+v (or ctrl+v) paste clipboard image · drag-drop image file · /image <path|clear> manage images\n" +
			"!command run a shell command · #note save project memory to .mihani.md · /diff inspect workspace diff\n" +
			"pasting a multiline block keeps it in the composer as one message (enter sends it whole)\n" +
			"↑↓/pgup/pgdn scroll · drag to select text, release copies it\n" +
			"click a message → revert/fork/copy menu · click elsewhere closes the menu\n" +
			"[ ] pick a message → y copy · f fork · r revert\n" +
			"ctrl+y or /copy copy last reply\n" +
			"ctrl+c cancel request or quit"
		m.appendBlock(&block{kind: blockInfo, content: "Commands\n" + strings.Join(rows, "\n") + "\n\nKeys\n" + keys})

	// Switching provider or model mid-turn would change the credential and
	// model under the running request while its history is being built, so the
	// selection is refused until the turn finishes. /clear and /new drop the
	// transcript the agent is still writing into, so they wait too.
	case "/clear":
		if m.busy {
			m.notify("wait for the current turn to finish")
			return nil
		}
		m.blocks = nil
		m.activeAssistant, m.activeTool, m.activeThinking = -1, -1, -1
		m.toolBlocks = nil
		m.sessionChanges = nil
		m.changeOrder = nil
		m.activeRaw.Reset()
		m.tokens = 0
		m.sessionStats = agent.SessionStats{}
		if m.agent != nil {
			m.agent.Reset()
		}
		m.view.SetContent("")

	case "/new":
		if m.busy {
			m.notify("wait for the current turn to finish")
			return nil
		}
		if m.agent != nil {
			m.agent.Close()
			m.agent.Reset()
		}
		m.blocks = nil
		m.activeAssistant, m.activeTool, m.activeThinking = -1, -1, -1
		m.toolBlocks = nil
		m.sessionChanges = nil
		m.changeOrder = nil
		m.activeRaw.Reset()
		m.tokens = 0
		m.sessionStats = agent.SessionStats{}
		m.sessionID = session.NewID()
		m.appendBlock(&block{kind: blockInfo, content: "started new session " + shortID(m.sessionID)})
		m.relayout()

	case "/resume", "/seasons", "/sessions":
		records, err := session.List()
		if err != nil || len(records) == 0 {
			m.appendBlock(&block{kind: blockInfo, content: "no saved sessions found"})
			return nil
		}
		// Only this folder's conversations, each listed once: empty records and
		// failed retries of the same first prompt are left out. Other folders
		// stay out of the way but are counted so you know they exist.
		here, _ := session.Resumable(m.root)
		var elsewhere []session.Record
		for _, r := range records {
			if !session.SameWorkspace(r.Workspace, m.root) && len(r.History) > 0 {
				elsewhere = append(elsewhere, r)
			}
		}
		if len(here) == 0 {
			m.appendBlock(&block{kind: blockInfo,
				content: fmt.Sprintf("no previous conversations in %s\n(%d session(s) exist in other folders - open those folders to reach them)",
					shortPath(m.root), len(elsewhere))})
			return nil
		}
		items := make([]overlayItem, 0, len(here))
		for _, r := range here {
			title := firstNonEmptyStr(r.Title, "(untitled)")
			when := r.UpdatedAt.Local().Format("Jan 02 15:04")
			items = append(items, overlayItem{
				label:  truncateText(title, 34),
				detail: fmt.Sprintf("%s · %s/%s", when, m.providerDisplay(r.Provider), r.Model),
			})
		}
		m.resumeRecords = here
		m.openOverlay("Resume conversation", items)

	case "/mode":
		if len(fields) > 1 {
			query := strings.ToLower(fields[1])
			for i, candidate := range modes {
				if strings.HasPrefix(candidate.name, query) {
					m.modeIndex = i
					m.appendBlock(&block{kind: blockInfo, content: "switched to " + candidate.name + " mode"})
					return nil
				}
			}
			m.appendBlock(&block{kind: blockError, content: "unknown mode: " + fields[1] + " (build, plan, research, ask)"})
			return nil
		}
		items := make([]overlayItem, 0, len(modes))
		for i, candidate := range modes {
			mark := " "
			if i == m.modeIndex {
				mark = "●"
			}
			items = append(items, overlayItem{
				label:  mark + " " + candidate.name,
				detail: candidate.description,
			})
		}
		m.openOverlay("Modes", items)

	case "/mihani":
		m.toggleMihaniMode()

	case "/login":
		if m.busy {
			m.notify("wait for the current turn to finish")
			return nil
		}
		if m.cfg.SignedIn() {
			a := m.cfg.BuiltinAccount()
			who := "this device"
			if a != nil && a.Email != "" {
				who = a.Email
			}
			m.notify("already signed in as " + who + " — /logout to switch accounts")
			return nil
		}
		if !m.cfg.SignedIn() && m.cfg.CurrentProvider != config.BuiltinPrimary {
			m.cfg.CurrentProvider = config.BuiltinPrimary
		}
		return tea.Batch(m.openLogin(), m.refreshUsageCmd())

	case "/logout":
		if m.busy {
			m.notify("wait for the current turn to finish")
			return nil
		}
		if !m.cfg.SignedIn() {
			m.notify("not signed in")
			return nil
		}
		if err := m.cfg.SignOut(); err != nil {
			m.appendBlock(&block{kind: blockError, content: "could not sign out: " + err.Error()})
			return nil
		}
		m.syncAgentCfg()
		m.quotaKnown = false
		m.quota = mihaniapi.Quota{}
		m.planEmail, m.planName = "", ""
		m.appendBlock(&block{kind: blockInfo, content: "signed out — the stored API key was removed from this machine. Run /login to authorize again."})
		m.relayout()
		return nil

	case "/usage":
		report := m.usageReport()
		m.appendBlock(&block{kind: blockInfo, content: report})
		if m.cfg.SignedIn() {
			return m.refreshUsageCmd()
		}
		return nil

	case "/providers":
		if m.busy {
			m.notify("wait for the current turn to finish before switching provider")
			return nil
		}
		items := make([]overlayItem, 0, len(m.cfg.Providers))
		for _, name := range sortedProviderNames(m.cfg) {
			provider := m.cfg.Providers[name]
			mark := " "
			if name == m.cfg.CurrentProvider {
				mark = "●"
			}
			label := fmt.Sprintf("%d models", len(provider.Models))
			items = append(items, overlayItem{label: mark + " " + provider.Label, detail: label})
		}
		m.openOverlay("Providers", items)

	case "/models":
		if m.busy {
			m.notify("wait for the current turn to finish before switching model")
			return nil
		}
		provider, ok := m.cfg.Providers[m.cfg.CurrentProvider]
		if !ok || len(provider.Models) == 0 {
			m.appendBlock(&block{kind: blockInfo, content: "no models listed for " + m.cfg.CurrentProvider})
			return nil
		}
		items := make([]overlayItem, 0, len(provider.Models))
		for _, model := range provider.Models {
			mark := " "
			if model == m.cfg.CurrentModel {
				mark = "●"
			}
			items = append(items, overlayItem{label: mark + " " + model, detail: ""})
		}
		m.openOverlay("Models · "+provider.Label, items)

	case "/git":
		what := "status"
		if len(fields) > 1 {
			what = fields[1]
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		var out string
		var err error
		if what == "diff" {
			out, err = gitx.Diff(ctx, m.root)
		} else {
			out, err = gitx.Status(ctx, m.root)
		}
		if err != nil {
			m.appendBlock(&block{kind: blockError, content: "git: " + err.Error()})
			return nil
		}
		if out == "" {
			out = "(" + what + " is empty)"
		}
		m.appendBlock(&block{kind: blockInfo, content: truncateText(out, 4000)})

	case "/status":
		mode := currentMode(m.modeIndex)
		m.appendBlock(&block{kind: blockInfo, content: fmt.Sprintf(
			"workspace  %s\nprovider   %s · %s\nmode       %s\nsession    %s\n(/stats for TPS, cache hit %%, and context breakdown)",
			shortPath(m.root), m.cfg.ProviderLabel(), m.cfg.CurrentModel, mode.name, m.sessionID)})

	case "/stats":
		m.appendBlock(&block{kind: blockInfo, content: m.statsReport()})

	case "/session":
		m.saveSession()
		m.appendBlock(&block{kind: blockInfo, content: "session saved as " + m.sessionID})

	case "/mcp":
		servers := mcp.Discover(m.root)
		if len(servers) == 0 {
			m.appendBlock(&block{kind: blockInfo, content: "no MCP servers configured - add .mihani/mcp.json"})
			return nil
		}
		var b strings.Builder
		b.WriteString("MCP servers:\n")
		for _, server := range servers {
			endpoint := server.Command
			if endpoint == "" {
				endpoint = server.URL
			}
			fmt.Fprintf(&b, "  %-14s %s\n", server.Name, endpoint)
		}
		m.appendBlock(&block{kind: blockInfo, content: strings.TrimRight(b.String(), "\n")})

	case "/lsp":
		var statuses []lsp.ServerStatus
		if m.agent != nil {
			statuses = m.agent.LSP().Status()
		} else {
			statuses = lsp.DetectWorkspace(m.root, nil)
		}
		if len(statuses) == 0 {
			m.appendBlock(&block{kind: blockInfo, content: "no supported LSP source languages detected in this workspace"})
			break
		}
		var b strings.Builder
		b.WriteString("Language Servers (LSP)\n")
		for _, st := range statuses {
			state := "not installed"
			if st.Running {
				state = "● running"
			} else if st.Installed {
				state = "○ ready (starts on edit or Mihani_LSP)"
			}
			fmt.Fprintf(&b, "  %-11s %-26s %s (%d files)\n", st.Language, st.Server, state, st.Files)
		}
		m.appendBlock(&block{kind: blockInfo, content: strings.TrimRight(b.String(), "\n")})

	case "/map":
		sub := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), fields[0]))
		out := repomap.Build(m.root, repomap.Options{
			SubPath:  sub,
			MaxChars: 6000,
		})
		if out == "" {
			m.appendBlock(&block{kind: blockInfo, content: "no supported source files found to map"})
		} else {
			m.appendBlock(&block{kind: blockInfo, content: out})
		}

	case "/agents":
		profiles := agents.Discover(m.root)
		var b strings.Builder
		b.WriteString("Subagents (invoked via Mihani_Subagent)\n")
		for _, p := range profiles {
			tag := p.Mode
			if p.Worktree {
				tag += ", worktree"
			}
			if p.Model != "" {
				tag += ", model=" + p.Model
			}
			src := "built-in"
			if p.Source != "built-in" {
				src = "custom"
			}
			fmt.Fprintf(&b, "  %-12s [%s · %s]\n    %s\n", p.Name, tag, src, p.Description)
		}
		b.WriteString("\nAdd custom agents in .mihani/agents/<name>.md (or ~/.mihani/agents/<name>.md).")
		m.appendBlock(&block{kind: blockInfo, content: b.String()})

	case "/worktrees":
		arg := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), fields[0])))
		wts, err := gitx.ListMihaniWorktrees(context.Background(), m.root)
		if err != nil {
			m.appendBlock(&block{kind: blockInfo, content: "worktrees: not inside a git repository"})
			break
		}
		if len(wts) == 0 {
			m.appendBlock(&block{kind: blockInfo, content: "no active Mihani subagent worktrees"})
			break
		}
		if arg == "clean" || arg == "prune" || arg == "rm" {
			removed := 0
			for _, wt := range wts {
				if gitx.RemoveWorktree(context.Background(), m.root, wt) == nil {
					removed++
				}
			}
			m.appendBlock(&block{kind: blockInfo, content: fmt.Sprintf("removed %d subagent worktree(s)", removed)})
			break
		}
		var b strings.Builder
		b.WriteString("Subagent Git Worktrees\n")
		for _, wt := range wts {
			state := "clean"
			if wt.Dirty {
				state = "modified"
			}
			fmt.Fprintf(&b, "  %-32s (%s)  %s\n", wt.Branch, state, wt.Path)
		}
		b.WriteString("\nRun /worktrees clean to remove all subagent worktrees.")
		m.appendBlock(&block{kind: blockInfo, content: b.String()})

	case "/skills":
		found := skills.Discover(m.root)
		if len(found) == 0 {
			m.appendBlock(&block{kind: blockInfo, content: "no skills found - install under .mihani/skills/<name>/SKILL.md, .agents/skills/<name>/SKILL.md, or ~/.agents/skills/<name>/SKILL.md"})
			return nil
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "%d skill(s) installed - the AI loads them automatically when a task matches:\n", len(found))
		for _, s := range found {
			fmt.Fprintf(&sb, "- %s: %s\n  %s\n", s.Name, s.Description, s.Path)
		}
		m.appendBlock(&block{kind: blockInfo, content: strings.TrimRight(sb.String(), "\n")})

	case "/undo":
		result, err := tools.Undo(m.root)
		if err != nil {
			m.appendBlock(&block{kind: blockError, content: "undo: " + err.Error()})
			return nil
		}
		m.appendBlock(&block{kind: blockInfo, content: result})

	case "/compact":
		if m.busy {
			m.notify("wait for the current turn to finish")
			return nil
		}
		if (len(fields) > 1 && strings.EqualFold(fields[1], "fast")) || m.agent == nil || len(m.agent.History()) < 4 {
			m.appendBlock(&block{kind: blockInfo, content: m.agent.CompactNow()})
			m.syncContext()
			return nil
		}
		m.notify("summarizing earlier turns with model…")
		return m.compactSmartCmd()

	case "/diff":
		m.openDiffViewer()

	case "/sidebar":
		m.toggleSidebar()

	case "/expand":
		m.toggleExpandTools()

	case "/todos":
		if i := m.lastTodoIndex(); i >= 0 {
			content := m.blocks[i].content
			if strings.TrimSpace(content) == "" {
				content = "(updating...)"
			}
			m.appendBlock(&block{kind: blockInfo, content: "current todos:\n" + content})
		} else {
			m.appendBlock(&block{kind: blockInfo, content: "no todo list yet — the agent creates one for multi-step work"})
		}

	case "/rtl":
		// Cycle: bidi (default) → shaped → off → bidi. Each mode fits a
		// different terminal's native bidi/shaping support.
		var next string
		switch rtlMode {
		case rtl.ModeBidi:
			next = "shaped"
		case rtl.ModeShaped:
			next = "off"
		default:
			next = "bidi"
		}
		setRTLMode(next)
		m.cfg.RTLDisplay = next
		if err := m.cfg.Save(); err != nil {
			m.notify("could not save setting: " + err.Error())
		}
		switch next {
		case "shaped":
			m.notify("RTL: shaped glyphs + reordering (dumb terminals)")
		case "off":
			m.notify("RTL: off — your terminal handles bidi and shaping")
		default:
			m.notify("RTL: bidi reorder, terminal shapes the letters (Windows Terminal)")
		}
		m.relayout()

	case "/image":
		arg := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), fields[0]))
		switch strings.ToLower(arg) {
		case "":
			if ok, err := m.attachClipboardImage(); ok {
				return tick()
			} else if err != nil {
				m.notify("no image in clipboard — use /image <path>, @file.png, drag-drop, or ctrl+v")
			}
			return tick()
		case "clear", "rm", "reset":
			if len(m.pendingImages) == 0 {
				m.notify("no images attached")
				return tick()
			}
			m.pendingImages = nil
			m.relayout()
			m.notify("cleared attached images")
			return tick()
		default:
			m.attachImagePath(arg)
			return tick()
		}

	case "/paste":
		// Insert a clipboard image (if present) or clipboard text into the
		// composer without sending.
		m.handleSmartPaste(true)
		return tick()

	case "/mouse":
		next := !m.cfg.MouseEnabled()
		m.cfg.UseMouse = &next
		m.setMouseMode(next)
		if err := m.cfg.Save(); err != nil {
			m.appendBlock(&block{kind: blockError, content: "could not save setting: " + err.Error()})
			return nil
		}
		state := "off — select text with the terminal's own drag; home and message menus are keyboard-only"
		if next {
			state = "on — click the home menu or a message, drag to select (release copies)"
		}
		m.appendBlock(&block{kind: blockInfo,
			content: "mouse capture: " + state + "\n" +
				"Saved to config.json. Run /mouse again to toggle it back."})

	case "/copy":
		if cmd := m.copyLastReply(); cmd != nil {
			return cmd
		}

	case "/init":
		// opencode-style project bootstrap: run a build-mode turn that
		// analyzes the repo and writes .mihani.md project instructions.
		if m.busy {
			m.notify("wait for the current turn to finish")
			return nil
		}
		m.modeIndex = 0 // build: /init must be allowed to write the file
		return m.startTurn("Analyze this project and create (or update) the .mihani.md file in the workspace root so future sessions know how to work here. " +
			"Inspect the directory layout, README, manifest/build files, and tests first. The file should contain: " +
			"(1) a short overview of what the project is, (2) build / test / lint commands that actually work here, " +
			"(3) the key directories and their purpose, (4) code style and conventions worth following. " +
			"Keep it under 60 lines. If .mihani.md already exists, use Mihani_Edit_File to improve it instead of rewriting it from scratch.")

	case "/export":
		m.openExportMenu()

	case "/settings":
		m.openOverlay("Settings", m.settingsItems())

	case "/connect":
		m.openConnect()

	case "/effort":
		model := m.cfg.CurrentModel
		levels := agent.EffortLevels(model)
		if len(fields) > 1 {
			value := strings.ToLower(strings.TrimSpace(fields[1]))
			if value == "off" || value == "default" {
				value = "none"
			}
			allowed := false
			for _, l := range levels {
				if l == value {
					allowed = true
				}
			}
			if !allowed {
				m.appendBlock(&block{kind: blockError, content: fmt.Sprintf("%s supports: %s", model, strings.Join(levels, ", "))})
				return nil
			}
			if value == "none" {
				value = ""
			}
			m.setEffort(value)
			return nil
		}
		m.openEffortMenu()

	case "/refresh":
		// The Mihani provider's catalogue is served by the live API, so it is
		// refreshable too — new models appear there long before a release.
		targets := []string{}
		for _, name := range sortedProviderNames(m.cfg) {
			p := m.cfg.Providers[name]
			if p.BaseURL != "" {
				targets = append(targets, name)
			}
		}
		if len(targets) == 0 {
			m.appendBlock(&block{kind: blockInfo, content: "no providers with an endpoint to refresh — add one with /connect"})
			return nil
		}
		m.notify("refreshing model lists…")
		return m.refreshProvidersCmd(targets)

	case "/update":
		if m.updateLatest != nil {
			return m.openUpdateModal()
		}
		m.updateWantsOpen = true
		m.notify("Checking for updates on GitHub…")
		return m.checkUpdateCmd()

	case "/quit", "/exit":
		m.quitting = true
		return tea.Quit

	default:
		// Check custom project/user slash commands (.mihani/commands/<name>.md).
		cmdName := strings.TrimPrefix(strings.ToLower(fields[0]), "/")
		for _, custom := range customcmds.Discover(m.root) {
			if custom.Name == cmdName {
				if m.busy {
					m.notify("wait for the current turn to finish")
					return nil
				}
				rawArgs := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), fields[0]))
				return m.startTurn(custom.Expand(rawArgs))
			}
		}
		m.appendBlock(&block{kind: blockError, content: "unknown command: " + fields[0] + " - try /help"})
	}
	return nil
}

// openEffortMenu shows the reasoning-effort levels the active model actually
// exposes — a non-reasoning model only gets "none", never fake options.
func (m *Model) openEffortMenu() {
	model := m.cfg.CurrentModel
	levels := agent.EffortLevels(model)
	current := m.cfg.CurrentEffort()
	items := make([]overlayItem, 0, len(levels))
	for _, level := range levels {
		mark := " "
		if level == current {
			mark = "●"
		}
		detail := "provider default — no effort parameter sent"
		switch level {
		case "low":
			detail = "fastest, shallowest reasoning"
		case "medium":
			detail = "balanced reasoning"
		case "high":
			detail = "full reasoning effort"
		}
		items = append(items, overlayItem{label: mark + " " + level, detail: detail})
	}
	m.openOverlay("Effort · "+model, items)
}

// openExportMenu offers export formats for the current conversation.
func (m *Model) openExportMenu() {
	m.openOverlay("Export conversation", []overlayItem{
		{label: "Markdown", detail: "human-readable transcript with code fences"},
		{label: "JSON", detail: "machine-readable, full message history"},
		{label: "Plain text", detail: "strip formatting, just the text"},
	})
}

// setEffort stores a per-model effort level for the active provider and
// persists it; "" clears back to the provider default.
func (m *Model) setEffort(level string) {
	if level == "none" {
		level = ""
	}
	p := m.cfg.Providers[m.cfg.CurrentProvider]
	if level == "" {
		if p.Efforts != nil {
			delete(p.Efforts, m.cfg.CurrentModel)
		}
	} else {
		if p.Efforts == nil {
			p.Efforts = map[string]string{}
		}
		p.Efforts[m.cfg.CurrentModel] = level
	}
	m.cfg.Providers[m.cfg.CurrentProvider] = p
	if err := m.cfg.Save(); err != nil {
		m.notify("Could not save: " + err.Error())
		return
	}
	m.syncAgentCfg()
	if level == "" {
		m.notify("effort for " + m.cfg.CurrentModel + ": none (provider default)")
	} else {
		m.notify("effort for " + m.cfg.CurrentModel + ": " + level)
	}
}

// cycleEffort is the ctrl+r quick toggle: advance the active model's effort
// to the next level it exposes (none → low → medium → high → none).
func (m *Model) cycleEffort() {
	model := m.cfg.CurrentModel
	levels := agent.EffortLevels(model)
	if len(levels) < 2 {
		m.notify(model + " does not expose an effort level")
		return
	}
	next := ""
	current := m.cfg.CurrentEffort()
	for i, l := range levels {
		if l == current || (l == "none" && current == "") {
			next = levels[(i+1)%len(levels)]
			break
		}
	}
	m.setEffort(next)
}

// settingsItems builds the /settings overlay. Provider credentials are
// deliberately absent: keys are never displayed anywhere in the UI.
func (m *Model) settingsItems() []overlayItem {
	auto := "off - dangerous tools ask first"
	if m.cfg.AutoConfirm {
		auto = "on - tools run without asking"
	}
	mihani := "off - Shift+Tab or /mihani to arm"
	if m.mihaniMode {
		mihani = "ON - tools run without asking · Shift+Tab disarms"
	}
	account := m.cfg.BuiltinAccount()
	signedIn := m.cfg.SignedIn()
	mihaniAccount := "not signed in - /login to authorize"
	usageLine := "-"
	if signedIn && account == nil {
		// A carried-over key works, but the plan and usage meter need the
		// account from a /login round trip.
		mihaniAccount = "signed in with a stored key - /login to attach your account and usage"
	} else if signedIn {
		mihaniAccount = account.Email + " · " + planLabel(account.Plan) + " plan  (/logout to switch)"
		switch {
		case m.quotaKnown && m.quota.Limit > 0:
			usageLine = fmt.Sprintf("%s / %s tokens this week (%.0f%%)",
				formatCount(m.quota.Used), formatCount(m.quota.Limit), m.quota.Percent())
			if reset := m.quota.Reset(); !reset.IsZero() {
				usageLine += " · refills in " + time.Until(reset).Round(time.Minute).String()
			}
		case m.quotaKnown:
			usageLine = "this plan does not publish a token cap"
		default:
			usageLine = "not fetched yet - run /usage"
		}
	}
	plain := "off - Unicode borders (recommended)"
	if plainUI {
		plain = "on - ASCII borders + spinner (fonts missing those glyphs)"
	}
	serverDesc := "Iran · iran.mihani-circle.ir  (enter to change)"
	if m.cfg.Region() == config.RegionGlobal {
		serverDesc = "Global · mihani-circle.ir  (enter to change)"
	}
	items := []overlayItem{
		{label: "Mihani Mode (no prompts)", detail: mihani + "  (enter toggles)"},
		{label: "Auto confirm", detail: auto + "  (enter toggles)"},
		{label: "Plain UI (ASCII)", detail: plain + "  (enter toggles)"},
		{label: "Mihani server", detail: serverDesc},
		{label: "Mihani account", detail: mihaniAccount},
		{label: "Weekly usage", detail: usageLine},
	}
	items = append(items,
		overlayItem{label: "Max iterations", detail: fmt.Sprintf("%d tool loops per turn  (enter to change)", effectiveIterations(m.cfg))},
		overlayItem{label: "Context window", detail: fmt.Sprintf("%d tokens  (enter to change)", m.cfg.ContextWindow)},
		overlayItem{label: "Max output tokens", detail: fmt.Sprintf("%d  (enter to change)", m.cfg.MaxTokens)},
	)
	return items
}

// openServerRegionMenu lets the user switch between the Iran mirror
// (iran.mihani-circle.ir) and the Global endpoint (mihani-circle.ir).
func (m *Model) openServerRegionMenu() {
	cur := m.cfg.Region()
	iranMark, globalMark := " ", " "
	if cur == config.RegionGlobal {
		globalMark = "●"
	} else {
		iranMark = "●"
	}
	m.openOverlay("Mihani server", []overlayItem{
		{label: iranMark + " Iran (iran.mihani-circle.ir)", detail: "Iran mirror — best inside Iran without VPN"},
		{label: globalMark + " Global (mihani-circle.ir)", detail: "International server — best outside Iran or with VPN"},
	})
}

// openKeyEditor starts the personal-key prompt for a provider.
func (m *Model) openKeyEditor(providerID string) {
	m.closeOverlay()
	m.keyEditOpen = true
	m.keyEditTarget = providerID
	m.connectInput.Reset()
	m.connectInput.SetValue(m.cfg.Providers[providerID].PersonalKey)
	m.connectInput.Placeholder = "paste your key - submit empty to remove"
	m.connectInput.SetWidth(minInt(58, maxInt(20, m.width-20)))
	m.connectInput.Focus()
}

func (m *Model) closeKeyEditor() {
	m.keyEditOpen = false
	m.keyEditTarget = ""
	m.connectInput.Blur()
	m.connectInput.Reset()
}

// updateKeyEditor handles keystrokes inside the personal-key prompt.
func (m *Model) updateKeyEditor(key tea.KeyMsg) tea.Cmd {
	switch key.String() {
	case "esc":
		m.closeKeyEditor()
		return nil
	case "enter":
		value := sanitizeField(m.connectInput.Value())
		label := m.keyEditTarget
		p := m.cfg.Providers[label]
		p.PersonalKey = value
		m.cfg.Providers[label] = p
		if err := m.cfg.Save(); err != nil {
			m.notify("Could not save: " + err.Error())
		} else if value == "" {
			m.notify("Personal key removed")
		} else {
			secrets.Register(value)
			m.notify("Personal key saved for " + p.Label + " - auto-fallback armed")
		}
		m.syncAgentCfg()
		m.closeKeyEditor()
		return nil
	}
	var cmd tea.Cmd
	m.connectInput, cmd = m.connectInput.Update(key)
	return cmd
}

// keyEditorView renders the personal-key entry modal.
func (m *Model) keyEditorView() string {
	boxWidth := minInt(70, maxInt(50, m.width-8))
	p := m.cfg.Providers[m.keyEditTarget]
	body := lipgloss.JoinVertical(lipgloss.Left,
		lipgloss.NewStyle().Bold(true).Foreground(colAccent).Render("Personal API key · "+p.Label),
		lipgloss.NewStyle().Foreground(colFaint).Render(
			"Your own key for this endpoint. When the shared daily credit is\nexhausted, Mihani switches to it automatically. Stored only in\nyour local config file and never displayed again."),
		"",
		lipgloss.NewStyle().
			Border(boxBorder()).
			BorderForeground(colAccent).
			Padding(0, 1).
			Width(boxWidth-8).
			Render(m.connectInput.View()),
		"",
		lipgloss.NewStyle().Foreground(colFaint).Render("enter save · esc cancel"),
	)
	box := lipgloss.NewStyle().
		Border(boxBorderDouble()).
		BorderForeground(colAccent).
		Padding(1, 3).
		Width(boxWidth).
		Render(body)
	return lipgloss.Place(m.width, maxInt(1, m.height), lipgloss.Center, lipgloss.Center, box)
}

// providerDisplay maps a stored provider id to its public-facing name,
// resolving renamed built-ins so endpoint identifiers never surface.
func (m *Model) providerDisplay(id string) string {
	if replacement, ok := config.LegacyProviderID(id); ok {
		id = replacement
	}
	if p, ok := m.cfg.Providers[id]; ok && p.Label != "" {
		return p.Label
	}
	return "Mihani Code"
}

// switchProvider applies a provider selection from the overlay.
func (m *Model) applyProviderSwitch(name string) {
	m.cfg.CurrentProvider = name
	if model := m.cfg.ModelFor(name); model != "" {
		m.cfg.CurrentModel = model
	}
	_ = m.cfg.Save()
	m.syncAgentCfg()
	m.refreshSpend()
	session.RememberModel(m.root, m.cfg.CurrentProvider, m.cfg.CurrentModel)
}

func effectiveIterations(cfg config.Config) int {
	if cfg.MaxIterations > 0 {
		return cfg.MaxIterations
	}
	return 40
}

func sortedProviderNames(cfg config.Config) []string {
	names := make([]string, 0, len(cfg.Providers))
	for name := range cfg.Providers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func truncateText(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}

// truncateWord shortens s to fit n display cells, backing off to the last
// space so words are never cut in half; very long words fall back to a hard
// cut. The ellipsis counts toward the budget.
func truncateWord(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	cut := n - 3
	if cut < 1 {
		cut = n
	}
	if i := strings.LastIndex(string(r[:cut]), " "); i > cut/2 {
		cut = i
	}
	if cut >= n {
		return string(r[:n])
	}
	return string(r[:cut]) + "..."
}

func mod(a, n int) int { return (a%n + n) % n }
