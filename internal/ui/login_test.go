package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/SSNamahsos/Mihani-Code/internal/agent"
	"github.com/SSNamahsos/Mihani-Code/internal/config"
	"github.com/SSNamahsos/Mihani-Code/internal/mihaniapi"
)

func init() {
	// Never spawn a real system browser during unit or e2e tests.
	openBrowserFn = func(string) error { return nil }
}

// /login opens the browser sign-in modal targeting iran.ai.mihani-circle.ir
// and switches to email/password on [e].
func TestLoginCommandOpensModal(t *testing.T) {
	var openedURL string
	oldOpen := openBrowserFn
	openBrowserFn = func(u string) error { openedURL = u; return nil }
	t.Cleanup(func() { openBrowserFn = oldOpen })

	m := newTestModel(100, 40)
	m.cfg = config.Config{CurrentProvider: config.BuiltinPrimary}
	m.command("/login")
	if !m.loginOpen {
		t.Fatal("/login did not open the sign-in modal")
	}
	if !strings.HasPrefix(openedURL, config.AISiteBaseURL+"/?cli_callback=") {
		t.Fatalf("expected browser to open %s, got %q", config.AISiteBaseURL, openedURL)
	}
	view := stripANSI(m.loginView())
	for _, want := range []string{"Sign in to Mihani", config.AISiteBaseURL, "Plus"} {
		if !strings.Contains(view, want) {
			t.Fatalf("browser login view missing %q:\n%s", want, view)
		}
	}
	// Pressing 'e' switches to email/password fallback.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'e'}})
	pwView := stripANSI(m.loginView())
	for _, want := range []string{"Email", "Password"} {
		if !strings.Contains(pwView, want) {
			t.Fatalf("password login view missing %q:\n%s", want, pwView)
		}
	}
	// esc closes it, stops the loopback server, and clears the password.
	m.loginFields[1] = "hunter2"
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.loginOpen {
		t.Fatal("esc did not close the login modal")
	}
	if m.browserAuth != nil {
		t.Fatal("browserAuth server was not stopped on close")
	}
	if m.loginFields[1] != "" {
		t.Fatal("the password was not cleared on close")
	}
}

// The password must never be rendered in clear text.
func TestLoginNeverEchoesPassword(t *testing.T) {
	m := newTestModel(100, 40)
	m.cfg = config.Config{CurrentProvider: config.BuiltinPrimary}
	m.openLogin()
	defer m.closeLogin()
	m.switchLoginMode(loginModePassword)
	m.loginFields[1] = "supersecret"
	m.loginField = 1
	m.loginInput.SetValue("supersecret")
	if view := stripANSI(m.loginView()); strings.Contains(view, "supersecret") {
		t.Fatalf("the password was echoed:\n%s", view)
	}
}

// Submitting an empty form reports an error instead of hitting the network.
func TestLoginRequiresBothFields(t *testing.T) {
	m := newTestModel(100, 40)
	m.loginFields = [2]string{"", ""}
	if cmd := m.startLogin(); cmd != nil {
		t.Fatal("an empty form must not start a request")
	}
	if !strings.Contains(m.loginError, "email and password") {
		t.Fatalf("missing field error = %q", m.loginError)
	}
}

// A successful sign-in persists the account and key, activates the provider,
// and clears the form.
func TestFinishLoginPersistsAccount(t *testing.T) {
	isolatedUsageHome(t)
	m := newTestModel(100, 40)
	m.cfg = config.Config{
		CurrentProvider: "some-other",
		Providers: map[string]config.Provider{
			config.BuiltinPrimary: {Label: "Mihani API", Type: "openai", BaseURL: config.APIBaseURL, Models: []string{config.DefaultModel}},
			"some-other":          {Label: "Other", Type: "openai", Models: []string{"m"}},
		},
	}
	m.agent = nil
	m.openLogin()
	m.loginFields = [2]string{"user@gmail.com", "secret123"}

	cmd := m.finishLogin(loginDoneMsg{
		account: config.Account{Email: "user@gmail.com", Plan: "plus", Session: "sess-1"},
		key:     "mc-created-key-123456",
	})
	_ = cmd
	if m.loginOpen {
		t.Fatal("the modal should close after a successful sign-in")
	}
	if !m.cfg.SignedIn() {
		t.Fatal("the key was not stored")
	}
	if m.cfg.CurrentProvider != config.BuiltinPrimary {
		t.Fatalf("the Mihani provider should become active, got %q", m.cfg.CurrentProvider)
	}
	if a := m.cfg.BuiltinAccount(); a == nil || a.Email != "user@gmail.com" || a.Plan != "plus" {
		t.Fatalf("account = %+v", a)
	}
	if m.loginFields[0] != "" || m.loginFields[1] != "" {
		t.Fatal("credentials were left in the form")
	}
	if m.planName != "Plus" {
		t.Fatalf("plan label = %q", m.planName)
	}
}

