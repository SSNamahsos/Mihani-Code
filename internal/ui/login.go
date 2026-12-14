package ui

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/SSNamahsos/Mihani-Code/internal/config"
	"github.com/SSNamahsos/Mihani-Code/internal/mihaniapi"
	"github.com/SSNamahsos/Mihani-Code/internal/secrets"
)

// Mihani sign-in. By default /login opens the user's browser on
// https://iran.ai.mihani-circle.ir with a local loopback callback so Google
// sign-in and site verification happen natively in the browser. Users can also
// paste an API key (mc-...) or browser session token directly in the modal, or
// press [e] to fall back to email + password sign-in.

const (
	loginModeBrowser  = 0
	loginModePassword = 1
)

var loginLabels = [2]string{"Email", "Password"}

var loginPlaceholders = [2]string{
	"your Gmail address (name@gmail.com)",
	"your Mihani site password",
}

const browserPastePlaceholder = "paste API key (mc-...) or session token, then Enter"

// openBrowserFn is a var so tests can verify browser launches without spawning
// an actual system browser window.
var openBrowserFn = mihaniapi.OpenBrowser

// aiSiteBaseURL is the Mihani AI web app used for browser sign-in and /api/auth/me.
var aiSiteBaseURL = func() string {
	if v := strings.TrimSpace(os.Getenv("MIHANI_AI_SITE")); v != "" {
		return strings.TrimRight(v, "/")
	}
	return config.AISiteBaseURL
}

// siteBaseURL is the Mihani Circle site hosting /api/ai/keys, /api/ai/credits,
// and /ai.html. Tests override this to point at a local stub; MIHANI_SITE
// overrides it in the field.
var siteBaseURL = func() string {
	if v := strings.TrimSpace(os.Getenv("MIHANI_SITE")); v != "" {
		return strings.TrimRight(v, "/")
	}
	return config.SiteBaseURL
}

// apiBaseURL is the OpenAI-compatible API endpoint serving account models.
var apiBaseURL = func() string {
	if v := strings.TrimSpace(os.Getenv("MIHANI_API_BASE")); v != "" {
		return strings.TrimRight(v, "/")
	}
	return config.APIBaseURL
}

// activeAISiteURL / activeSiteURL / activeAPIURL resolve the active Mihani
// endpoints for the user's chosen region (Iran vs Global), while still
// honoring test overrides of the package-level vars.
func (m *Model) activeAISiteURL() string {
	if v := aiSiteBaseURL(); v != config.AISiteBaseURL {
		return v
	}
	return m.cfg.MihaniAISiteBaseURL()
}

func (m *Model) activeSiteURL() string {
	if v := siteBaseURL(); v != config.SiteBaseURL {
		return v
	}
	return m.cfg.MihaniSiteBaseURL()
}

func (m *Model) activeAPIURL() string {
	if v := apiBaseURL(); v != config.APIBaseURL {
		return v
	}
	return m.cfg.MihaniAPIBaseURL()
}

func (m *Model) activeKeysPage() string {
	return m.activeSiteURL() + "/ai.html"
}

func (m *Model) openLogin() tea.Cmd {
	m.closeOverlay()
	m.stopBrowserAuth()
	m.loginOpen = true
	m.loggingIn = false
	m.loginMode = loginModeBrowser
	m.loginField = 0
	m.loginFields = [2]string{"", ""}
	m.loginError = ""
	m.loginBrowserNote = ""
	if m.loginInput == nil {
		m.loginInput = newComposer()
		m.loginInput.SetHeight(1)
	}
	m.loginInput.Reset()
	m.loginInput.SetValue("")
	m.loginInput.Placeholder = browserPastePlaceholder
	m.loginInput.SetWidth(minInt(58, maxInt(20, m.width-20)))
	m.loginInput.Focus()

	aiSite := m.activeAISiteURL()
	srv, err := mihaniapi.StartBrowserAuth(aiSite)
	if err != nil {
		m.loginBrowserNote = "Open " + aiSite + " in your browser and paste your key/session below."
		return nil
	}
	m.browserAuth = srv
	if err := openBrowserFn(srv.AuthURL); err != nil {
		m.loginBrowserNote = "Could not auto-open browser — open " + aiSite + " manually."
	} else {
		m.loginBrowserNote = "Browser opened on " + aiSite + " — waiting for sign-in…"
	}
	return tea.Batch(m.waitBrowserCallbackCmd(srv), tick())
}

