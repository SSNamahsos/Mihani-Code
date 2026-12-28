package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
	"time"

	"github.com/atotto/clipboard"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/SSNamahsos/Mihani-Code/internal/agent"
	customcmds "github.com/SSNamahsos/Mihani-Code/internal/commands"
	"github.com/SSNamahsos/Mihani-Code/internal/config"
	"github.com/SSNamahsos/Mihani-Code/internal/gitx"
	"github.com/SSNamahsos/Mihani-Code/internal/mihaniapi"
	"github.com/SSNamahsos/Mihani-Code/internal/providers"
	"github.com/SSNamahsos/Mihani-Code/internal/secrets"
	"github.com/SSNamahsos/Mihani-Code/internal/session"
	"github.com/SSNamahsos/Mihani-Code/internal/tools"
	"github.com/SSNamahsos/Mihani-Code/internal/update"
	"github.com/SSNamahsos/Mihani-Code/internal/usage"
)

// uiToolCall is the replay-side form of a parsed prompt-tool request.
type uiToolCall struct {
	Name  string
	Input map[string]any
}

var (
	uiTaggedCallRe = regexp.MustCompile(`(?s)<tool_call>\s*(\{.*?\})\s*</tool_call>`)
	uiFencedCallRe = regexp.MustCompile("(?s)```(?:tool_call|json)?\\s*\n(\\{.*?\\})\n```")
)

func uiToolCalls(text string) ([]uiToolCall, error) {
	blocks := func(re *regexp.Regexp) []string {
		out := []string{}
		for _, m := range re.FindAllStringSubmatch(text, -1) {
			if len(m) > 1 {
				out = append(out, m[1])
			}
		}
		return out
	}(uiTaggedCallRe)
	if len(blocks) == 0 {
		blocks = func(re *regexp.Regexp) []string {
			out := []string{}
			for _, m := range re.FindAllStringSubmatch(text, -1) {
				if len(m) > 1 {
					out = append(out, m[1])
				}
			}
			return out
		}(uiFencedCallRe)
	}
	var out []uiToolCall
	for _, b := range blocks {
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if json.Unmarshal([]byte(b), &p) != nil || p.Name == "" {
			continue
		}
		out = append(out, uiToolCall{Name: p.Name, Input: p.Arguments})
	}
	return out, nil
}

func uiStripToolCalls(text string) string {
	text = uiTaggedCallRe.ReplaceAllString(text, "")
	return uiFencedCallRe.ReplaceAllString(text, "")
}

type eventMsg agent.Event
type resultMsg struct{ err error }
type tickMsg time.Time
type modelsMsg struct {
	models []string
	err    error
}

// shellDoneMsg carries the output of a "! command" shell passthrough.
type shellDoneMsg struct{ output string }

// compactDoneMsg carries the result of an asynchronous smart /compact run.
type compactDoneMsg struct{ report string }

type commandItem struct {
	name        string
	description string
}

var commands = []commandItem{
	{name: "/help", description: "Show keyboard shortcuts and commands"},
	{name: "/init", description: "Analyze the project and write .mihani.md instructions"},
	{name: "/clear", description: "Clear the visible conversation"},
	{name: "/new", description: "Start a new session"},
	{name: "/resume", description: "Resume a previous conversation"},
	{name: "/seasons", description: "Switch between conversations in this folder"},
	{name: "/copy", description: "Copy Mihani's last reply to the clipboard"},
	{name: "/effort", description: "Set reasoning effort for the active model (ctrl+r cycles it)"},
	{name: "/mode", description: "Switch between build, plan, research, and ask"},
	{name: "/mihani", description: "Toggle Mihani Mode - tools run without asking (Shift+Tab)"},
	{name: "/login", description: "Sign in to your Mihani account (Plus or higher)"},
	{name: "/logout", description: "Sign out of the Mihani provider"},
	{name: "/usage", description: "Show Mihani plan and API credit"},
	{name: "/providers", description: "Show configured AI providers"},
	{name: "/models", description: "Show models for the active provider"},
	{name: "/refresh", description: "Re-fetch model lists for custom providers"},
	{name: "/connect", description: "Connect a provider and discover its models"},
	{name: "/git", description: "Show git status or diff"},
	{name: "/diff", description: "Open scrollable workspace unified diff viewer"},
	{name: "/sidebar", description: "Toggle the session sidebar (ctrl+b)"},
	{name: "/expand", description: "Expand or collapse tool output cards (ctrl+o)"},
	{name: "/status", description: "Show workspace and session status"},
	{name: "/stats", description: "Show live TPS, cache hit %, TTFT, and context token breakdown"},
	{name: "/session", description: "Show the current session ID"},
	{name: "/mcp", description: "Show configured MCP servers"},
	{name: "/lsp", description: "Show detected language servers and live LSP status"},
	{name: "/map", description: "Show AST/symbol Repo Map for this workspace (or a subfolder)"},
	{name: "/agents", description: "List built-in and custom (.mihani/agents/*.md) subagents"},
	{name: "/worktrees", description: "List or clean isolated subagent Git worktrees (/worktrees clean)"},
	{name: "/skills", description: "List installed skills (auto-loaded by the AI)"},
	{name: "/undo", description: "Restore the latest Mihani file snapshot"},
	{name: "/compact", description: "Compact the conversation history now"},
	{name: "/todos", description: "Show the current todo list"},
	{name: "/rtl", description: "Cycle RTL display mode (bidi / shaped / off)"},
	{name: "/image", description: "Attach an image file or clipboard screenshot (/image <path|clear>)"},
	{name: "/paste", description: "Insert clipboard image or text into the composer without sending"},
	{name: "/mouse", description: "Toggle mouse capture (on = click menus and the home screen)"},
	{name: "/settings", description: "Open Mihani settings"},
	{name: "/update", description: "Check for a newer Mihani Code and install it"},
	{name: "/export", description: "Export conversation as markdown or JSON"},
	{name: "/quit", description: "Exit Mihani Code"},
}

type Model struct {
	cfg     config.Config
	root    string
	version string

	input *Composer
	view  viewport.Model

	agent *agent.Agent

	blocks          []*block
	activeAssistant int             // index of the assistant block receiving stream deltas
	activeTool      int             // index of the running tool block
	activeThinking  int             // index of the live reasoning block
	activeRaw       strings.Builder // raw stream buffer for the active assistant

	focusActive bool // keyboard action cursor over user messages
	focusPos    int  // position within the user-message index list

	stickBottom bool // auto-follow transcript; released when the user scrolls up

	busy   bool
	queued string

	status       string
	activity     string
	spinner      int
	tokens       int
	sessionStats agent.SessionStats
	turnBlockIdx int // len(m.blocks) right after current user block (for clean retry reset)

	width, height int

	cancel  context.CancelFunc
	program *tea.Program
	// out is the terminal the app draws on. Mouse capture has to write its
	// control sequences to the same place (bubbletea keeps its output writer
	// private), so it is held here rather than assumed to be os.Stdout.
	out io.Writer

	pendingApproval chan bool
	approvalTool    string
	approvalDetail  string
	approvalPreview string
	approvalPattern string
	approveAll      bool

	pendingAsk  chan string
	askQuestion string
	askOptions  []string
	askIndex    int
	askCustom   bool

	overlay         string
	overlayItems    []overlayItem
	overlayIndex    int
	overlayQuery    string
	overlayFiltered []int
	resumeRecords   []session.Record
	msgMenuIndex    int // transcript index of the user message opened from the action menu

	// Parallel tool block lookup (ToolCallID -> block index).
	toolBlocks map[string]int

	// Session file modifications tracked for sidebar stats and /diff.
	sessionChanges map[string]tools.FileChange
	changeOrder    []string

	// Collapsible right sidebar (ctrl+b / /sidebar).
	sidebarOpen        bool
	sidebarUserToggled bool
	lspReadyCount      int
	lspCheckedAt       time.Time

	// Full-screen scrollable /diff viewer.
	diffOpen bool
	diffVp   viewport.Model

	// Pending image attachments queued for the next prompt.
	pendingImages     []agent.ImageAttachment
	pendingImageSeq   int
	lastImageAbsorbAt time.Time

	// Live fuzzy @file autocomplete picker state.
	atFiles        []string
	atFilesAt      time.Time
	atIndex        int
	atDismissed    bool
	atDismissRow   int
	atDismissStart int

	// Update check / self-update state. The check is a plain HTTPS call to
	// GitHub (no model, zero tokens); the modal shows the changelog + source.
	updateLatest    *update.Release
	updateCheckErr  string
	updateChangelog string
	updateWantsOpen bool
	updateOpen      bool
	updateBusy      bool
	updateNote      string
	updateDismissed bool
	updateCancel    context.CancelFunc
	updateVp        viewport.Model

	connectOpen   bool
	connecting    bool
	connectField  int
	connectInput  *Composer
	connectFields [3]string
	connectName   string
	connectURL    string
	connectError  string

	// Mihani site sign-in (the built-in provider). The account + key live in
	// cfg; these fields are the modal's transient state and the cached usage.
	loginOpen        bool
	loggingIn        bool
	loginMode        int // loginModeBrowser | loginModePassword
	loginField       int
	loginInput       *Composer
	loginFields      [2]string
	loginError       string
	loginBrowserNote string
	browserAuth      *mihaniapi.BrowserAuthServer
	planEmail        string
	planName         string
	credit            mihaniapi.Credit
	creditKnown       bool

	keyEditOpen   bool
	keyEditTarget string

	sessionID    string
	modeIndex    int
	mihaniMode   bool   // Shift+Tab no-interruptions mode: dangerous tools run without asking
	branch       string // git branch shown in the status bar / welcome (refreshed per turn)
	commandIndex int
	quitting     bool

	// Prompt history (ctrl+up / ctrl+down walks submitted prompts).
	promptHistory    []string
	promptHistoryPos int // -1 = editing a fresh prompt
	promptDraft      string

	spend         float64 // rolling 24h shared-key spend for the current provider
	personalSpend float64 // rolling 24h personal-key spend
	keyKind       string  // "" / usage.Embedded shared, usage.Personal when failed over
	toast         string  // transient notification shown in the status bar
	toastUntil    time.Time
	toastTTL      time.Duration // test hook; zero means defaultToastTTL

	escArmed   bool // double-press confirmation for interrupting a request
	escArmedAt time.Time

	// Paste burst tracking: terminals without bracketed paste deliver a
	// clipboard as a raw stream of key events, where every newline arrives
	// as an Enter key. A burst of runes immediately before an Enter on a
	// multiline composer is treated as a literal newline, not a submit.
	lastKeyAt    time.Time
	burstStart   time.Time // first rune of the current burst (rate window)
	burstRunes   int
	lastSubmitAt time.Time // set when a submit happened while a burst was active

	lastGoodView string // last successfully rendered frame (panic fallback)

	reconnectFailures int // consecutive provider failures since the last live progress (reset when the AI keeps working)
	lastRetries       int // retries the previous turn needed; shown in its error block

	selOn     bool // mouse-drag selection in progress
	selDrag   bool // drag actually moved (else it's a click)
	selA      selPos
	selH      selPos
	homeHits  []homeHit
	homeHover string
	homePress string

	blockLines []int // rendered row count per transcript block (for hit-testing)
	blockGap   []int // blank rows before each block
	scrollDrag bool
	// renderedLines is the latest styled transcript (full content, pre-scroll)
	// kept so selection highlight and copy work in content coordinates.
	renderedLines []string
}

const defaultToastTTL = 2500 * time.Millisecond

func (m *Model) notify(msg string) {
	m.toast = msg
	m.toastUntil = time.Now().Add(m.toastTTLor())
}

func (m *Model) toastTTLor() time.Duration {
	if m.toastTTL > 0 {
		return m.toastTTL
	}
	return defaultToastTTL
}