// A failed sign-in keeps the form open with a readable message.
func TestFinishLoginFailureKeepsForm(t *testing.T) {
	m := newTestModel(100, 40)
	m.cfg = config.Config{CurrentProvider: config.BuiltinPrimary}
	m.openLogin()
	m.finishLogin(loginDoneMsg{err: errString("wrong email or password")})
	if !m.loginOpen {
		t.Fatal("the form should stay open so the user can retry")
	}
	if !strings.Contains(m.loginError, "wrong email") {
		t.Fatalf("error = %q", m.loginError)
	}
}

type errString string

func (e errString) Error() string { return string(e) }

// A free plan is refused with an upgrade pointer, not a generic failure.
func TestFreePlanLoginIsRefused(t *testing.T) {
	if config.PlanAllowsAPI("free") {
		t.Fatal("free must not be allowed")
	}
	// The UI message is built where the check happens; verify the label helper
	// renders the plan the user can act on.
	for plan, want := range map[string]string{"free": "free", "plus": "Plus", "pro": "Pro", "ultra": "Ultra"} {
		if got := planLabel(plan); got != want {
			t.Fatalf("planLabel(%q) = %q, want %q", plan, got, want)
		}
	}
}

// /logout clears the stored key and the meter.
func TestLogoutClearsCredentials(t *testing.T) {
	isolatedUsageHome(t)
	m := newTestModel(100, 40)
	m.cfg = signedInTestCfg()
	m.creditKnown = true
	m.credit = mihaniapi.Credit{Balance: 1, Granted: 2}
	m.command("/logout")
	if m.cfg.SignedIn() {
		t.Fatal("logout left a usable key")
	}
	if m.creditKnown {
		t.Fatal("logout left the usage meter populated")
	}
	if m.cfg.BuiltinAccount() != nil {
		t.Fatal("logout left the account")
	}
}

// /usage prints the plan and the API credit, and explains the signed-out
// state instead of printing an empty report.
func TestUsageReport(t *testing.T) {
	m := newTestModel(100, 40)
	m.cfg = config.Config{CurrentProvider: config.BuiltinPrimary}
	if got := m.usageReport(); !strings.Contains(got, "/login") {
		t.Fatalf("signed-out report should point at /login: %q", got)
	}

	m.cfg = signedInTestCfg()
	m.credit = mihaniapi.Credit{Balance: 3.5, Granted: 5, Spent: 1.5}
	m.creditKnown = true
	report := m.usageReport()
	for _, want := range []string{"test@gmail.com", "Plus", "$3.50 left", "$1.50 used of $5.00", config.APIBaseURL} {
		if !strings.Contains(report, want) {
			t.Fatalf("usage report missing %q:\n%s", want, report)
		}
	}
}

// The status bar shows the credit left for a signed-in account and a
// sign-in prompt otherwise.
func TestStatusMeter(t *testing.T) {
	m := newTestModel(100, 40)
	m.cfg = config.Config{CurrentProvider: config.BuiltinPrimary}
	if got := m.spendLabel(); !strings.Contains(got, "/login") {
		t.Fatalf("signed-out meter = %q", got)
	}

	m.cfg = signedInTestCfg()
	m.planName = "Plus"
	m.credit = mihaniapi.Credit{Balance: 1, Granted: 5, Spent: 4}
	m.creditKnown = true
	if got := m.spendLabel(); !strings.Contains(got, "$1.00 credit") {
		t.Fatalf("meter = %q", got)
	}
}