func (m *Model) stopBrowserAuth() {
	if m.browserAuth != nil {
		m.browserAuth.Close()
		m.browserAuth = nil
	}
}

func (m *Model) closeLogin() {
	m.stopBrowserAuth()
	m.loginOpen = false
	m.loggingIn = false
	m.loginMode = loginModeBrowser
	m.loginField = 0
	// Never leave credentials in memory longer than the form is open.
	m.loginFields = [2]string{"", ""}
	m.loginError = ""
	m.loginBrowserNote = ""
	if m.loginInput == nil {
		return
	}
	m.loginInput.Blur()
	m.loginInput.Reset()
}

func (m *Model) switchLoginMode(mode int) {
	m.loginMode = mode
	m.loginError = ""
	m.loginField = 0
	m.loginFields = [2]string{"", ""}
	if m.loginInput == nil {
		m.loginInput = newComposer()
		m.loginInput.SetHeight(1)
	}
	m.loginInput.Reset()
	m.loginInput.SetValue("")
	if mode == loginModePassword {
		m.loginInput.Placeholder = loginPlaceholders[0]
		m.loginInput.SetWidth(minInt(52, maxInt(20, m.width-24)))
	} else {
		m.loginInput.Placeholder = browserPastePlaceholder
		m.loginInput.SetWidth(minInt(58, maxInt(20, m.width-20)))
	}
	m.loginInput.Focus()
}

func (m *Model) updateLoginKey(key tea.KeyMsg) tea.Cmd {
	if m.loggingIn {
		if key.String() == "esc" {
			m.closeLogin()
		}
		return nil
	}
	if m.loginMode == loginModeBrowser {
		return m.updateBrowserLoginKey(key)
	}
	return m.updatePasswordLoginKey(key)
}

func (m *Model) updateBrowserLoginKey(key tea.KeyMsg) tea.Cmd {
	empty := strings.TrimSpace(m.loginInput.Value()) == ""
	switch key.String() {
	case "esc":
		m.closeLogin()
		return nil
	case "ctrl+e":
		m.switchLoginMode(loginModePassword)
		return nil
	case "enter":
		raw := sanitizeField(m.loginInput.Value())
		if raw == "" {
			// Re-open the browser sign-in page if Enter pressed on empty field.
			aiSite := m.activeAISiteURL()
			target := aiSite
			if m.browserAuth != nil {
				target = m.browserAuth.AuthURL
			}
			if err := openBrowserFn(target); err != nil {
				m.loginError = "could not open browser — visit " + aiSite + " and paste your key or session"
			} else {
				m.loginError = ""
				m.loginBrowserNote = "Opened " + aiSite + " in your browser — waiting for sign-in…"
			}
			return nil
		}
		return m.startTokenLogin(raw)
	}
	if empty {
		switch key.String() {
		case "o", "O":
			aiSite := m.activeAISiteURL()
			target := aiSite
			if m.browserAuth != nil {
				target = m.browserAuth.AuthURL
			}
			if err := openBrowserFn(target); err != nil {
				m.loginError = "could not open browser: " + err.Error()
			} else {
				m.loginError = ""
				m.loginBrowserNote = "Opened " + aiSite + " in your browser…"
			}
			return nil
		case "k", "K":
			keysPage := m.activeKeysPage()
			if err := openBrowserFn(keysPage); err != nil {
				m.loginError = "could not open browser: " + err.Error()
			} else {
				m.loginError = ""
				m.loginBrowserNote = "Opened " + keysPage + " — copy your API key (mc-...) and paste it below."
			}
			return nil
		case "e", "E":
			m.switchLoginMode(loginModePassword)
			return nil
		}
	}
	var cmd tea.Cmd
	m.loginInput, cmd = m.loginInput.Update(key)
	return cmd
}