// New builds the TUI model. resumeID optionally restores a specific session;
// otherwise the most recent session for this workspace is restored. An empty
// initialPrompt leaves the composer untouched.
func New(cfg config.Config, version, resumeID, initialPrompt string) (Model, error) {
	plainUI = cfg.PlainUI
	setRTLMode(cfg.RTLMode())
	root, err := os.Getwd()
	if err != nil {
		return Model{}, err
	}
	ta := newComposer()
	ta.Placeholder = "Ask Mihani to inspect, build, fix, or explain..."
	ta.Focus()
	ta.SetHeight(1)

	connectInput := newComposer()
	connectInput.SetHeight(1)

	loginInput := newComposer()
	loginInput.SetHeight(1)

	// Clean any duplicated upstream/display model aliases cached in config.
	if p, ok := cfg.Providers[config.BuiltinPrimary]; ok && len(p.Models) > 0 {
		cleaned := providers.CleanModelList(p.BaseURL, p.Models)
		if len(cleaned) != len(p.Models) {
			p.Models = cleaned
			cfg.Providers[config.BuiltinPrimary] = p
			_ = cfg.Save()
		}
	}
	m := Model{
		cfg:             cfg,
		root:            root,
		version:         version,
		input:           ta,
		view:            viewport.New(0, 10),
		connectInput:    connectInput,
		loginInput:      loginInput,
		out:             os.Stdout,
		agent:           &agent.Agent{Cfg: cfg, Root: root},
		activeAssistant: -1,
		activeTool:      -1,
		activeThinking:  -1,
		stickBottom:     true,
		status:          "ready",
		sessionID:       session.NewID(),
		modeIndex:       0,
		mihaniMode:      cfg.MihaniMode,
	}
	m.agent.MaxIterations = cfg.MaxIterations
	m.refreshUsage()
	m.refreshSpend()
	m.refreshBranch()
	// Local endpoints (ollama & co.) must list what is actually installed;
	// stored lists for them go stale, so re-pull on startup.
	m.refreshLocalProviderModels()

	// Every launch is a brand-new season (home page). Past conversations in
	// this folder are reachable via /seasons - never auto-restored.
	resumed := false
	if resumeID != "" {
		if record, e := session.Load(resumeID); e == nil && session.SameWorkspace(record.Workspace, root) {
			resumed = m.restore(record)
		}
	}
	if resumed {
		m.appendBlock(&block{kind: blockInfo, content: "resumed previous season " + shortID(m.sessionID)})
	}
	// User keys are secrets too: scrub them from every tool result as well.
	for _, p := range cfg.Providers {
		if p.PersonalKey != "" {
			secrets.Register(p.PersonalKey)
		}
		if p.Account != nil && p.Account.Session != "" {
			secrets.Register(p.Account.Session)
		}
	}
	if initialPrompt != "" {
		m.input.SetValue(initialPrompt)
		m.input.Focus()
	}
	return m, nil
}

func (m *Model) restore(record session.Record) bool {
	if !session.SameWorkspace(record.Workspace, m.root) || len(record.History) == 0 {
		return false
	}
	// Pick the conversation back up on the model it was using.
	if m.cfg.UseModel(record.Provider, record.Model) {
		m.syncAgentCfg()
	}
	m.sessionID = firstNonEmptyStr(record.ID, m.sessionID)
	m.agent.Restore(record.History)
	m.syncContext()
	replayTranscript(m, record.History)
	return true
}

// syncContext pulls the context count from the agent into the status row. A
// resume, revert or fork rewrites the history outside any request, so no usage
// event is on its way to update the meter by itself.
func (m *Model) syncContext() { m.tokens = m.agent.Tokens() }

func replayTranscript(m *Model, history []map[string]any) {
	for _, msg := range history {
		role := fmt.Sprint(msg["role"])
		if role == "tool" {
			m.replayToolResult(msg)
			continue
		}
		if role == "user" {
			m.replayUser(msg)
			continue
		}
		if role == "assistant" {
			m.replayAssistant(msg)
		}
	}
}

func (m *Model) replayUser(msg map[string]any) {
	content := msg["content"]
	switch c := content.(type) {
	case string:
		// Prompt-based tool results are fed back as a user message containing
		// <tool_result> blocks to a chat-only endpoint - render those as tool
		// cards, never as user prose.
		if strings.Contains(c, "<tool_result") {
			m.replayPromptToolResults(c)
			return
		}
		if strings.TrimSpace(c) != "" {
			m.blocks = append(m.blocks, &block{kind: blockUser, content: c})
		}
	case []map[string]any:
		text, imgCount, isToolRes := agent.ExtractUserParts(c)
		if isToolRes {
			m.replayAnthropicToolResults(c)
			return
		}
		m.replayMultimodalUser(text, imgCount)
	case []any:
		maps := mapsOf(c)
		text, imgCount, isToolRes := agent.ExtractUserParts(maps)
		if isToolRes {
			m.replayAnthropicToolResults(maps)
			return
		}
		m.replayMultimodalUser(text, imgCount)
	}
}

func (m *Model) replayMultimodalUser(text string, imgCount int) {
	if strings.TrimSpace(text) == "" && imgCount == 0 {
		return
	}
	var atts []string
	for i := 0; i < imgCount; i++ {
		atts = append(atts, fmt.Sprintf("image-%d", i+1))
	}
	m.blocks = append(m.blocks, &block{kind: blockUser, content: text, attachments: atts})
}

func mapsOf(items []any) []map[string]any {
	var out []map[string]any
	for _, item := range items {
		if mm, ok := item.(map[string]any); ok {
			out = append(out, mm)
		}
	}
	return out
}

// replayAnthropicToolResults turns tool_result content blocks into tool cards.
func (m *Model) replayAnthropicToolResults(parts []map[string]any) {
	for _, part := range parts {
		if fmt.Sprint(part["type"]) != "tool_result" {
			continue
		}
		m.appendToolDoneCard(fmt.Sprint(part["tool_use_id"]), "", fmt.Sprint(part["content"]))
	}
}

func (m *Model) replayPromptToolResults(text string) {
	for _, res := range promptToolResultBlocks(text) {
		m.appendToolDoneCard(res.id, res.name, res.output)
	}
}

type promptResult struct{ id, name, output, status string }

func promptToolResultBlocks(text string) []promptResult {
	var out []promptResult
	re := regexp.MustCompile(`(?s)<tool_result name="([^"]*)" id="([^"]*)" status="([^"]*)"[^>]*>\s*(.*?)\s*</tool_result>`)
	for _, match := range re.FindAllStringSubmatch(text, -1) {
		out = append(out, promptResult{name: match[1], id: match[2], status: match[3], output: match[4]})
	}
	return out
}

// replayToolResult handles "\"role\": \"tool\"" entries (OpenAI native).
func (m *Model) replayToolResult(msg map[string]any) {
	m.appendToolDoneCard(fmt.Sprint(msg["tool_call_id"]), "", fmt.Sprint(msg["content"]))
}

// appendToolDoneCard adds a settled tool card; a best-effort name is derived
// from the stored content when the id does not carry one. todo_write results
// are recognized by shape so resumed sessions rebuild the live list card.
func (m *Model) appendToolDoneCard(id, rawName, output string) {
	name := tools.Normalize(rawName)
	if name == "" {
		name = id
	}
	if name != tools.ToolTodoWrite && strings.HasPrefix(output, "OK: ") &&
		(strings.Contains(output, "\n\u2713") || strings.Contains(output, "\n\u25cb") || strings.Contains(output, "\n\u25d0")) {
		name = tools.ToolTodoWrite
	}
	b := &block{kind: blockTool, label: name, status: statusDone, finalized: true}
	if name == tools.ToolTodoWrite {
		b.kind = blockTodo
		b.detail = firstLine(output)
		if strings.HasPrefix(output, "OK: ") {
			output = strings.TrimPrefix(output, "OK: ")
		}
	}
	if strings.HasPrefix(output, "ERROR") || strings.Contains(output, "declined") {
		b.status = statusError
	}
	b.content = truncatePreview(output)
	m.blocks = append(m.blocks, b)
}

func (m *Model) replayAssistant(msg map[string]any) {
	m.replayOpenAIToolCalls(msg)
	switch content := msg["content"].(type) {
	case string:
		if strings.TrimSpace(content) != "" {
			// Prompt-based replies embed <tool_call> blocks inline.
			calls, _ := uiToolCalls(content)
			clean := uiStripToolCalls(content)
			if strings.TrimSpace(clean) != "" {
				m.blocks = append(m.blocks, &block{kind: blockAssistant, content: clean, finalized: true})
			}
			for _, call := range calls {
				b := &block{
					kind:      blockTool,
					label:     tools.Normalize(call.Name),
					detail:    summarizeInput(call.Name, call.Input),
					status:    statusDone,
					finalized: true,
				}
				if b.label == tools.ToolTodoWrite {
					b.kind = blockTodo
				}
				m.blocks = append(m.blocks, b)
			}
		}
	case []map[string]any:
		m.replayAnthropicAssistant(content)
	case []any:
		m.replayAnthropicAssistant(mapsOf(content))
	}
}

func (m *Model) replayAnthropicAssistant(parts []map[string]any) {
	var texts []string
	for _, part := range parts {
		switch fmt.Sprint(part["type"]) {
		case "text":
			texts = append(texts, fmt.Sprint(part["text"]))
		case "tool_use":
			name := tools.Normalize(fmt.Sprint(part["name"]))
			input := map[string]any{}
			if raw, ok := part["input"].(map[string]any); ok {
				input = raw
			}
			b := &block{
				kind:      blockTool,
				label:     name,
				detail:    summarizeInput(name, input),
				status:    statusDone,
				finalized: true,
			}
			if name == tools.ToolTodoWrite {
				b.kind = blockTodo
			}
			m.blocks = append(m.blocks, b)
		}
	}
	if joined := strings.TrimSpace(strings.Join(texts, "\n\n")); joined != "" {
		m.blocks = append(m.blocks, &block{kind: blockAssistant, content: joined, finalized: true})
	}
}

// replayOpenAIToolCalls turns an assistant message containing native
// tool_calls into tool cards (used when content carries tool_calls directly).
func (m *Model) replayOpenAIToolCalls(msg map[string]any) {
	raw, ok := msg["tool_calls"]
	if !ok {
		return
	}
	for _, entry := range mapsOfToList(raw) {
		fn, _ := entry["function"].(map[string]any)
		name := tools.Normalize(fmt.Sprint(fn["name"]))
		input := map[string]any{}
		if args, ok := fn["arguments"].(string); ok {
			_ = json.Unmarshal([]byte(args), &input)
		}
		b := &block{
			kind:      blockTool,
			label:     name,
			detail:    summarizeInput(name, input),
			status:    statusDone,
			finalized: true,
		}
		if name == tools.ToolTodoWrite {
			b.kind = blockTodo
		}
		m.blocks = append(m.blocks, b)
	}
}

func mapsOfToList(raw any) []map[string]any {
	var out []map[string]any
	switch items := raw.(type) {
	case []map[string]any:
		out = items
	case []any:
		out = mapsOf(items)
	}
	return out
}

