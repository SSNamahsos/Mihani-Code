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
)

// Mihani sign-in. The user authorizes with their Mihani site account; the CLI
// creates an API key for that account and stores it locally. The API provider
// then runs on the user's own plan quota, and the site reports the weekly
// usage that the status bar shows.

var loginLabels = [2]string{"Email", "Password"}

var loginPlaceholders = [2]string{
	"your Gmail address (name@gmail.com)",
	"your Mihani site password",
}

func (m *Model) openLogin() {
	m.closeOverlay()
	m.loginOpen = true
	m.loggingIn = false
	m.loginField = 0
	m.loginFields = [2]string{"", ""}
	m.loginError = ""
	if m.loginInput == nil {
		m.loginInput = newComposer()
		m.loginInput.SetHeight(1)
	}
	m.loginInput.Reset()
	m.loginInput.SetValue("")
	m.loginInput.Placeholder = loginPlaceholders[0]
	m.loginInput.SetWidth(minInt(52, maxInt(20, m.width-24)))
	m.loginInput.Focus()
}

func (m *Model) closeLogin() {
	m.loginOpen = false
	m.loggingIn = false
	m.loginField = 0
	// Never leave the password in memory longer than the form is open.
	m.loginFields = [2]string{"", ""}
	m.loginError = ""
	if m.loginInput == nil {
		return
	}
	m.loginInput.Blur()
	m.loginInput.Reset()
}

func (m *Model) updateLoginKey(key tea.KeyMsg) tea.Cmd {
	if m.loggingIn {
		return nil
	}
	switch key.String() {
	case "esc":
		m.closeLogin()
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
	m.loginFields[m.loginField] = sanitizeField(m.loginInput.Value()) // The password field must keep its literal value (no control stripping
	// beyond what the terminal delivers), but surrounding spaces are typos.
	m.loginInput.SetValue(m.loginFields[m.loginField])
}

func (m *Model) loadLoginField() {
	m.loginInput.Reset()
	if m.loginField == 1 {
		// Never echo the password back into the visible field.
		m.loginInput.SetValue(m.loginFields[1])
	} else {
		m.loginInput.SetValue(m.loginFields[0])
	}
	m.loginInput.Placeholder = loginPlaceholders[m.loginField]
	m.loginInput.SetWidth(minInt(52, maxInt(20, m.width-24)))
	m.loginInput.Focus()
}

// loginDoneMsg carries the result of the sign-in round trip.
type loginDoneMsg struct {
	account config.Account
	key     string
	err     error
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

	return safeCmd(func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		client := mihaniapi.NewClient(siteBaseURL())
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
		return loginDoneMsg{
			account: config.Account{
				Email: account.Email, Plan: account.Plan, UserID: account.ID,
				KeyID: key.ID, SignedIn: time.Now(), Session: account.Session,
			},
			key: key.Key,
		}
	})
}

// siteBaseURL is the Mihani site the sign-in flow talks to. It is a var so a
// test can point it at a local stub; MIHANI_SITE overrides it in the field.
var siteBaseURL = func() string {
	if v := strings.TrimSpace(os.Getenv("MIHANI_SITE")); v != "" {
		return strings.TrimRight(v, "/")
	}
	return config.SiteBaseURL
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
		m.loginField = 0
		m.loginInput.Focus()
		return nil
	}
	if err := m.cfg.SignIn(x.account, x.key); err != nil {
		m.loginError = "signed in, but the key could not be saved: " + err.Error()
		m.loginOpen = true
		return nil
	}
	// The user signed in on purpose: make the Mihani provider active.
	m.cfg.CurrentProvider = config.BuiltinPrimary
	if model := m.cfg.ModelFor(config.BuiltinPrimary); model != "" {
		m.cfg.CurrentModel = model
	}
	m.syncAgentCfg()
	m.closeLogin()
	m.appendBlock(&block{kind: blockInfo, content: fmt.Sprintf(
		"signed in as %s · %s plan\nAPI key created and saved locally (never sent anywhere except the Mihani API).\nThe status bar shows your weekly usage; /usage prints the full quota.",
		x.account.Email, planLabel(x.account.Plan))})
	m.refreshUsage()
	m.relayout()
	return nil
}

func (m *Model) loginView() string {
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
				// Password: render the live composer value masked, so typing is
				// visible (as dots) without ever echoing the characters.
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
			"Use your account from "+config.SiteBaseURL+"\nPlus and above include API access. The CLI creates a\npersonal key and stores it only on this machine."),
		"",
		strings.Join(rows, "\n"),
	)

	status := lipgloss.NewStyle().Foreground(colFaint).Render("enter sign in · tab next field · esc cancel")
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

// usageDoneMsg carries the refreshed weekly quota.
type usageDoneMsg struct {
	quota mihaniapi.Quota
	err   error
}

// refreshUsageCmd pulls the signed-in account's weekly quota in the background.
func (m *Model) refreshUsageCmd() tea.Cmd {
	a := m.cfg.BuiltinAccount()
	if a == nil || a.Session == "" {
		return nil
	}
	session := a.Session
	return safeCmd(func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		client := mihaniapi.NewClient(siteBaseURL())
		client.UseSession(session)
		quota, err := client.Credits(ctx)
		return usageDoneMsg{quota: quota, err: err}
	})
}

func (m *Model) finishUsage(x usageDoneMsg) tea.Cmd {
	if x.err != nil {
		// A usage refresh failure is not worth an error block: the meter keeps
		// its last known value and the user is not interrupted.
		return nil
	}
	m.quota = x.quota
	m.quotaKnown = true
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

// usageReport renders the full quota for /usage.
func (m *Model) usageReport() string {
	var b strings.Builder
	a := m.cfg.BuiltinAccount()
	if !m.cfg.SignedIn() || a == nil {
		b.WriteString("Not signed in to Mihani.\nRun /login to authorize this CLI with your Mihani site account (Plus or higher includes API access).")
		return b.String()
	}
	fmt.Fprintf(&b, "Mihani account: %s · %s plan\n", firstNonEmptyStr(a.Email, "signed in"), planLabel(a.Plan))
	if m.quotaKnown && m.quota.Limit > 0 {
		pct := m.quota.Percent()
		fmt.Fprintf(&b, "Weekly usage: %s / %s tokens (%.0f%%)\n", formatCount(m.quota.Used), formatCount(m.quota.Limit), pct)
		if reset := m.quota.Reset(); !reset.IsZero() {
			fmt.Fprintf(&b, "Refills: %s (in %s)\n", reset.Local().Format("Mon 15:04"), time.Until(reset).Round(time.Minute))
		}
		b.WriteString(usageBar(pct) + "\n")
	} else if m.quotaKnown {
		// A limit of zero means the plan publishes no cap.
		b.WriteString("Weekly usage: this plan does not publish a token cap.\n")
	} else {
		b.WriteString("Weekly usage: not fetched yet (the site did not report it).\n")
	}
	fmt.Fprintf(&b, "API endpoint: %s\n", config.APIBaseURL)
	b.WriteString("Manage keys and billing at " + mihaniapi.LoginPage)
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