func (m *Model) updatePasswordLoginKey(key tea.KeyMsg) tea.Cmd {
	switch key.String() {
	case "esc":
		m.closeLogin()
		return nil
	case "ctrl+b":
		m.switchLoginMode(loginModeBrowser)
		return nil
	case "tab", "down":
		m.saveLoginField()
		m.loginField = mod(m.loginField+1, len(loginLabels))
		m.loadLoginField()
		return nil
	case "shift+tab", "up":
		m.saveLoginField()
		m.loginField = mod(m.loginField-1, len(loginLabels))
		m.loadLoginField()
		return nil
	case "enter":
		m.saveLoginField()
		if m.loginField < len(loginLabels)-1 {
			m.loginField++
			m.loadLoginField()
			return nil
		}
		return m.startLogin()
	}
	var cmd tea.Cmd
	m.loginInput, cmd = m.loginInput.Update(key)
	return cmd
}

func (m *Model) saveLoginField() {
	m.loginFields[m.loginField] = sanitizeField(m.loginInput.Value())
	m.loginInput.SetValue(m.loginFields[m.loginField])
}

func (m *Model) loadLoginField() {
	m.loginInput.Reset()
	if m.loginField == 1 {
		m.loginInput.SetValue(m.loginFields[1])
	} else {
		m.loginInput.SetValue(m.loginFields[0])
	}
	m.loginInput.Placeholder = loginPlaceholders[m.loginField]
	m.loginInput.SetWidth(minInt(52, maxInt(20, m.width-24)))
	m.loginInput.Focus()
}

// browserCallbackMsg arrives when the local loopback server receives an auth
// callback from the browser.
type browserCallbackMsg struct {
	payload mihaniapi.BrowserCallbackPayload
}

func (m *Model) waitBrowserCallbackCmd(srv *mihaniapi.BrowserAuthServer) tea.Cmd {
	if srv == nil {
		return nil
	}
	return safeCmd(func() tea.Msg {
		select {
		case payload, ok := <-srv.Result:
			if !ok {
				return nil
			}
			return browserCallbackMsg{payload: payload}
		case <-time.After(10 * time.Minute):
			return nil
		}
	})
}

func (m *Model) handleBrowserCallback(x browserCallbackMsg) tea.Cmd {
	if !m.loginOpen {
		return nil
	}
	m.loginError = ""
	m.loggingIn = true
	if m.loginInput != nil {
		m.loginInput.Blur()
	}
	return m.completePayloadCmd(x.payload)
}

func (m *Model) startTokenLogin(raw string) tea.Cmd {
	payload := mihaniapi.ParsePastedToken(raw)
	if payload.Key == "" && payload.Session == "" {
		m.loginError = "paste a valid Mihani API key (mc-...) or session token"
		return nil
	}
	m.loginError = ""
	m.loggingIn = true
	if m.loginInput != nil {
		m.loginInput.Blur()
	}
	return m.completePayloadCmd(payload)
}