// /settings shows the account and the API credit instead of the removed USD
// budget rows.
func TestSettingsShowsAccountAndUsage(t *testing.T) {
	m := newTestModel(100, 40)
	m.cfg = signedInTestCfg()
	m.credit = mihaniapi.Credit{Balance: 3.5, Granted: 5, Spent: 1.5}
	m.creditKnown = true
	items := m.settingsItems()
	var account, usage string
	for _, item := range items {
		switch item.label {
		case "Mihani account":
			account = item.detail
		case "API credit":
			usage = item.detail
		case "Daily budget", "Used (24h)":
			t.Fatalf("the removed %q row is still present", item.label)
		}
	}
	if !strings.Contains(account, "test@gmail.com") || !strings.Contains(account, "Plus") {
		t.Fatalf("account row = %q", account)
	}
	if !strings.Contains(usage, "$3.50 left") {
		t.Fatalf("usage row = %q", usage)
	}
}

// The removed provider must not come back through the picker.
func TestProviderPickerListsOnlyMihaniPlusCustom(t *testing.T) {
	m := newTestModel(100, 40)
	m.cfg = config.Config{
		CurrentProvider: config.BuiltinPrimary,
		Providers: map[string]config.Provider{
			config.BuiltinPrimary: {Label: "Mihani API", Models: []string{"a"}},
			"mine":                {Label: "Mine", Models: []string{"b"}},
		},
	}
	names := sortedProviderNames(m.cfg)
	if len(names) != 2 {
		t.Fatalf("providers = %v", names)
	}
	for _, n := range names {
		if n == config.BuiltinSecondary {
			t.Fatal("mihani-pro is still selectable")
		}
	}
}

// Resetting the transcript must also reset the streaming block cursors,
// otherwise the next reasoning delta indexes a nil/old block and panics.
func TestClearResetsStreamingCursors(t *testing.T) {
	for _, cmd := range []string{"/clear", "/new"} {
		m := newTestModel(100, 40)
		m.cfg = signedInTestCfg()
		m.agent = nil
		// Simulate a stream in progress.
		m.handle(agentReasoning("thinking…"))
		m.handle(agentText("partial answer"))
		if m.activeThinking < 0 && m.activeAssistant < 0 {
			t.Fatal("test setup did not create live blocks")
		}
		m.command(cmd)
		if m.activeThinking != -1 || m.activeAssistant != -1 || m.activeTool != -1 {
			t.Fatalf("%s left stale cursors: think=%d assistant=%d tool=%d",
				cmd, m.activeThinking, m.activeAssistant, m.activeTool)
		}
		// The next deltas must create fresh blocks instead of panicking.
		m.handle(agentReasoning("more"))
		m.handle(agentText("more"))
		if len(m.blocks) == 0 {
			t.Fatalf("%s: new stream produced no blocks", cmd)
		}
	}
}

// A stray event that references a block index which no longer exists must be
// absorbed (this used to panic the render loop).
func TestStaleBlockIndexesAreAbsorbed(t *testing.T) {
	m := newTestModel(100, 40)
	m.cfg = signedInTestCfg()
	m.agent = nil
	// Cursors pointing past the (empty) transcript.
	m.activeThinking = 7
	m.activeAssistant = 9
	m.activeTool = 5
	m.handle(agentReasoning("x"))
	m.handle(agentText("y"))
	m.handle(agentToolDone("ok"))
	if len(m.blocks) == 0 {
		t.Fatal("events were dropped instead of creating blocks")
	}
}

// Switching provider or model mid-turn is refused so the running request keeps
// its own snapshot.
func TestSwitchingMidTurnIsRefused(t *testing.T) {
	m := newTestModel(100, 40)
	m.cfg = signedInTestCfg()
	m.agent = nil
	m.busy = true
	m.command("/models")
	if m.overlay != "" {
		t.Fatal("/models opened mid-turn")
	}
	if !strings.Contains(m.toast, "wait") {
		t.Fatalf("expected a wait notice, got %q", m.toast)
	}
	m.command("/providers")
	if m.overlay != "" {
		t.Fatal("/providers opened mid-turn")
	}
}