func firstNonEmptyStr(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// Run starts the interactive TUI. Mouse capture is OFF by default so the
// terminal's own text selection always works (it is disabled while capture
// is active). Opt in with "use_mouse": true in config.json or /mouse in-app
// to get click action menus + in-app drag selection instead.
func Run(cfg config.Config, version, resumeID, initialPrompt string) error {
	mouseDebugProbe(version, cfg.MouseEnabled(), cfg.UseMouse != nil)
	m, err := New(cfg, version, resumeID, initialPrompt)
	if err != nil {
		return err
	}
	opts := []tea.ProgramOption{tea.WithAltScreen()}
	if cfg.MouseEnabled() {
		opts = append(opts, tea.WithMouseCellMotion())
	}
	p := tea.NewProgram(&m, opts...)
	m.program = p
	_, runErr := p.Run()
	m.agent.Close()
	return runErr
}

func (m *Model) Init() tea.Cmd {
	// The update check, API credit fetch, and live account model refresh are
	// independent background requests so startup stays instant.
	cmds := []tea.Cmd{m.checkUpdateCmd(), m.refreshUsageCmd()}
	if m.cfg.SignedIn() {
		cmds = append(cmds, m.refreshProvidersSilentCmd([]string{config.BuiltinPrimary}))
	}
	return tea.Batch(cmds...)
}

func tick() tea.Cmd {
	return tea.Tick(120*time.Millisecond, func(t time.Time) tea.Msg { return tickMsg(t) })
}

// Update guards the whole update cycle: a panic in any handler would kill
// the program and leave the terminal in a broken mouse-tracking state (the
// reported "terminal crash"). Instead the panic is logged and the app keeps
// running; the stack lands in %TEMP%\mihani-panic.log for diagnosis.
func (m *Model) Update(msg tea.Msg) (next tea.Model, cmd tea.Cmd) {
	defer func() {
		if r := recover(); r != nil {
			logPanic(r)
			m.notify("internal error caught — app kept running (log: mihani-panic.log in TEMP)")
			next, cmd = m, nil
		}
	}()
	return m.update(msg)
}

// logPanic appends a panic's value and stack to mihani-panic.log in the temp
// directory so field crashes stay diagnosable after the panic guard keeps
// the app alive.
func logPanic(r any) {
	f, err := os.OpenFile(filepath.Join(os.TempDir(), "mihani-panic.log"),
		os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s panic: %v\n%s\n", time.Now().Format("2006-01-02 15:04:05"), r, debug.Stack())
}

// safeCmd wraps a tea.Cmd so a panic inside it becomes a normal message
// instead of killing the process. bubbletea runs commands on their own
// goroutines and its own recover path shuts the program down, so a panic in
// a background command (a provider call, a discovery request, a download) was
// an instant CLI crash. This keeps the terminal alive and reports the problem.
func safeCmd(cmd tea.Cmd) tea.Cmd {
	if cmd == nil {
		return nil
	}
	return func() (msg tea.Msg) {
		defer func() {
			if r := recover(); r != nil {
				logPanic(r)
				msg = errMsg{err: fmt.Errorf("background task failed: %v", r)}
			}
		}()
		return cmd()
	}
}

// errMsg surfaces a background failure in the transcript.
type errMsg struct{ err error }

func (m *Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch x := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = x.Width, x.Height
		m.input.SetWidth(maxInt(20, x.Width-6))
		m.relayout()
		return m, nil

	case tea.KeyMsg:
		if next, cmd, handled := m.handleKey(x); handled {
			return next, cmd
		}

	case tea.MouseMsg:
		mouseDebugLog(x, m)
		if m.connectOpen || m.loginOpen || m.keyEditOpen || m.updateOpen || m.diffOpen || m.pendingApproval != nil || m.pendingAsk != nil {
			// Modals own the screen: drop the mouse rather than breaking out
			// of the switch, which hands the message to the composer below.
			return m, nil
		}
		if m.overlay != "" {
			// An open menu must not swallow the mouse: clicking an item row
			// selects it, clicking anywhere else closes the menu — and a click
			// outside the box immediately arms a drag selection. Previously all
			// mouse input was dropped while a menu was open, so after one
			// click on a message the user could not select any text until
			// pressing esc on the keyboard.
			if x.Button == tea.MouseButtonLeft && x.Action == tea.MouseActionPress {
				return m, m.mouseOverlayClick(x)
			}
			return m, nil
		}
		switch {
		case x.Action == tea.MouseActionPress && x.Button == tea.MouseButtonWheelUp:
			m.scrollUp(3)
			m.extendSelection(-3)
		case x.Action == tea.MouseActionPress && x.Button == tea.MouseButtonWheelDown:
			m.scrollDown(3)
			m.extendSelection(3)
		case x.Button == tea.MouseButtonRight && x.Action == tea.MouseActionPress:
			m.copyBlockAt(x.Y)
		case x.Button == tea.MouseButtonLeft && x.Action == tea.MouseActionPress:
			m.mousePress(x)
		case x.Button == tea.MouseButtonLeft && x.Action == tea.MouseActionRelease:
			if cmd := m.mouseRelease(x); cmd != nil {
				return m, cmd
			}
		case x.Action == tea.MouseActionMotion:
			if x.Button == tea.MouseButtonLeft {
				m.mouseMove(x)
				break
			}
			m.hoverHome(x)
		}
		return m, nil

	case eventMsg:
		m.handle(agent.Event(x))

	case tickMsg:
		if !m.toastUntil.IsZero() && !time.Now().Before(m.toastUntil) {
			m.toast = ""
			m.toastUntil = time.Time{}
		}
		if m.busy || m.pendingApproval != nil || m.loginOpen || m.toast != "" {
			m.spinner++
			m.invalidateAnimated()
			m.refreshView()
			return m, tick()
		}

	case modelsMsg:
		return m, m.finishConnect(x)

	case loginDoneMsg:
		return m, m.finishLogin(x)

	case browserCallbackMsg:
		return m, m.handleBrowserCallback(x)

	case usageDoneMsg:
		return m, m.finishUsage(x)

	case refreshMsg:
		return m, m.finishRefresh(x)

	case updateCheckMsg:
		if x.err == nil && x.release != nil {
			m.updateLatest = x.release
			m.updateCheckErr = ""
		} else {
			if x.err != nil {
				m.updateCheckErr = x.err.Error()
			} else {
				m.updateCheckErr = "no release found"
			}
			// A failed check must never be a dead end: the startup check is
			// silent on purpose, but if the user explicitly asked for /update,
			// tell them how to get the release by hand.
			if m.updateWantsOpen {
				m.notify("Update check failed - " + update.ManualInstallHint())
			}
		}
		if m.updateWantsOpen {
			m.updateWantsOpen = false
			return m, m.openUpdateModal()
		}
		if x.err == nil && x.release != nil && update.Newer(x.release.Tag, m.version) && !m.updateDismissed {
			m.notify(fmt.Sprintf("Mihani Code %s is available — type /update", x.release.Tag))
		}
		return m, nil

	case updateChangelogMsg:
		if m.updateOpen && x.text != "" {
			m.updateChangelog = x.text
			m.updateVp.SetContent(m.updateChangelogText())
			m.refreshView()
		}
		return m, nil

	case updateApplyMsg:
		m.updateBusy = false
		if m.updateCancel != nil {
			m.updateCancel()
			m.updateCancel = nil
		}
		if x.err != nil {
			m.updateNote = "Update failed: " + x.err.Error() + "\n\nTry again, press o to open the release page, or run the installer."
			m.refreshView()
			return m, nil
		}
		m.updateNote = x.note
		m.updateDismissed = true // installed; stop the banner for this session
		m.refreshView()
		if x.willRestart {
			// Show the "closing and reopening" note briefly, then quit so the
			// detached helper can swap the binary and relaunch the new version.
			return m, func() tea.Msg {
				time.Sleep(1500 * time.Millisecond)
				return tea.Quit
			}
		}
		return m, nil

	case shellDoneMsg:
		if strings.HasPrefix(x.output, "ERROR") {
			m.appendBlock(&block{kind: blockError, content: firstLine(x.output)})
		} else if strings.TrimSpace(x.output) == "" {
			m.appendBlock(&block{kind: blockInfo, content: "(no output)"})
		} else {
			m.appendBlock(&block{kind: blockInfo, content: truncateText(x.output, 4000)})
		}
		m.status = "ready"
		m.relayout()
		return m, nil

	case compactDoneMsg:
		m.appendBlock(&block{kind: blockInfo, content: x.report})
		m.syncContext()
		m.relayout()
		return m, nil

	case errMsg:
		// A background command panicked; the app is still alive and the user
		// gets a readable note instead of a vanished terminal.
		m.appendBlock(&block{kind: blockError, content: "background task error: " + x.err.Error()})
		m.status = "ready"
		m.relayout()
		return m, nil

	case resultMsg:
		cmd := m.finishTurn(x)
		return m, cmd
	}

	prevAtH := m.atPickerHeight()
	prevCmdH := m.paletteHeight()
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	if m.absorbComposerImagePath() {
		return m, tick()
	}
	if m.atDismissed {
		// Clear dismissal once the cursor leaves the dismissed @ token.
		if _, start, ok := m.activeAtToken(); !ok || start != m.atDismissStart || m.input.row != m.atDismissRow {
			m.atDismissed = false
		}
	}
	m.resizeComposer()
	if m.atPickerHeight() != prevAtH || m.paletteHeight() != prevCmdH {
		m.relayout()
	}
	return m, cmd
}

// handleKey processes global key bindings; ok reports whether the key was consumed.
func (m *Model) handleKey(x tea.KeyMsg) (tea.Model, tea.Cmd, bool) {
	key := x.String()

	// Bracketed paste: the whole pasted block arrives as ONE KeyMsg
	// (newlines included). Insert it verbatim and never let it submit —
	// this is how long pastes land in a single message. In the special
	// modal states (connect/key editor/ask/approval) fall through so the
	// focused input keeps its own behavior.
	if x.Paste && len(x.Runes) > 0 &&
		m.overlay == "" && !m.connectOpen && !m.keyEditOpen && !m.updateOpen &&
		m.pendingApproval == nil && m.pendingAsk == nil && !m.focusActive {
		// Drop stray control characters: the classic Windows console
		// delivers a paste with a leading NUL, which would otherwise travel
		// to the model inside the prompt.
		pasted := strings.TrimRight(stripControls(string(x.Runes), false), "\n")
		if pasted == "" {
			return m, nil, true
		}
		if imgPath, ok := parseImageFilePath(pasted, m.root); ok {
			m.attachImagePath(imgPath)
			m.lastImageAbsorbAt = time.Now()
			return m, tick(), true
		}
		m.input.InsertString(pasted)
		if m.absorbComposerImagePath() {
			return m, tick(), true
		}
		m.resizeComposer()
		if lines := strings.Count(pasted, "\n") + 1; lines > 1 {
			m.notify(fmt.Sprintf("pasted %d lines — enter sends the whole thing", lines))
		}
		return m, nil, true
	}

	// Track the rune burst for the raw-paste Enter guard (below). The counter
	// is a RATE measure, not a running total: it resets whenever the burst
	// window lapses. Without that reset, 40+ characters typed continuously
	// accumulated and Enter started inserting newlines instead of sending —
	// the guard has to see paste SPEED, never a lifetime character count.
	if x.Type == tea.KeyRunes {
		now := time.Now()
		if m.burstStart.IsZero() || now.Sub(m.burstStart) > pasteBurstWindow {
			m.burstStart = now
			m.burstRunes = 0
		}
		m.burstRunes += len(x.Runes)
		m.lastKeyAt = now
	}

	// Swallow a stray trailing space emitted right after drag-and-drop
	// auto-absorbed a dropped image file path on Windows Terminal.
	if x.Type == tea.KeySpace && m.input.Value() == "" &&
		!m.lastImageAbsorbAt.IsZero() && time.Since(m.lastImageAbsorbAt) < 250*time.Millisecond {
		return m, nil, true
	}

	// If the composer only contains stray spaces/tabs and the user types '/',
	// clear the invisible whitespace first so the slash command palette opens
	// immediately instead of requiring Backspace holds.
	if key == "/" && m.input.Value() != "" && strings.TrimSpace(m.input.Value()) == "" {
		m.input.Reset()
	}

	switch {
	case key == "ctrl+c":
		if m.selOn && m.selDrag {
			m.copyArmedSelection()
			return m, tick(), true
		}
		if m.connectOpen {
			m.closeConnect()
			return m, nil, true
		}
		if m.loginOpen {
			m.closeLogin()
			return m, nil, true
		}
		if m.keyEditOpen {
			m.closeKeyEditor()
			return m, nil, true
		}
		if m.updateOpen {
			m.closeUpdate()
			return m, nil, true
		}
		if m.diffOpen {
			m.closeDiffViewer()
			return m, nil, true
		}
		if m.overlay != "" {
			m.closeOverlay()
			return m, nil, true
		}
		if m.pendingApproval != nil {
			m.answerApproval(false)
			m.interrupt()
			return m, nil, true
		}
		if m.busy {
			m.interrupt()
			return m, nil, true
		}
		m.quitting = true
		m.saveSession()
		return m, tea.Quit, true

	case m.connectOpen:
		return m, m.updateConnectKey(x), true

	case m.loginOpen:
		return m, m.updateLoginKey(x), true

	case m.keyEditOpen:
		return m, m.updateKeyEditor(x), true

	case m.updateOpen:
		return m, m.updateKey(x), true

	case m.diffOpen:
		return m, m.updateDiffKey(x), true

	case m.overlay != "":
		return m, m.updateOverlayKey(x), true

	case m.pendingApproval != nil:
		switch key {
		case "y", "Y", "enter":
			m.answerApproval(true)
		case "a", "A":
			m.approveAll = true
			m.answerApproval(true)
		case "p", "P":
			if m.approvalPattern != "" {
				m.cfg.AddAllowPattern(m.approvalPattern)
				_ = m.cfg.Save()
				m.notify("Saved allow rule: " + m.approvalPattern)
			}
			m.answerApproval(true)
		case "n", "N", "esc":
			m.answerApproval(false)
		}
		return m, nil, true

	case m.pendingAsk != nil:
		if cmd, _ := m.updateAskKey(x); cmd != nil {
			return m, cmd, true
		}
		return m, nil, true

	case m.focusActive:
		switch key {
		case "esc", "enter", "q":
			m.clearFocus()
		case "[", "k":
			m.moveFocus(-1)
		case "]", "j":
			m.moveFocus(1)
		case "y", "Y":
			if idx, ok := m.focusedBlockIndex(); ok {
				if err := clipboard.WriteAll(m.blocks[idx].content); err != nil {
					m.notify("Clipboard unavailable: " + err.Error())
				} else {
					m.notify("Message copied to clipboard")
				}
			}
		case "r", "R":
			m.revertToComposer()
		case "f", "F":
			m.forkFromMessage()
		}
		return m, tick(), true

	case key == "esc":
		if m.selOn {
			m.clearSelection()
			return m, nil, true
		}
		if m.busy {
			// Double-press to confirm: first Esc arms, second Esc terminates.
			if m.escArmed && time.Since(m.escArmedAt) < 1500*time.Millisecond {
				m.interrupt()
				m.escArmed = false
				m.notify("Request stopped")
			} else {
				m.escArmed = true
				m.escArmedAt = time.Now()
				m.notify("press esc again to terminate")
			}
			return m, tick(), true
		}
		m.escArmed = false
		if m.showAtPicker() {
			if _, start, ok := m.activeAtToken(); ok {
				m.atDismissed = true
				m.atDismissRow = m.input.row
				m.atDismissStart = start
				m.atIndex = 0
				m.relayout()
			}
			return m, nil, true
		}
		if m.showCommands() {
			m.input.Reset()
			m.commandIndex = 0
		} else if m.input.Value() != "" {
			m.input.Reset()
		} else if len(m.pendingImages) > 0 {
			m.pendingImages = nil
			m.relayout()
			m.notify("cleared attached images")
			return m, tick(), true
		}
		return m, nil, true

	case key == "pgup":
		m.scrollUp(m.view.Height / 2)
		return m, nil, true
	case key == "pgdown":
		m.scrollDown(m.view.Height / 2)
		return m, nil, true

	// With mouse capture off, terminals deliver the physical wheel as plain
	// up/down keypresses. In a single-line composer those keys are free, so
	// they scroll the transcript; a grown (multiline) composer keeps them for
	// cursor movement instead.
	case key == "up", key == "down":
		if m.showAtPicker() {
			items := m.filteredAtFiles()
			if len(items) > 0 {
				if key == "down" {
					m.atIndex = (m.atIndex + 1) % len(items)
				} else {
					m.atIndex = (m.atIndex - 1 + len(items)) % len(items)
				}
			}
			return m, nil, true
		}
		if m.showCommands() {
			// Palette navigation: never let the arrows fall through to the
			// textinput, they would be swallowed as no-ops.
			items := m.filteredCommands()
			if len(items) > 0 {
				if key == "down" {
					m.commandIndex = (m.commandIndex + 1) % len(items)
				} else {
					m.commandIndex = (m.commandIndex - 1 + len(items)) % len(items)
				}
			}
			return m, nil, true
		}
		if m.input.Height() > 1 {
			return m, nil, false // multiline cursor keys
		}
		if key == "up" {
			m.scrollUp(3)
		} else {
			m.scrollDown(3)
		}
		return m, nil, true

	case key == "ctrl+n":
		if m.busy {
			return m, nil, true
		}
		return m, m.activateHome("new"), true

	case key == "ctrl+q":
		if m.busy {
			return m, nil, true
		}
		return m, m.activateHome("quit"), true

	case key == "ctrl+shift+c":
		if m.selOn && m.selDrag {
			m.copyArmedSelection()
		} else if cmd := m.copyLastReply(); cmd != nil {
			return m, cmd, true
		}
		return m, tick(), true

	case key == "ctrl+y":
		if cmd := m.copyLastReply(); cmd != nil {
			return m, cmd, true
		}
		return m, nil, true

	case key == "ctrl+r":
		// Quick reasoning-effort cycle for the active model (none → low →
		// medium → high → none); applies from the next request onward.
		m.cycleEffort()
		return m, nil, true

	case key == "ctrl+b":
		m.toggleSidebar()
		return m, tick(), true

	case key == "ctrl+o":
		m.toggleExpandTools()
		return m, tick(), true

	case key == "ctrl+v", key == "alt+v", key == "alt+V", key == "alt+ر", key == "f2":
		m.handleSmartPaste(false)
		return m, tick(), true

	case key == "backspace":
		if m.input.Value() == "" && len(m.pendingImages) > 0 {
			removed := m.pendingImages[len(m.pendingImages)-1]
			m.pendingImages = m.pendingImages[:len(m.pendingImages)-1]
			m.relayout()
			m.notify("removed " + removed.Name)
			return m, tick(), true
		}
		return m, nil, false

	case key == "ctrl+up":
		m.historyPrev()
		return m, nil, true
	case key == "ctrl+down":
		m.historyNext()
		return m, nil, true

	case key == "ctrl+j", key == "alt+enter", key == "shift+enter":
		m.input.InsertString("\n")
		m.resizeComposer()
		return m, nil, true

	case key == "[", key == "]":
		if !m.showCommands() && strings.TrimSpace(m.input.Value()) == "" {
			m.startFocus()
			return m, tick(), true
		}
		return m, nil, false

	case m.showAtPicker() && (key == "tab" || key == "enter"):
		items := m.filteredAtFiles()
		if len(items) > 0 {
			if m.atIndex >= len(items) {
				m.atIndex = 0
			}
			m.applyAtSelection(items[m.atIndex])
			m.relayout()
			return m, nil, true
		}

	case m.showCommands():
		items := m.filteredCommands()
		switch key {
		case "tab":
			if len(items) > 0 {
				m.commandIndex = (m.commandIndex + 1) % len(items)
			}
			return m, nil, true
		case "shift+tab":
			if len(items) > 0 {
				m.commandIndex = (m.commandIndex - 1 + len(items)) % len(items)
			}
			return m, nil, true
		case "enter":
			if len(items) > 0 {
				// A fully-typed command runs on the first Enter — waiting for
				// a second one to "confirm" the insert was a usability trap
				// (every command looked like it ignored the keypress). Only a
				// partial/ambiguous prefix falls back to inserting the
				// highlighted match so the user can finish it.
				if m.commandIndex >= len(items) {
					// Typing narrowed the list under a stale highlight.
					m.commandIndex = 0
				}
				typed := strings.TrimSpace(m.input.Value())
				exact := -1
				for i, it := range items {
					if it.name == typed {
						exact = i
						break
					}
				}
				if exact >= 0 {
					// It is an exact command: run it now.
					m.input.Reset()
					m.commandIndex = 0
					return m, m.submit(items[exact].name), true
				}
				m.input.SetValue(items[m.commandIndex].name + " ")
				m.commandIndex = 0
			}
			return m, nil, true
		}

	case key == "tab":
		m.modeIndex = (m.modeIndex + 1) % len(modes)
		m.notify("mode: " + currentMode(m.modeIndex).name + " · " + m.cfg.ProviderLabel())
		return m, nil, true
	case key == "shift+tab":
		// Mihani Mode: the no-interruptions toggle (Shift+Tab, like the
		// auto-accept habit in other agents). Tools run without permission
		// prompts; the header pill turns red while it is armed.
		m.toggleMihaniMode()
		return m, nil, true

	case key == "enter":
		value := strings.TrimSpace(m.input.Value())
		if value == "" && len(m.pendingImages) == 0 {
			return m, nil, true
		}
		// Raw (non-bracketed) paste guard: a fast burst of pasted runes that
		// ends in a newline is still paste, not a deliberate submit — keep
		// the newline in the text.
		if m.pasteBurstEnter() {
			m.input.InsertString("\n")
			m.resizeComposer()
			// Count the newline into the burst so blank lines inside a
			// pasted block keep the guard alive (previously only runes
			// refreshed the burst clock, so an empty line mid-paste
			// submitted whatever had accumulated so far).
			m.burstRunes++
			m.lastKeyAt = time.Now()
			if m.burstStart.IsZero() || m.lastKeyAt.Sub(m.burstStart) > pasteBurstWindow {
				m.burstStart = m.lastKeyAt
			}
			return m, nil, true
		}
		if m.busy {
			if !isSlashCommand(value) {
				m.queued = value
				m.input.Reset()
				m.status = "queued"
				return m, nil, true
			}
			return m, nil, true
		}
		if m.pasteBurstActive() {
			m.lastSubmitAt = time.Now()
		}
		m.input.Reset()
		// A raw (non-bracketed) paste on the classic Windows console can
		// carry a leading NUL into the textarea; never let it reach the
		// model inside the prompt.
		return m, m.submit(stripControls(value, false)), true
	}
	return m, nil, false
}

// pasteBurstWindow is how long input events keep counting toward one raw
// paste burst.
const pasteBurstWindow = 300 * time.Millisecond

// pasteBurstActive reports whether input is currently streaming in at
// machine speed (i.e. a raw paste is in progress).
func (m *Model) pasteBurstActive() bool {
	return time.Since(m.lastKeyAt) < pasteBurstWindow && m.burstRunes >= 8
}

// pasteBurstEnter reports whether this Enter is part of a pasted block
// arriving as raw keystrokes (terminals without bracketed paste, notably the
// classic Windows console, type a paste in as real keys — Enters included).
// Cases:
//  1. the composer is already multiline and a rune burst just flowed in:
//     the paste is mid-stream, keep the newline;
//  2. the FIRST line of such a paste: the composer is still single-line,
//     but a machine-speed burst just poured in and its Enter must join the
//     text instead of submitting it. Deliberate typing never comes close to
//     that rate (~130+ chars per second);
//  3. a short line right after a burst-active submit: we are riding the
//     same paste, so its Enter joins the text too.
func (m *Model) pasteBurstEnter() bool {
	if time.Since(m.lastKeyAt) >= pasteBurstWindow {
		return false
	}
	lines := strings.Count(m.input.Value(), "\n") + 1
	if lines > 1 && m.burstRunes >= 8 {
		return true
	}
	if m.burstRunes >= 40 {
		return true
	}
	if m.burstRunes >= 10 &&
		!m.lastSubmitAt.IsZero() &&
		time.Since(m.lastSubmitAt) < pasteBurstWindow {
		return true
	}
	return false
}

// setMihaniMode flips the runtime state and keeps config + agent in sync.
// Persistence and the toast live in toggleMihaniMode.
func (m *Model) setMihaniMode(on bool) {
	m.mihaniMode = on
	m.cfg.MihaniMode = on
	m.syncAgentCfg()
}

// syncAgentCfg hands the current config to the agent. It is a no-op while a
// turn is running: startTurn already gave the agent a private snapshot for
// that turn, and writing the field from the UI goroutine while the agent
// goroutine reads it is a data race (Go aborts on concurrent map access, which
// is one of the ways the CLI used to crash). The next turn picks up the new
// config on its own.
func (m *Model) syncAgentCfg() {
	if m.agent == nil || m.busy {
		return
	}
	m.agent.Cfg = m.cfg
	m.agent.MaxIterations = m.cfg.MaxIterations
}

// toggleMihaniMode flips the no-interruptions mode, persists the choice, and
// raises a toast explaining what just changed.
func (m *Model) toggleMihaniMode() {
	m.setMihaniMode(!m.mihaniMode)
	_ = m.cfg.Save()
	if m.mihaniMode {
		m.notify("⚡ Mihani Mode ON — tools run without asking (Shift+Tab to turn off)")
	} else {
		m.notify("Mihani Mode off — dangerous tools ask first")
	}
}

// mihaniModeActive reports whether tool calls should skip the permission
// prompt this turn: Shift+Tab Mihani Mode or the legacy auto-confirm flag.
func (m *Model) mihaniModeActive() bool {
	return m.mihaniMode || m.cfg.AutoConfirm
}

func (m *Model) interrupt() {
	if m.cancel != nil {
		m.cancel()
	}
	if m.pendingApproval != nil {
		m.answerApproval(false)
	}
	if m.pendingAsk != nil {
		m.clearAsk()
	}
	m.status = "cancelling..."
}

// answerApproval replies to a pending permission request exactly once.
func (m *Model) answerApproval(ok bool) {
	if ch := m.pendingApproval; ch != nil {
		select {
		case ch <- ok:
		default:
		}
	}
	m.pendingApproval = nil
	m.approvalPreview = ""
	if m.busy {
		m.status = "working"
	} else {
		m.status = "ready"
	}
}

// refreshBranch updates the cached git branch shown in the status bar. It is
// cheap enough to run once per turn; never on every render.
func (m *Model) refreshBranch() {
	if m.root == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if b, err := gitx.Branch(ctx, m.root); err == nil {
		m.branch = b
	}
}

// keyKindOf attributes usage to the right bucket. The Mihani provider runs on
// the user's own account plan, so it is personal by definition; so is every
// provider the user added with their own credentials.
func (m *Model) keyKindOf() string {
	return usage.Personal
}

// refreshSpend re-reads the rolling 24h totals for the active provider (used
// only by user-added providers; the Mihani credit comes from the site).
func (m *Model) refreshSpend() {
	m.spend = usage.WindowSumFor(m.cfg.CurrentProvider, "")
	m.personalSpend = usage.WindowSumFor(m.cfg.CurrentProvider, usage.Personal)
}

// budgetBlock returns a user-facing message when the turn cannot start, or ""
// when it can. Two gates exist now:
//
//   - the Mihani provider needs a signed-in account with an API-enabled plan;
//   - a user-added provider needs whatever credential its setup requires.
//
// There is no local USD cap any more: plan usage is metered by the site.
func (m *Model) budgetBlock() string {
	if !m.cfg.IsBuiltinProvider(m.cfg.CurrentProvider) {
		return ""
	}
	if !m.cfg.SignedIn() {
		return "The Mihani provider needs a signed-in account.\nRun /login to authorize this CLI with your Mihani site account (Plus or higher includes API access)."
	}
	// Plan gating only applies when the plan is actually known. A key carried
	// over from an older release (or added by hand) has no account attached,
	// and blocking on an assumed "free" would be wrong — the API itself is the
	// authority, and a plan-less key gets a clear 401/403 if it cannot work.
	if a := m.cfg.BuiltinAccount(); a != nil && a.Plan != "" && !config.PlanAllowsAPI(a.Plan) {
		return fmt.Sprintf("Your Mihani plan is %s, which does not include API access.\nUpgrade to Plus or higher at %s, then run /login again.",
			planLabel(a.Plan), mihaniapi.LoginPage)
	}
	return ""
}

// embeddedSpend is kept for the helpers that still report local usage.
func (m *Model) embeddedSpend() float64 {
	return usage.WindowSumFor(m.cfg.CurrentProvider, usage.Embedded)
}

// pickKeyKind resolves the credential variant for this turn. The Mihani
// provider always runs on the signed-in user's own key.
func (m *Model) pickKeyKind() string {
	m.keyKind = usage.Personal
	return usage.Personal
}

// effectiveCfg clones the config with the personal key promoted to APIKey so
// every request this turn authenticates as the user.
func (m *Model) effectiveCfg(kind string) config.Config {
	if kind != usage.Personal {
		return m.cfg
	}
	eff := m.cfg
	eff.Providers = make(map[string]config.Provider, len(m.cfg.Providers))
	for k, v := range m.cfg.Providers {
		eff.Providers[k] = v
	}
	p := eff.Providers[m.cfg.CurrentProvider]
	p.APIKey = p.PersonalKey
	eff.Providers[m.cfg.CurrentProvider] = p
	return eff
}

// scrollUp pins the transcript to its position: new output will no longer
// auto-follow until the user scrolls back to the bottom.
func (m *Model) scrollUp(n int) {
	m.view.LineUp(n)
	m.stickBottom = false
}

func (m *Model) scrollDown(n int) {
	m.view.LineDown(n)
	if m.view.AtBottom() {
		m.stickBottom = true
	}
}

// copyLastReply puts the most recent assistant message on the clipboard and
// raises a confirmation toast. Returns a tea.Cmd so the toast renders.
func (m *Model) copyLastReply() tea.Cmd {
	for i := len(m.blocks) - 1; i >= 0; i-- {
		b := m.blocks[i]
		if b.kind != blockAssistant || strings.TrimSpace(b.content) == "" {
			continue
		}
		if err := clipboard.WriteAll(b.content); err != nil {
			m.notify("Clipboard unavailable: " + err.Error())
			return tick()
		}
		lines := strings.Count(strings.TrimSpace(b.content), "\n") + 1
		m.notify(fmt.Sprintf("Copied last reply (%d lines) to clipboard", lines))
		return tick()
	}
	m.notify("No reply to copy yet")
	return tick()
}

// applyExport writes the current conversation to ~/.mihani/export.* in the
// selected format (markdown, json, text).
func (m *Model) applyExport(format string) {
	home, err := os.UserHomeDir()
	if err != nil {
		m.notify("Export failed: cannot find home dir")
		return
	}
	dir := filepath.Join(home, ".mihani")
	if err := os.MkdirAll(dir, 0700); err != nil {
		m.notify("Export failed: " + err.Error())
		return
	}

	var content string
	switch format {
	case "markdown":
		content = m.exportMarkdown()
	case "json":
		content = m.exportJSON()
	default:
		content = m.exportText()
	}

	ext := map[string]string{"markdown": ".md", "json": ".json", "text": ".txt"}[format]
	path := filepath.Join(dir, "export."+strings.TrimPrefix(ext, ".")+"-"+time.Now().Format("20060102-150405")+ext)
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		m.notify("Export failed: " + err.Error())
		return
	}
	m.notify("Exported to " + path)
}