func (m *Model) completePayloadCmd(payload mihaniapi.BrowserCallbackPayload) tea.Cmd {
	aiSite := m.activeAISiteURL()
	mainSite := m.activeSiteURL()
	apiURL := m.activeAPIURL()
	return safeCmd(func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()

		acct := config.Account{
			Email:    payload.Email,
			Plan:     strings.ToLower(strings.TrimSpace(payload.Plan)),
			UserID:   payload.UserID,
			SignedIn: time.Now(),
			Session:  payload.Session,
		}
		var (
			quota    mihaniapi.Quota
			hasQuota bool
			apiKey   = strings.TrimSpace(payload.Key)
		)
		if payload.Limit > 0 {
			quota = mihaniapi.Quota{Used: payload.Used, Limit: payload.Limit, ResetAt: payload.ResetAt}
			hasQuota = true
		}

		// When a browser session is present, verify it live against
		// iran.ai.mihani-circle.ir and iran.mihani-circle.ir to get account,
		// plan, weekly usage, and (if needed) an existing API key.
		if payload.Session != "" {
			st, err := mihaniapi.StatusAcrossSites(ctx, aiSite, mainSite, payload.Session)
			if err != nil {
				if apiKey == "" {
					return loginDoneMsg{err: fmt.Errorf("could not verify browser session: %w", err)}
				}
			} else {
				acct.Email = firstNonEmptyStr(st.Account.Email, acct.Email)
				acct.Plan = firstNonEmptyStr(st.Account.Plan, acct.Plan)
				acct.UserID = firstNonEmptyStr(st.Account.ID, acct.UserID)
				if st.HasQuota {
					quota = st.Quota
					hasQuota = true
				}
			}
			if acct.Plan != "" && !config.PlanAllowsAPI(acct.Plan) {
				return loginDoneMsg{err: fmt.Errorf("your %s plan cannot use the API — upgrade to Plus or higher on %s, then run /login again",
					planLabel(acct.Plan), mihaniapi.LoginPage)}
			}
			// Always reconcile the API key against /api/ai/keys on the API
			// host so a stale or cross-mirror key returned by cli-callback is
			// automatically replaced with an active key accepted by /api/v1.
			keyClient := mihaniapi.NewClient(mainSite)
			keyClient.UseSession(payload.Session)
			if active, ok := keyClient.ResolveActiveKey(ctx, apiKey); ok {
				apiKey = active.Key
				acct.KeyID = active.ID
			} else if apiKey == "" {
				k, err := keyClient.EnsureKey(ctx)
				if err != nil {
					return loginDoneMsg{err: fmt.Errorf("signed in as %s, but no API key was found (%v) — create one on %s and paste it here",
						firstNonEmptyStr(acct.Email, "your account"), err, mihaniapi.KeysPage)}
				}
				apiKey = k.Key
				acct.KeyID = k.ID
			}
		}

		if apiKey == "" {
			return loginDoneMsg{err: fmt.Errorf("no API key was provided — create or copy your key on %s", mihaniapi.KeysPage)}
		}

		// Fetch live account models from /api/v1/models (also checks connectivity).
		models, _ := mihaniapi.Models(ctx, apiURL, apiKey)

		return loginDoneMsg{
			account:  acct,
			key:      apiKey,
			quota:    quota,
			hasQuota: hasQuota,
			models:   models,
		}
	})
}

// loginDoneMsg carries the result of the sign-in round trip.
type loginDoneMsg struct {
	account  config.Account
	key      string
	quota    mihaniapi.Quota
	hasQuota bool
	models   []string
	err      error
}

func (m *Model) startLogin() tea.Cmd {
	email := sanitizeField(m.loginFields[0])
	password := m.loginFields[1]
	if email == "" || password == "" {
		m.loginError = "enter your Mihani email and password"
		return nil
	}
	m.loginError = ""
	m.loggingIn = true
	m.loginInput.Blur()

	mainSite := m.activeSiteURL()
	aiSite := m.activeAISiteURL()
	apiURL := m.activeAPIURL()
	return safeCmd(func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		client := mihaniapi.NewClient(mainSite)
		account, err := client.SignIn(ctx, email, password)
		if err != nil {
			return loginDoneMsg{err: err}
		}
		if !config.PlanAllowsAPI(account.Plan) {
			return loginDoneMsg{err: fmt.Errorf("your %s plan cannot use the API — upgrade to Plus or higher on %s, then run /login again",
				planLabel(account.Plan), mihaniapi.LoginPage)}
		}
		key, err := client.EnsureKey(ctx)
		if err != nil {
			return loginDoneMsg{err: err}
		}
		var quota mihaniapi.Quota
		var hasQuota bool
		if st, sErr := mihaniapi.StatusAcrossSites(ctx, mainSite, aiSite, account.Session); sErr == nil && st.HasQuota {
			quota = st.Quota
			hasQuota = true
		}
		models, _ := mihaniapi.Models(ctx, apiURL, key.Key)
		return loginDoneMsg{
			account: config.Account{
				Email: account.Email, Plan: account.Plan, UserID: account.ID,
				KeyID: key.ID, SignedIn: time.Now(), Session: account.Session,
			},
			key:      key.Key,
			quota:    quota,
			hasQuota: hasQuota,
			models:   models,
		}
	})
}