// syncAgentCfg must not touch the agent while a turn is running (that write
// races the agent goroutine and aborts the process on map access).
func TestSyncAgentCfgIsIdempotentDuringTurn(t *testing.T) {
	m := newTestModel(100, 40)
	m.cfg = signedInTestCfg()
	m.agent.Cfg = config.Config{CurrentModel: "snapshot-model"}
	m.busy = true
	m.cfg.CurrentModel = "other-model"
	m.syncAgentCfg()
	if got := m.agent.Cfg.CurrentModel; got != "snapshot-model" {
		t.Fatalf("mid-turn config write leaked into the agent: %q", got)
	}
	m.busy = false
	m.syncAgentCfg()
	if got := m.agent.Cfg.CurrentModel; got != "other-model" {
		t.Fatalf("config was not synced after the turn: %q", got)
	}
}

// A panic in a background command becomes an error block, not an exit.
func TestSafeCmdRecoversPanics(t *testing.T) {
	cmd := safeCmd(func() tea.Msg { panic("background boom") })
	msg := cmd()
	if _, ok := msg.(errMsg); !ok {
		t.Fatalf("expected errMsg, got %T", msg)
	}
	m := newTestModel(100, 40)
	m.agent = nil
	_, _ = m.Update(msg)
	if len(m.blocks) == 0 || m.blocks[0].kind != blockError {
		t.Fatalf("panic was not surfaced: %#v", m.blocks)
	}
}

// The home screen offers sign-in first when signed out, and shows the credit
// usage once signed in.
func TestHomeReflectsSignInState(t *testing.T) {
	m := newTestModel(100, 40)
	m.cfg = config.Config{CurrentProvider: config.BuiltinPrimary, CurrentModel: config.DefaultModel}
	if view := stripANSI(m.welcome()); !strings.Contains(view, "Sign in to Mihani") {
		t.Fatalf("signed-out home missing the sign-in row:\n%s", view)
	}

	m.cfg = signedInTestCfg()
	m.credit = mihaniapi.Credit{Balance: 2.5, Granted: 5, Spent: 2.5}
	m.creditKnown = true
	view := stripANSI(m.welcome())
	if strings.Contains(view, "Sign in to Mihani") {
		t.Fatalf("signed-in home still offers sign-in:\n%s", view)
	}
	if !strings.Contains(view, "$2.50 credit") {
		t.Fatalf("signed-in home missing the usage line:\n%s", view)
	}
}

func TestFinishUsageSelfHealsStaleKey(t *testing.T) {
	isolatedUsageHome(t)
	m := newTestModel(100, 40)
	m.cfg = signedInTestCfg()
	m.agent = nil

	m.finishUsage(usageDoneMsg{
		account:     &mihaniapi.Account{Email: "test@gmail.com", Plan: "ultra"},
		credit: mihaniapi.Credit{Balance: 4, Granted: 5, Spent: 1},
		hasCredit:    true,
		healedKey:   "mc-active-healed-999",
		healedKeyID: "key-healed-1",
	})

	p := m.cfg.Providers[config.BuiltinPrimary]
	if p.PersonalKey != "mc-active-healed-999" {
		t.Fatalf("PersonalKey = %q, want mc-active-healed-999", p.PersonalKey)
	}
	if p.Account == nil || p.Account.KeyID != "key-healed-1" || p.Account.Plan != "ultra" {
		t.Fatalf("Account = %+v", p.Account)
	}
}

// Small event constructors keep the tests readable.

func agentReasoning(text string) agent.Event {
	return agent.Event{Kind: "reasoning", Text: text}
}

func agentText(text string) agent.Event {
	return agent.Event{Kind: "text", Text: text}
}

func agentToolDone(result string) agent.Event {
	return agent.Event{Kind: "tool_done", ToolResult: result}
}