func (m *Model) exportMarkdown() string {
	var b strings.Builder
	b.WriteString("# Mihani Code Export\n\n")
	for _, blk := range m.blocks {
		switch blk.kind {
		case blockUser:
			b.WriteString("## User\n\n" + blk.content + "\n\n")
		case blockAssistant:
			b.WriteString("## Assistant\n\n" + blk.content + "\n\n")
		case blockTool:
			b.WriteString("```\n[tool: " + blk.label + "]\n```\n\n")
		case blockInfo:
			b.WriteString("> " + blk.content + "\n\n")
		case blockError:
			b.WriteString("> [!ERROR] " + blk.content + "\n\n")
		}
	}
	return b.String()
}

func (m *Model) exportJSON() string {
	type msg struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	msgs := []msg{}
	for _, blk := range m.blocks {
		switch blk.kind {
		case blockUser:
			msgs = append(msgs, msg{Role: "user", Content: blk.content})
		case blockAssistant:
			msgs = append(msgs, msg{Role: "assistant", Content: blk.content})
		case blockTool:
			msgs = append(msgs, msg{Role: "tool", Content: blk.label})
		}
	}
	data, _ := json.MarshalIndent(msgs, "", "  ")
	return string(data)
}

func (m *Model) exportText() string {
	var b strings.Builder
	for _, blk := range m.blocks {
		switch blk.kind {
		case blockUser:
			b.WriteString("USER: " + blk.content + "\n\n")
		case blockAssistant:
			b.WriteString("AI: " + blk.content + "\n\n")
		case blockTool:
			b.WriteString("[tool: " + blk.label + "]\n")
		}
	}
	return b.String()
}