// planLabel renders a plan id for display.
func planLabel(plan string) string {
	switch strings.ToLower(strings.TrimSpace(plan)) {
	case "plus":
		return "Plus"
	case "pro":
		return "Pro"
	case "ultra":
		return "Ultra"
	case "free", "":
		return "free"
	}
	return plan
}

func (m *Model) finishLogin(x loginDoneMsg) tea.Cmd {
	m.loggingIn = false
	if x.err != nil {
		m.loginError = x.err.Error()
		m.loginOpen = true
		if m.loginMode == loginModePassword {
			m.loginField = 0
		}
		if m.loginInput != nil {
			m.loginInput.Focus()
		}
		return nil
	}
	if err := m.cfg.SignIn(x.account, x.key); err != nil {
		m.loginError = "signed in, but the key could not be saved: " + err.Error()
		m.loginOpen = true
		return nil
	}
	if len(x.models) > 0 {
		if p, ok := m.cfg.Providers[config.BuiltinPrimary]; ok {
			p.Models = x.models
			m.cfg.Providers[config.BuiltinPrimary] = p
			_ = m.cfg.Save()
		}
	}
	// The user signed in on purpose: make the Mihani provider active.
	m.cfg.CurrentProvider = config.BuiltinPrimary
	if model := m.cfg.ModelFor(config.BuiltinPrimary); model != "" {
		m.cfg.CurrentModel = model
	}
	m.syncAgentCfg()
	if x.hasQuota {
		m.quota = x.quota
		m.quotaKnown = true
	}
	m.closeLogin()

	who := firstNonEmptyStr(x.account.Email, "Mihani API key")
	planNote := ""
	if x.account.Plan != "" {
		planNote = " · " + planLabel(x.account.Plan) + " plan"
	}
	modelNote := ""
	if len(x.models) > 0 {
		modelNote = fmt.Sprintf("\nLoaded %d models for your account (/models to switch).", len(x.models))
	}
	m.appendBlock(&block{kind: blockInfo, content: fmt.Sprintf(
		"signed in as %s%s\nAPI key saved locally (never sent anywhere except the Mihani API).%s\nThe status bar shows your weekly usage; /usage prints the full quota.",
		who, planNote, modelNote)})
	m.refreshUsage()
	m.relayout()

	var cmds []tea.Cmd
	if cmd := m.refreshUsageCmd(); cmd != nil {
		cmds = append(cmds, cmd)
	}
	if len(x.models) == 0 {
		cmds = append(cmds, m.refreshProvidersSilentCmd([]string{config.BuiltinPrimary}))
	}
	if len(cmds) == 0 {
		return nil
	}
	return tea.Batch(cmds...)
}

func (m *Model) loginView() string {
	if m.loginMode == loginModePassword {
		return m.passwordLoginView()
	}
	return m.browserLoginView()
}

func (m *Model) browserLoginView() string {
	boxWidth := minInt(74, maxInt(52, m.width-8))

	aiSite := m.activeAISiteURL()
	keysPage := m.activeKeysPage()
	title := lipgloss.NewStyle().Bold(true).Foreground(colAccent).Render("Sign in to Mihani (Browser)")
	intro := lipgloss.NewStyle().Foreground(colDim).Render(
		"Sign in with your Mihani account in the browser on:\n" +
			aiSite + "\n" +
			"Plus, Pro, and Ultra plans include API access & live usage.")

	note := m.loginBrowserNote
	if note == "" {
		note = "Waiting for sign-in on " + aiSite + "…"
	}
	waiting := lipgloss.NewStyle().Foreground(colAmber).Render(m.spinnerGlyph() + " " + note)
	if m.loggingIn {
		waiting = lipgloss.NewStyle().Foreground(colAmber).Render(m.spinnerGlyph() + " verifying account, plan, usage, and models…")
	}

	fieldLabel := lipgloss.NewStyle().Foreground(colAccent).Bold(true).Render("API key or browser session token")
	inputBox := lipgloss.NewStyle().
		Border(boxBorder()).
		BorderForeground(colAccent).
		Padding(0, 1).
		Width(boxWidth - 8).
		Render(m.loginInput.View())

	tip := lipgloss.NewStyle().Foreground(colFaint).Render(
		"Paste an API key (mc-...) from " + keysPage + "\nor your browser mc_session token to show live plan & weekly usage.")

	parts := []string{title, intro, "", waiting, "", fieldLabel, inputBox, tip}
	if m.loginError != "" {
		parts = append(parts, "", lipgloss.NewStyle().Foreground(colRed).Render("✗ "+m.loginError))
	}
	hints := lipgloss.NewStyle().Foreground(colFaint).Render(
		"enter submit · o open iran.ai · k open API keys · e email/pass · esc cancel")
	parts = append(parts, "", hints)

	box := lipgloss.NewStyle().
		Border(boxBorderDouble()).
		BorderForeground(colAccent).
		Padding(1, 3).
		Width(boxWidth).
		Render(lipgloss.JoinVertical(lipgloss.Left, parts...))
	return lipgloss.Place(m.width, maxInt(1, m.height), lipgloss.Center, lipgloss.Center, box)
}

func (m *Model) passwordLoginView() string {
	boxWidth := minInt(70, maxInt(50, m.width-8))
	rows := make([]string, 0, len(loginLabels))
	for i, label := range loginLabels {
		labelStyle := lipgloss.NewStyle().Foreground(colFaint)
		borderColor := colBorder
		fieldStyle := lipgloss.NewStyle().Foreground(colDim)
		var inner string
		if i == m.loginField {
			labelStyle = lipgloss.NewStyle().Foreground(colAccent).Bold(true)
			borderColor = colAccent
			fieldStyle = lipgloss.NewStyle().Foreground(colBright)
			if i == 1 {
				typed := []rune(m.loginInput.Value())
				if len(typed) == 0 {
					inner = lipgloss.NewStyle().Foreground(colFaint).Render(loginPlaceholders[i])
				} else {
					inner = fieldStyle.Render(strings.Repeat("•", len(typed)))
				}
			} else {
				inner = m.loginInput.View()
			}
		} else {
			value := m.loginFields[i]
			if value == "" {
				value = loginPlaceholders[i]
				fieldStyle = lipgloss.NewStyle().Foreground(colFaint)
			} else if i == 1 {
				value = strings.Repeat("•", len([]rune(value)))
			}
			inner = fieldStyle.Render(value)
		}
		rows = append(rows,
			labelStyle.Render(label),
			lipgloss.NewStyle().
				Border(boxBorder()).
				BorderForeground(borderColor).
				Padding(0, 1).
				Width(boxWidth-8).
				Render(inner),
		)
	}

	body := lipgloss.JoinVertical(lipgloss.Left,
		lipgloss.NewStyle().Bold(true).Foreground(colAccent).Render("Sign in to Mihani"),
		lipgloss.NewStyle().Foreground(colFaint).Render(
			"Use your account from "+config.AISiteBaseURL+"\nPlus and above include API access. The CLI creates a\npersonal key and stores it only on this machine."),
		"",
		strings.Join(rows, "\n"),
	)

	status := lipgloss.NewStyle().Foreground(colFaint).Render("enter sign in · tab next · ctrl+b browser login · esc cancel")
	if m.loggingIn {
		status = lipgloss.NewStyle().Foreground(colAmber).Render(m.spinnerGlyph() + " authorizing with the Mihani site…")
	}
	if m.loginError != "" {
		body = lipgloss.JoinVertical(lipgloss.Left, body, "",
			lipgloss.NewStyle().Foreground(colRed).Render("✗ "+m.loginError))
	}
	body = lipgloss.JoinVertical(lipgloss.Left, body, "", status)

	box := lipgloss.NewStyle().
		Border(boxBorderDouble()).
		BorderForeground(colAccent).
		Padding(1, 3).
		Width(boxWidth).
		Render(body)
	return lipgloss.Place(m.width, maxInt(1, m.height), lipgloss.Center, lipgloss.Center, box)
}