// userMsgIndexes lists transcript positions of user messages, oldest first.
func (m *Model) userMsgIndexes() []int {
	var out []int
	for i, b := range m.blocks {
		if b.kind == blockUser {
			out = append(out, i)
		}
	}
	return out
}

func (m *Model) startFocus() {
	idx := m.userMsgIndexes()
	if len(idx) == 0 {
		m.notify("No messages to inspect yet")
		return
	}
	m.setFocus(idx[len(idx)-1])
}

func (m *Model) setFocus(blockIdx int) {
	m.clearFocusFlags()
	m.focusActive = true
	m.focusPos = blockIdx
	m.blocks[blockIdx].focused = true
	m.blocks[blockIdx].invalidate()
	m.refreshView()
}

func (m *Model) clearFocusFlags() {
	for _, b := range m.blocks {
		if b.focused {
			b.focused = false
			b.invalidate()
		}
	}
}

func (m *Model) clearFocus() {
	m.clearFocusFlags()
	m.focusActive = false
	m.focusPos = 0
	m.refreshView()
}

func (m *Model) moveFocus(delta int) {
	users := m.userMsgIndexes()
	if len(users) == 0 {
		return
	}
	pos := 0
	for i, bi := range users {
		if bi == m.focusPos {
			pos = i
			break
		}
	}
	next := pos + delta
	if next < 0 {
		next = 0
	}
	if next >= len(users) {
		next = len(users) - 1
	}
	m.setFocus(users[next])
}

func (m *Model) focusedBlockIndex() (int, bool) {
	if !m.focusActive || m.focusPos >= len(m.blocks) || !m.blocks[m.focusPos].focused {
		return 0, false
	}
	return m.focusPos, true
}

// applyMessageAction executes Revert/Fork/Copy from the message menu.
// action: 0 = revert, 1 = fork, 2 = copy.
func (m *Model) applyMessageAction(blockIdx, action int) {
	m.closeOverlay()
	m.clearFocus()
	if blockIdx < 0 || blockIdx >= len(m.blocks) || m.blocks[blockIdx].kind != blockUser {
		return
	}
	text := m.blocks[blockIdx].content
	switch action {
	case 0, 1: // revert/fork mutate history: not safe mid-turn
		if m.busy {
			m.notify("wait for the current turn to finish")
			return
		}
		if action == 0 {
			m.doRevert(blockIdx)
		} else {
			m.doFork(blockIdx)
		}
	case 2: // copy
		if err := clipboard.WriteAll(text); err != nil {
			m.notify("Clipboard unavailable: " + err.Error())
		} else {
			m.notify("Message copied to clipboard")
		}
	}
	m.relayout()
	m.refreshView()
}

// revertToComposer loads the focused prompt back into the editor for a resend.
func (m *Model) revertToComposer() {
	idx, ok := m.focusedBlockIndex()
	if !ok {
		return
	}
	m.applyMessageAction(idx, 0)
}

// doRevert deletes the message (and everything after it: the response,
// later turns) from the transcript and from the agent's conversation
// history, then preloads the message text into the composer so the user
// can edit and resend it as a fresh first message.
func (m *Model) doRevert(idx int) {
	text := m.blocks[idx].content

	ordinal := 0 // which user message (1-based) this block represents
	for i := 0; i <= idx && i < len(m.blocks); i++ {
		if m.blocks[i].kind == blockUser {
			ordinal++
		}
	}
	seen := 0
	cut := len(m.agent.History())
	for h, msg := range m.agent.History() {
		if fmt.Sprint(msg["role"]) != "user" {
			continue
		}
		if _, isText := msg["content"].(string); !isText {
			continue // tool_result batches are not real prompts
		}
		seen++
		if seen == ordinal {
			cut = h
			break
		}
	}
	if cut <= len(m.agent.History()) {
		m.agent.Restore(m.agent.History()[:cut])
	}
	m.syncContext()

	m.blocks = append([]*block{}, m.blocks[:idx]...)
	m.activeAssistant, m.activeTool, m.activeThinking = -1, -1, -1
	m.activeRaw.Reset()
	m.stickBottom = true

	m.input.Reset()
	m.input.SetValue(text)
	m.resizeComposer()
	m.saveSession()
	m.relayout()
	m.notify("Reverted - message removed, edit and press enter to resend")
}

// forkFromMessage rewinds the conversation to just before the focused prompt:
// later transcript and history are dropped, and the text returns to the
// composer so an alternate path can be taken.
func (m *Model) forkFromMessage() {
	idx, ok := m.focusedBlockIndex()
	m.clearFocus()
	if !ok {
		return
	}
	m.doFork(idx)
}

func (m *Model) doFork(idx int) {
	text := m.blocks[idx].content

	ordinal := 0 // which user message (1-based) this block represents
	for i := 0; i <= idx && i < len(m.blocks); i++ {
		if m.blocks[i].kind == blockUser {
			ordinal++
		}
	}
	seen := 0
	cut := len(m.agent.History())
	for h, msg := range m.agent.History() {
		if fmt.Sprint(msg["role"]) != "user" {
			continue
		}
		if _, isText := msg["content"].(string); !isText {
			continue // tool_result batches are not real prompts
		}
		seen++
		if seen == ordinal {
			cut = h
			break
		}
	}

	history := m.agent.History()
	if cut <= len(history) {
		m.agent.Restore(history[:cut])
	}
	m.syncContext()
	m.blocks = append([]*block{}, m.blocks[:idx]...)
	m.activeAssistant, m.activeTool, m.activeThinking = -1, -1, -1
	m.activeRaw.Reset()
	m.stickBottom = true

	m.input.Reset()
	m.input.SetValue(text)
	m.resizeComposer()
	m.saveSession()
	m.relayout()
	m.notify("Forked - earlier context kept, edit and resend")
}

func (m *Model) submit(s string) tea.Cmd {
	switch {
	case strings.HasPrefix(s, "!"):
		return m.runShellPassthrough(strings.TrimSpace(strings.TrimPrefix(s, "!")))
	case strings.HasPrefix(s, "#"):
		m.appendProjectMemory(strings.TrimSpace(strings.TrimPrefix(s, "#")))
		return nil
	}
	if isSlashCommand(s) {
		before := len(m.blocks)
		cmd := m.command(s)
		// Most commands only append an info block. Without a relayout the
		// viewport keeps its old (empty) content, so /help typed on a fresh
		// session left the screen blank until something else redrew it.
		m.relayout()
		if len(m.blocks) == before+1 && m.blocks[before].kind == blockInfo {
			m.showBlockTop(before)
		}
		return cmd
	}
	return m.startTurn(s)
}

// runShellPassthrough executes a "! command" line directly in the workspace —
// the user ran it on purpose, so no permission modal — and appends the output.
func (m *Model) runShellPassthrough(command string) tea.Cmd {
	if command == "" {
		m.notify("usage: ! <command>  e.g. ! git status")
		return nil
	}
	if m.busy {
		m.notify("wait for the current turn to finish")
		return nil
	}
	m.appendBlock(&block{kind: blockInfo, content: "! " + command})
	m.status = "running shell"
	m.refreshView()
	root := m.root
	return safeCmd(func() tea.Msg {
		out := (tools.Runner{Root: root}).Run(context.Background(), tools.ToolBash, map[string]any{"command": command})
		return shellDoneMsg{output: out}
	})
}

// appendProjectMemory handles "# note": the note lands in .mihani.md so every
// future session (and the current agent) reads it as project instructions.
func (m *Model) appendProjectMemory(note string) {
	if note == "" {
		m.notify("usage: # <note> — saved to .mihani.md")
		return
	}
	path := filepath.Join(m.root, ".mihani.md")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		m.notify("could not write .mihani.md: " + err.Error())
		return
	}
	defer f.Close()
	if _, err := f.WriteString(note + "\n"); err != nil {
		m.notify("could not write .mihani.md: " + err.Error())
		return
	}
	m.notify("saved to .mihani.md — future sessions will read it")
}

var mentionRe = regexp.MustCompile(`@([A-Za-z0-9_\-./\\]+)`)

// expandMentions inlines workspace files referenced with @path into the prompt
// before it reaches the model. Unknown paths (or an @handle that never names a
// real file) are left untouched; size caps keep a stray mention from blowing
// up the context, and contents pass through the secret redactor.
func expandMentions(prompt, root string) string {
	if !strings.Contains(prompt, "@") {
		return prompt
	}
	const perFile = 16 * 1024
	const totalCap = 64 * 1024
	total := 0
	return mentionRe.ReplaceAllStringFunc(prompt, func(match string) string {
		path := strings.TrimPrefix(match, "@")
		if total >= totalCap || agent.IsImagePath(path) {
			return match
		}
		var full string
		if filepath.IsAbs(path) {
			full = filepath.Clean(path)
		} else {
			full = filepath.Join(root, path)
		}
		info, err := os.Stat(full)
		if err != nil || !info.Mode().IsRegular() || info.Size() > perFile {
			return match
		}
		data, err := os.ReadFile(full)
		if err != nil {
			return match
		}
		content := secrets.Redact(string(data))
		total += len(content)
		return match + "\n<file path=\"" + path + "\">\n" + content + "\n</file>\n"
	})
}

// historyPrev / historyNext walk previously submitted prompts.
func (m *Model) historyPrev() {
	if len(m.promptHistory) == 0 {
		return
	}
	if m.promptHistoryPos == -1 {
		m.promptHistoryPos = len(m.promptHistory)
		m.promptDraft = m.input.Value()
	}
	if m.promptHistoryPos > 0 {
		m.promptHistoryPos--
		m.input.SetValue(m.promptHistory[m.promptHistoryPos])
		m.resizeComposer()
	}
}

func (m *Model) historyNext() {
	if m.promptHistoryPos == -1 {
		return
	}
	if m.promptHistoryPos < len(m.promptHistory)-1 {
		m.promptHistoryPos++
		m.input.SetValue(m.promptHistory[m.promptHistoryPos])
	} else {
		m.promptHistoryPos = -1
		m.input.SetValue(m.promptDraft)
	}
	m.resizeComposer()
}

// recordPrompt stores a submitted prompt for ctrl+up/ctrl+down recall.
func (m *Model) recordPrompt(prompt string) {
	if n := len(m.promptHistory); n > 0 && m.promptHistory[n-1] == prompt {
		return
	}
	m.promptHistory = append(m.promptHistory, prompt)
	if len(m.promptHistory) > 200 {
		m.promptHistory = m.promptHistory[1:]
	}
	m.promptHistoryPos = -1
}

func (m *Model) startTurn(prompt string) tea.Cmd {
	kind := m.pickKeyKind()
	if blocked := m.budgetBlock(); blocked != "" {
		m.appendBlock(&block{kind: blockError, content: blocked})
		m.refreshView()
		return nil
	}
	// If the user typed or pasted a bare local image path and hit Enter,
	// attach it automatically so drag-drop works even without bracketed paste.
	if imgPath, ok := parseImageFilePath(prompt, m.root); ok {
		m.attachImagePath(imgPath)
		return tick()
	}
	images, imgWarnings := extractImageMentions(prompt, m.root, m.pendingImages)
	prompt, images, inlineWarnings := extractInlineImagePaths(prompt, m.root, images)
	imgWarnings = append(imgWarnings, inlineWarnings...)
	m.pendingImages = nil
	for _, w := range imgWarnings {
		m.notify(w)
	}
	if strings.TrimSpace(prompt) == "" && len(images) > 0 {
		prompt = "Analyze the attached image(s)."
	}
	if strings.TrimSpace(prompt) == "" && len(images) == 0 {
		return nil
	}
	attLabels := make([]string, 0, len(images))
	for _, img := range images {
		attLabels = append(attLabels, img.DisplayLabel())
	}
	m.recordPrompt(prompt)
	m.closeActiveAssistant()
	m.blocks = append(m.blocks, &block{kind: blockUser, content: prompt, attachments: attLabels})
	m.turnBlockIdx = len(m.blocks)
	m.stickBottom = true
	m.busy = true
	m.approveAll = false
	m.status = "working"
	m.activity = "thinking"
	m.relayout()

	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	expanded := expandMentions(prompt, m.root)
	modeName := currentMode(m.modeIndex).name
	cfg := m.effectiveCfg(kind)
	a := m.agent
	a.Cfg = cfg
	a.Root = m.root
	// Snapshot the values the agent goroutine needs. Reading Model fields from
	// that goroutine races with the UI loop mutating them (the runtime detects
	// concurrent map read/write on cfg and aborts the process), so everything
	// the turn touches is captured here, on the UI goroutine.
	autoApprove := m.mihaniModeActive()
	program := m.program
	approve := approvalFuncWithRules(program, autoApprove, modeName, cfg, ctx)
	emit := func(ev agent.Event) {
		if program != nil {
			program.Send(eventMsg(ev))
		}
	}
	// Claimed here, on the UI goroutine, so no redraw can overlap the turn's
	// first write to the history.
	done := a.BeginTurn()
	return tea.Sequence(tick(), safeCmd(func() tea.Msg {
		defer done()
		return resultMsg{retryTurn(ctx, a, expanded, modeName, images, approve, emit)}
	}))
}

// approvalFunc builds the permission gate a turn uses. It is a named function
// (not a closure trap) so the no-UI behaviour is directly testable: with no
// program there is nobody to ask, and blocking on an unanswered channel is
// exactly the "agent stops after a tool call" hang. It denies instead, and it
// also gives up when the turn's context ends.
func approvalFunc(program *tea.Program, autoApprove bool, modeName string, ctx context.Context) func(string, map[string]any) bool {
	return approvalFuncWithRules(program, autoApprove, modeName, config.Config{}, ctx)
}