// usageDoneMsg carries the refreshed account plan, weekly quota, and any
// self-healed API key reconciled against /api/ai/keys.
type usageDoneMsg struct {
	account     *mihaniapi.Account
	quota       mihaniapi.Quota
	hasQuota    bool
	healedKey   string
	healedKeyID string
	err         error
}

// refreshUsageCmd pulls the signed-in account's plan and weekly quota across
// iran.ai.mihani-circle.ir and iran.mihani-circle.ir in the background, and
// verifies that the stored API key matches an active key on /api/ai/keys.
func (m *Model) refreshUsageCmd() tea.Cmd {
	a := m.cfg.BuiltinAccount()
	if a == nil || a.Session == "" {
		return nil
	}
	session := a.Session
	var storedKey string
	if p, ok := m.cfg.Providers[config.BuiltinPrimary]; ok {
		storedKey = strings.TrimSpace(p.PersonalKey)
	}
	aiSite := m.activeAISiteURL()
	mainSite := m.activeSiteURL()
	return safeCmd(func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		st, err := mihaniapi.StatusAcrossSites(ctx, aiSite, mainSite, session)
		if err != nil {
			return usageDoneMsg{err: err}
		}
		acct := st.Account
		msg := usageDoneMsg{
			account:  &acct,
			quota:    st.Quota,
			hasQuota: st.HasQuota,
		}
		// Self-heal a stale or cross-mirror key against the API host's active keys.
		keyClient := mihaniapi.NewClient(mainSite)
		keyClient.UseSession(session)
		if active, ok := keyClient.ResolveActiveKey(ctx, storedKey); ok && active.Key != "" && active.Key != storedKey {
			msg.healedKey = active.Key
			msg.healedKeyID = active.ID
		}
		return msg
	})
}

func (m *Model) finishUsage(x usageDoneMsg) tea.Cmd {
	if x.err != nil {
		return nil
	}
	changed := false
	if x.account != nil {
		if a := m.cfg.BuiltinAccount(); a != nil {
			if x.account.Email != "" && a.Email != x.account.Email {
				a.Email = x.account.Email
				changed = true
			}
			if x.account.Plan != "" && a.Plan != x.account.Plan {
				a.Plan = x.account.Plan
				changed = true
			}
		}
		m.refreshUsage()
	}
	if x.healedKey != "" {
		if p, ok := m.cfg.Providers[config.BuiltinPrimary]; ok {
			p.PersonalKey = x.healedKey
			if p.Account != nil && x.healedKeyID != "" {
				p.Account.KeyID = x.healedKeyID
			}
			m.cfg.Providers[config.BuiltinPrimary] = p
			secrets.Register(x.healedKey)
			m.syncAgentCfg()
			changed = true
		}
	}
	if changed {
		_ = m.cfg.Save()
	}
	m.quota = x.quota
	m.quotaKnown = x.hasQuota || x.quota.Limit > 0 || x.quota.Used > 0
	m.refreshView()
	return nil
}