func approvalFuncWithRules(program *tea.Program, autoApprove bool, modeName string, cfg config.Config, ctx context.Context) func(string, map[string]any) bool {
	return func(name string, input map[string]any) bool {
		if autoApprove {
			return true
		}
		canon := tools.Normalize(name)
		if modeName == "plan" || modeName == "ask" {
			switch canon {
			case tools.ToolWriteFile, tools.ToolEditFile, tools.ToolMultiEdit, tools.ToolDeleteFile, tools.ToolBash:
				if program != nil {
					program.Send(eventMsg(agent.Event{Kind: "activity", Text: modeName + " mode blocked " + name}))
				}
				return false
			}
		}
		if cfg.AllowsTool(canon, input) {
			return true
		}
		if program == nil || ctx == nil {
			return false
		}
		approval := make(chan bool, 1)
		program.Send(eventMsg(agent.Event{Kind: "permission", Tool: name, Input: input, Approval: approval}))
		select {
		case ok := <-approval:
			return ok
		case <-ctx.Done():
			return false
		}
	}
}

func (m *Model) toggleExpandTools() {
	expandToolOutput = !expandToolOutput
	for _, b := range m.blocks {
		if b.kind == blockTool {
			b.invalidate()
		}
	}
	m.refreshView()
	if expandToolOutput {
		m.notify("Tool output expanded (ctrl+o to collapse)")
	} else {
		m.notify("Tool output compact (ctrl+o to expand)")
	}
}

func (m *Model) compactSmartCmd() tea.Cmd {
	a := m.agent
	return safeCmd(func() tea.Msg {
		report := a.CompactSmart(context.Background())
		return compactDoneMsg{report: report}
	})
}

// maxTurnAttempts caps the automatic reconnect loop for one turn.
const maxTurnAttempts = 10

// turnBackoffs waits before each retry: 2s, 5s, 10s, 20s, then 30s and beyond
// (the last value repeats). The first retry is quick because most drops heal
// at once. Overridable in tests.
var turnBackoffs = []time.Duration{2 * time.Second, 5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second}

// runTurn executes a turn with automatic reconnect. Retriable provider
// failures (network errors, 5xx/429/408) are retried up to maxTurnAttempts
// with a growing backoff, the status line showing progress like
// "reconnecting 3/10 · retry in 15s". Non-retriable failures (bad key, bad
// request) and user interrupts return immediately; the final failure
// surfaces as a red error block in finishTurn.
func (m *Model) runTurn(ctx context.Context, prompt, modeName string, approve func(string, map[string]any) bool, emit func(agent.Event)) error {
	return m.runTurnWithImages(ctx, prompt, modeName, nil, approve, emit)
}

func (m *Model) runTurnWithImages(ctx context.Context, prompt, modeName string, images []agent.ImageAttachment, approve func(string, map[string]any) bool, emit func(agent.Event)) error {
	return retryTurn(ctx, m.agent, prompt, modeName, images, approve, emit)
}

// retriesExhausted wraps the last failure when the reconnect loop gave up, so
// the UI can say how many times it retried without the loop writing UI state.
type retriesExhausted struct {
	err     error
	retries int
}

func (e *retriesExhausted) Error() string { return e.err.Error() }
func (e *retriesExhausted) Unwrap() error { return e.err }

// retryTurn is the reconnect loop. It runs on a background goroutine, so it
// must NEVER touch the Model: the UI goroutine reads and writes the same
// fields (transcript blocks, the viewport, the status line) every frame, and
// Go aborts the whole process on a concurrent map access — the overnight
// "crash with a wall of goroutines" report. Everything it needs to say goes
// through emit (program.Send), and the UI applies it on its own goroutine.
func retryTurn(ctx context.Context, a *agent.Agent, prompt, modeName string, images []agent.ImageAttachment, approve func(string, map[string]any) bool, emit func(agent.Event)) error {
	before := len(a.History())
	var lastErr error
	soft := 0 // consecutive unrecognised failures; capped by agent.SoftRetryLimit
	for attempt := 1; attempt <= maxTurnAttempts; attempt++ {
		if attempt > 1 {
			delay := turnBackoffs[minInt(attempt-2, len(turnBackoffs)-1)]
			reason := ""
			if lastErr != nil {
				reason = " · " + truncateText(firstLine(agent.DescribeError(lastErr)), 54)
			}
			// The UI counts consecutive failures (live provider progress resets
			// that count) and shows "reconnecting N/10 · retry in Ns".
			emit(agent.Event{Kind: "reconnecting", Text: reason, Iteration: int(delay.Seconds())})
			select {
			case <-time.After(delay):
			case <-ctx.Done():
				return ctx.Err()
			}
			a.ForceFreshConnection()
		}
		if attempt > 1 && a.HasTurnProgress(before) {
			// Preserve all completed tool calls and assistant progress from
			// this turn instead of wiping context and restarting from scratch.
			a.SanitizeForResume()
			lastErr = a.ResumeTurn(ctx, modeName, approve, emit)
		} else {
			if attempt > 1 {
				// Failed on the initial request before any progress landed:
				// drop only the unanswered user prompt so it is not sent twice,
				// and clear the aborted partial thinking/reply blocks from the UI.
				a.TrimHistory(before)
				emit(agent.Event{Kind: "reset_attempt"})
			}
			lastErr = a.SendWithImages(ctx, prompt, modeName, images, approve, emit)
		}
		if lastErr == nil {
			return nil
		}
		if ctx.Err() != nil || !agent.Retriable(lastErr) {
			return lastErr
		}
		if agent.SoftRetry(lastErr) {
			soft++
			if soft >= agent.SoftRetryLimit {
				// Still failing the same unfamiliar way: show the server's own
				// words instead of a vague "connection dropped" message.
				return lastErr
			}
		} else {
			soft = 0
		}
	}
	return &retriesExhausted{err: lastErr, retries: maxTurnAttempts - 1}
}

func (m *Model) finishTurn(x resultMsg) tea.Cmd {
	m.closeActiveAssistant()
	m.busy = false
	m.activity = ""
	m.status = "ready"
	m.keyKind = "" // next turn re-evaluates the credential variant
	m.saveSession()
	m.refreshBranch()
	m.reconnectFailures = 0
	err := x.err
	var exhausted *retriesExhausted
	if errors.As(err, &exhausted) {
		m.lastRetries = exhausted.retries
		err = exhausted.err
	}
	cancelled := err != nil && (errors.Is(err, context.Canceled) ||
		strings.Contains(err.Error(), "context canceled") ||
		strings.Contains(err.Error(), "declined"))
	switch {
	case err == nil:
		// completed normally
	case cancelled:
		m.appendBlock(&block{kind: blockInfo, content: "request cancelled"})
	default:
		// Never surface raw provider/transport detail (endpoint URL, base URL,
		// HTTP internals) in the error block. Reconnect exhaustion gets a clean,
		// actionable message; everything else is reduced to its provider-neutral
		// cause.
		content := agent.DescribeError(err)
		if m.lastRetries > 0 {
			content = "The connection to the model dropped " + fmt.Sprintf("%d", m.lastRetries) +
				" time(s) in a row and kept failing, so I stopped reconnecting (token usage went up while retrying). Check your internet connection and the model, then try again."
		}
		m.appendBlock(&block{kind: blockError, content: content})
	}
	m.lastRetries = 0
	m.refreshView()
	if queued := m.queued; queued != "" {
		m.queued = ""
		return m.submit(queued)
	}
	// Refresh the API credit meter after every turn on the Mihani provider,
	// so the number in the status bar tracks what the site actually billed.
	if m.cfg.IsBuiltinProvider(m.cfg.CurrentProvider) && m.cfg.SignedIn() {
		return m.refreshUsageCmd()
	}
	return nil
}

func (m *Model) handle(e agent.Event) {
	// Live provider output (streamed text/reasoning, tool calls) proves the
	// connection is working again; the reconnect counter restarts from zero
	// on the next failure. "activity"/"thinking" are emitted optimistically
	// before every request, so they don't count as progress.
	switch e.Kind {
	case "text", "reasoning", "tool_start", "tool", "tool_done", "done":
		m.reconnectFailures = 0
	}
	switch e.Kind {
	case "reasoning", "thinking":
		if e.Text == "" {
			return
		}
		if m.activeThinking < 0 || m.activeThinking >= len(m.blocks) {
			m.blocks = append(m.blocks, &block{kind: blockThinking})
			m.activeThinking = len(m.blocks) - 1
		}
		b := m.blocks[m.activeThinking]
		b.content += e.Text
		b.invalidate()
		m.refreshView()

	case "text":
		if e.Text == "" {
			return
		}
		m.closeActiveThinking()
		if m.activeAssistant < 0 || m.activeAssistant >= len(m.blocks) {
			m.blocks = append(m.blocks, &block{kind: blockAssistant})
			m.activeAssistant = len(m.blocks) - 1
			m.activeRaw.Reset()
		}
		m.activeRaw.WriteString(e.Text)
		clean, _ := sanitizeStream(m.activeRaw.String())
		b := m.blocks[m.activeAssistant]
		b.content = clean
		b.invalidate()
		m.refreshView()

	case "activity":
		m.activity = e.Text
		m.status = e.Text

	case "reconnecting":
		// A retry is about to wait. Counted here, on the UI goroutine: live
		// provider output resets the count, so after the AI has worked and then
		// drops again it restarts from 1/10 instead of continuing from 8/10.
		m.reconnectFailures++
		m.activity = fmt.Sprintf("reconnecting %d/%d · retry in %ds%s", m.reconnectFailures, maxTurnAttempts, e.Iteration, e.Text)
		m.status = m.activity
		m.closeActiveAssistant()
		m.closeActiveThinking()
		m.refreshView()

	case "tool_start", "tool":
		m.closeActiveAssistant()
		m.closeActiveThinking()
		idx := -1
		if tools.Normalize(e.Tool) == tools.ToolTodoWrite {
			// Reuse the existing card so the list updates in place.
			if i := m.lastTodoIndex(); i >= 0 {
				b := m.blocks[i]
				b.status = statusRunning
				b.finalized = false
				b.invalidate()
				idx = i
			} else {
				m.blocks = append(m.blocks, &block{
					kind: blockTodo, label: "todos",
					detail: summarizeInput(e.Tool, e.Input),
					status: statusRunning,
				})
				idx = len(m.blocks) - 1
			}
		} else {
			m.blocks = append(m.blocks, &block{
				kind:   blockTool,
				label:  tools.Normalize(e.Tool),
				detail: summarizeInput(e.Tool, e.Input),
				status: statusRunning,
			})
			idx = len(m.blocks) - 1
		}
		if e.ToolCallID != "" {
			if m.toolBlocks == nil {
				m.toolBlocks = map[string]int{}
			}
			m.toolBlocks[e.ToolCallID] = idx
		}
		m.activeTool = idx
		m.status = "running tool"
		m.activity = e.Tool
		m.refreshView()

	case "tool_preview":
		idx := m.toolBlockIndex(e.ToolCallID)
		if idx >= 0 && idx < len(m.blocks) {
			b := m.blocks[idx]
			b.content = truncatePreview(e.ToolResult)
			b.invalidate()
			m.refreshView()
		}

	case "tool_output":
		idx := m.toolBlockIndex(e.ToolCallID)
		if idx >= 0 && idx < len(m.blocks) {
			b := m.blocks[idx]
			b.content = e.ToolResult
			b.invalidate()
			if tools.Normalize(b.label) == tools.ToolSubagent {
				// Keep the subagent's step label in m.activity.
			} else if strings.TrimSpace(e.ToolResult) == "" {
				m.activity = "running command · waiting for output"
			} else {
				m.activity = "running command"
			}
			m.status = m.activity
			m.refreshView()
		}

	case "tool_done":
		idx := m.toolBlockIndex(e.ToolCallID)
		if idx >= 0 && idx < len(m.blocks) {
			b := m.blocks[idx]
			if tools.Normalize(b.label) == tools.ToolBash && e.ToolResult != "" && !strings.Contains(e.ToolResult, "User declined") {
				b.content = e.ToolResult
			}
			switch {
			case strings.Contains(e.ToolResult, "User declined"):
				b.status = statusDenied
				b.content = ""
			case strings.HasPrefix(e.ToolResult, "ERROR"), strings.HasPrefix(e.ToolResult, "error"):
				b.status = statusError
				b.detail = summarizeInput(b.label, e.Input)
				if b.content == "" {
					b.content = firstLine(e.ToolResult)
				}
			default:
				b.status = statusDone
			}
			if b.kind == blockTodo {
				if content, ok := todoContentFromInput(e.Input); ok {
					b.content = content
					b.detail = todoSummaryFromInput(e.Input)
				}
			}
			if e.Change != nil {
				m.recordFileChange(*e.Change)
			}
			b.finalized = true
			b.invalidate()
			if e.ToolCallID != "" && m.toolBlocks != nil {
				delete(m.toolBlocks, e.ToolCallID)
			}
			if m.activeTool == idx {
				m.activeTool = -1
			}
			if m.busy {
				m.activity = "planning the next step"
				m.status = m.activity
			}
			m.refreshView()
		}

	case "permission":
		m.pendingApproval = e.Approval
		m.approvalTool = e.Tool
		m.approvalDetail = summarizeInput(e.Tool, e.Input)
		m.approvalPattern = config.PatternForCall(tools.Normalize(e.Tool), e.Input)
		m.approvalPreview = ""
		if idx := m.toolBlockIndex(e.ToolCallID); idx >= 0 && idx < len(m.blocks) {
			m.approvalPreview = m.blocks[idx].content
		}
		m.status = "approval needed"

	case "ask":
		if e.Answer != nil {
			m.handleAsk(e.Text, e.Input, e.Answer)
			m.refreshView()
		}

	case "reset_attempt":
		// Drop aborted partial thinking/assistant blocks from a failed attempt 1
		// before retry so the transcript never stacks duplicate failed starts.
		m.closeActiveAssistant()
		m.closeActiveThinking()
		if m.turnBlockIdx > 0 && m.turnBlockIdx < len(m.blocks) {
			onlyPartial := true
			for _, b := range m.blocks[m.turnBlockIdx:] {
				if b.kind != blockThinking && b.kind != blockAssistant {
					onlyPartial = false
					break
				}
			}
			if onlyPartial {
				m.blocks = m.blocks[:m.turnBlockIdx]
				m.refreshView()
			}
		}

	case "usage":
		if e.Tokens > 0 {
			m.tokens = e.Tokens
		}
		if e.Stats != nil {
			m.sessionStats = *e.Stats
		}
		if e.CostUSD > 0 {
			usage.Add(usage.Entry{
				Time:     time.Now(),
				Provider: m.cfg.CurrentProvider,
				Model:    m.cfg.CurrentModel,
				Input:    e.InputTok,
				Output:   e.OutputTok,
				CostUSD:  e.CostUSD,
				KeyKind:  m.keyKindOf(),
			})
		}
		m.refreshSpend()

	case "done":
		m.closeActiveAssistant()
		m.closeActiveThinking()
		m.activity = ""
		m.refreshView()
	}
}

// lastTodoIndex returns the transcript index of the most recent todo card, or
// -1 when the list has not been created yet.
func (m *Model) lastTodoIndex() int {
	for i := len(m.blocks) - 1; i >= 0; i-- {
		if m.blocks[i].kind == blockTodo {
			return i
		}
	}
	return -1
}

// closeActiveThinking freezes the live reasoning block.
func (m *Model) closeActiveThinking() {
	if m.activeThinking < 0 || m.activeThinking >= len(m.blocks) {
		m.activeThinking = -1
		return
	}
	b := m.blocks[m.activeThinking]
	if b.kind == blockThinking && !b.finalized {
		b.finalized = true
		b.invalidate()
	}
	m.activeThinking = -1
}

// closeActiveAssistant freezes the streaming assistant message so its markdown
// is rendered once, and detaches so later deltas start a fresh block.
func (m *Model) closeActiveAssistant() {
	if m.activeAssistant < 0 || m.activeAssistant >= len(m.blocks) {
		m.activeAssistant = -1
		return
	}
	b := m.blocks[m.activeAssistant]
	if b.kind == blockAssistant && !b.finalized {
		clean, _ := sanitizeStream(m.activeRaw.String())
		b.content = clean
		if strings.TrimSpace(b.content) != "" {
			b.finalized = true
		}
		b.invalidate()
	}
	m.activeRaw.Reset()
	m.activeAssistant = -1
	m.closeActiveThinking()
}

func (m *Model) invalidateAnimated() {
	for _, b := range m.blocks {
		if b.status == statusRunning ||
			(b.kind == blockAssistant && !b.finalized) ||
			(b.kind == blockThinking && !b.finalized) {
			b.invalidate()
		}
	}
}

func (m *Model) appendBlock(b *block) {
	m.closeActiveAssistant()
	m.blocks = append(m.blocks, b)
}

func truncatePreview(preview string) string {
	preview = strings.TrimRight(preview, "\n")
	lines := strings.Split(preview, "\n")
	const maxLines = 40
	if len(lines) > maxLines {
		return strings.Join(lines[:maxLines], "\n") + fmt.Sprintf("\n... %d more line(s)", len(lines)-maxLines)
	}
	return preview
}

func (m *Model) refreshView() {
	w := m.view.Width
	if w < 20 {
		w = maxInt(20, m.width-3)
	}
	rendered := make([]string, 0, len(m.blocks))
	m.blockLines = m.blockLines[:0]
	m.blockGap = m.blockGap[:0]
	prevKind := blockKind(-1)
	for _, b := range m.blocks {
		text := b.render(w, m.spinnerGlyph())
		gap := 0
		if len(rendered) > 0 && !(prevKind == blockTool && b.kind == blockTool) {
			rendered = append(rendered, "")
			gap = 1
		}
		m.blockGap = append(m.blockGap, gap)
		m.blockLines = append(m.blockLines, strings.Count(text, "\n")+1)
		rendered = append(rendered, text)
		prevKind = b.kind
	}
	if m.selOn && m.selDrag {
		rendered = highlightSelection(rendered, m.selA, m.selH)
	}
	m.renderedLines = rendered
	m.view.SetContent(strings.Join(rendered, "\n"))
	if m.stickBottom {
		m.view.GotoBottom()
	}
}

// blockAtScreenY maps a terminal row inside the transcript to a block index,
// accounting for the header offset and the viewport's scroll position.
func (m *Model) blockAtScreenY(y int) int {
	contentRow := y - 1 // 1 header row
	if contentRow < 0 {
		return -1
	}
	target := m.view.YOffset + contentRow
	cum := 0
	for i := range m.blocks {
		gap := 0
		if i < len(m.blockGap) {
			gap = m.blockGap[i]
		}
		cum += gap
		lines := 0
		if i < len(m.blockLines) {
			lines = m.blockLines[i]
		}
		if target < cum+lines {
			if target < cum {
				return -1
			}
			return i
		}
		cum += lines
	}
	return -1
}

// lineAtScreenY maps a terminal row to a transcript content row (header is
// screen row 0). May be negative or past the end when outside the transcript.
func (m *Model) lineAtScreenY(y int) int {
	return m.view.YOffset + y - 1
}

// nearUserMessage returns the transcript index of the user message nearest the
// clicked row. Exact hits win; otherwise the closest user block within a few
// lines is returned so a click just outside a message box still opens its
// action menu.
func (m *Model) nearUserMessage(y int) int {
	idx := m.blockAtScreenY(y)
	if idx >= 0 && idx < len(m.blocks) && m.blocks[idx].kind == blockUser {
		return idx
	}
	const maxGap = 6
	clickLine := m.lineAtScreenY(y)
	best, bestGap := -1, maxGap+1
	cum := 0
	for i, b := range m.blocks {
		gap := 0
		if i < len(m.blockGap) {
			gap = m.blockGap[i]
		}
		cum += gap
		start := cum
		lines := 0
		if i < len(m.blockLines) {
			lines = m.blockLines[i]
		}
		cum += lines
		if b.kind != blockUser {
			continue
		}
		end := cum - 1
		var dist int
		switch {
		case clickLine < start:
			dist = start - clickLine
		case clickLine > end:
			dist = clickLine - end
		default:
			dist = 0
		}
		if dist < bestGap {
			best, bestGap = i, dist
		}
	}
	return best
}

func (m *Model) spinnerGlyph() string {
	return spinFrame(m.spinner)
}

func (m *Model) saveSession() {
	if m.agent == nil {
		return
	}
	// A save can land mid-turn (quit, /session).
	history := m.agent.SessionHistory()
	// Nothing was said yet: do not litter /resume with an empty record per launch.
	if len(history) == 0 {
		return
	}
	session.RememberModel(m.root, m.cfg.CurrentProvider, m.cfg.CurrentModel)
	title := ""
	for _, b := range m.blocks {
		if b.kind == blockUser && strings.TrimSpace(b.content) != "" {
			title = firstLine(strings.TrimSpace(b.content))
			break
		}
	}
	if len(title) > 80 {
		title = title[:77] + "..."
	}
	_ = session.Save(session.Record{
		ID:        m.sessionID,
		Workspace: m.root,
		Title:     title,
		Provider:  m.cfg.CurrentProvider,
		Model:     m.cfg.CurrentModel,
		Mode:      currentMode(m.modeIndex).name,
		History:   history,
	})
}

func (m *Model) showCommands() bool {
	value := strings.TrimLeft(m.input.Value(), " \t")
	return isSlashCommand(value) && !strings.ContainsAny(value, " \n")
}

// isSlashCommand reports whether s starts with a slash command such as
// "/help" or "/model gpt". Command names never contain a second "/", so an
// absolute path like "/home/me/shot.png" (what Linux and macOS terminals send
// on drag-and-drop) is treated as text, not as a command.
func isSlashCommand(s string) bool {
	if !strings.HasPrefix(s, "/") {
		return false
	}
	name := s[1:]
	if i := strings.IndexAny(name, " \t\n"); i >= 0 {
		name = name[:i]
	}
	return !strings.Contains(name, "/")
}

func (m *Model) toolBlockIndex(callID string) int {
	if callID != "" && m.toolBlocks != nil {
		if idx, ok := m.toolBlocks[callID]; ok {
			return idx
		}
	}
	return m.activeTool
}

func (m *Model) filteredCommands() []commandItem {
	query := strings.ToLower(strings.TrimLeft(m.input.Value(), " \t"))
	items := make([]commandItem, 0, len(commands))
	seen := map[string]bool{}
	for _, item := range commands {
		seen[item.name] = true
		if query == "/" || strings.HasPrefix(item.name, query) {
			items = append(items, item)
		}
	}
	for _, custom := range customcmds.Discover(m.root) {
		slashName := "/" + custom.Name
		if seen[slashName] {
			continue
		}
		if query == "/" || strings.HasPrefix(slashName, query) {
			items = append(items, commandItem{
				name:        slashName,
				description: "[custom] " + custom.Description,
			})
		}
	}
	return items
}

// showBlockTop scrolls so a block that is taller than the viewport is read
// from its first line (a long /help or /stats would otherwise open on its
// tail), and stops auto-following like a manual scroll up. Shorter blocks
// are left alone, so normal bottom-following is unchanged.
func (m *Model) showBlockTop(idx int) {
	if idx < 0 || idx >= len(m.blockLines) || m.blockLines[idx] <= m.view.Height {
		return
	}
	start := 0
	for i := 0; i <= idx; i++ {
		if i < len(m.blockGap) {
			start += m.blockGap[i]
		}
		if i < idx {
			start += m.blockLines[i]
		}
	}
	m.view.SetYOffset(start)
	m.stickBottom = false
}