// refreshUsage seeds the local plan/email display from the stored account.
func (m *Model) refreshUsage() {
	a := m.cfg.BuiltinAccount()
	if a == nil {
		return
	}
	m.planEmail = a.Email
	m.planName = planLabel(a.Plan)
}

// usageReport renders the full quota and subscription status for /usage.
func (m *Model) usageReport() string {
	var b strings.Builder
	a := m.cfg.BuiltinAccount()
	aiSite := m.activeAISiteURL()
	apiURL := m.activeAPIURL()
	keysPage := m.activeKeysPage()
	if !m.cfg.SignedIn() {
		b.WriteString("Not signed in to Mihani.\nRun /login to sign in via browser on " + aiSite + " (Plus or higher includes API access).")
		return b.String()
	}
	if a == nil {
		b.WriteString("Mihani API key: active (no browser session attached)\n")
		b.WriteString("Weekly usage & subscription: run /login and sign in via browser on " + aiSite + " to display live plan & weekly quota.\n")
		fmt.Fprintf(&b, "API endpoint: %s\n", apiURL)
		b.WriteString("Manage account & billing at " + aiSite)
		return b.String()
	}
	planText := "unknown plan"
	if a.Plan != "" {
		planText = planLabel(a.Plan) + " plan"
	}
	fmt.Fprintf(&b, "Mihani account: %s · %s\n", firstNonEmptyStr(a.Email, "signed in"), planText)
	if m.quotaKnown && m.quota.Limit > 0 {
		pct := m.quota.Percent()
		fmt.Fprintf(&b, "Weekly usage: %s / %s tokens (%.0f%%)\n", formatCount(m.quota.Used), formatCount(m.quota.Limit), pct)
		if reset := m.quota.Reset(); !reset.IsZero() {
			fmt.Fprintf(&b, "Refills: %s (in %s)\n", reset.Local().Format("Mon 15:04"), time.Until(reset).Round(time.Minute))
		}
		b.WriteString(usageBar(pct) + "\n")
	} else if a.Session == "" {
		b.WriteString("Weekly usage: API key active — attach a browser session via /login on " + aiSite + " to show live quota.\n")
	} else if m.quotaKnown {
		b.WriteString("Weekly usage: this plan does not publish a token cap.\n")
	} else {
		b.WriteString("Weekly usage: refreshing from " + aiSite + "…\n")
	}
	fmt.Fprintf(&b, "API endpoint: %s\n", apiURL)
	b.WriteString("Manage account & billing at " + aiSite + " · API keys at " + keysPage)
	return b.String()
}

// quotaLabel renders the compact weekly-usage meter for the status bar.
func (m *Model) quotaLabel() string {
	if !m.cfg.SignedIn() || !m.quotaKnown || m.quota.Limit <= 0 {
		return ""
	}
	pct := m.quota.Percent()
	style := lipgloss.NewStyle()
	switch {
	case pct >= 90:
		style = style.Foreground(colRed).Bold(true)
	case pct >= 75:
		style = style.Foreground(colAmber)
	default:
		style = style.Foreground(colGreen)
	}
	return style.Render(fmt.Sprintf("%.0f%% weekly", pct))
}

// usageBar is a ten-cell bar for the usage report.
func usageBar(pct float64) string {
	filled := int(pct/10 + 0.5)
	if filled > 10 {
		filled = 10
	}
	if filled < 0 {
		filled = 0
	}
	color := colGreen
	switch {
	case pct >= 90:
		color = colRed
	case pct >= 75:
		color = colAmber
	}
	return lipgloss.NewStyle().Foreground(color).Render(strings.Repeat("█", filled)) +
		lipgloss.NewStyle().Foreground(colDim).Render(strings.Repeat("░", 10-filled))
}

// formatCount renders large token counts compactly.
func formatCount(n int) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1000:
		return fmt.Sprintf("%.0fK", float64(n)/1000)
	}
	return fmt.Sprint(n)
}
