// Package mihaniapi talks to the Mihani site (Mihani Circle) for everything
// that is not a chat completion: signing in, creating the user's API key,
// reading their plan and their weekly usage, and listing the live model
// catalogue.
//
// The site exposes two surfaces and they authenticate differently:
//
//	/api/auth/*   the account session (HttpOnly cookie)
//	/api/ai/*     account-scoped key + usage management (same cookie)
//	/api/v1/*     the OpenAI-compatible API (Bearer key)
//
// This package owns the first two. Chat requests still go through the agent,
// which only needs the Bearer key produced by SignIn.
package mihaniapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/SSNamahsos/Mihani-Code/internal/config"
)

// Client is a site-session client. It keeps the login cookie in its jar so
// successive calls act as the signed-in user.
type Client struct {
	BaseURL string // site root, e.g. https://iran.mihani-circle.ir
	HTTP    *http.Client
}

// NewClient builds a client with a cookie jar and sane timeouts. baseURL may
// be empty to use the shipped site.
func NewClient(baseURL string) *Client {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = config.SiteBaseURL
	}
	jar, _ := cookiejar.New(nil)
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		HTTP: &http.Client{
			Jar:     jar,
			Timeout: 30 * time.Second,
		},
	}
}

// Account is the signed-in user as the site describes them.
type Account struct {
	Email    string `json:"email"`
	Plan     string `json:"plan"`
	ID       string `json:"id"`
	Session  string `json:"-"` // mc_session cookie captured after sign-in
	Quota    Quota  `json:"-"` // populated when /api/auth/me embeds credits.monthly
	HasQuota bool   `json:"-"`
}

// APIKey is one key from /api/ai/keys.
type APIKey struct {
	ID     string `json:"id"`
	Key    string `json:"key"`
	Label  string `json:"label"`
	Active *bool  `json:"active,omitempty"`
}

// IsActive reports whether the key is usable (missing active flag means active).
func (k APIKey) IsActive() bool {
	if strings.TrimSpace(k.Key) == "" {
		return false
	}
	return k.Active == nil || *k.Active
}

// Plan is one entry from /api/billing.
type Plan struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	PriceToman   int    `json:"priceToman"`
	WeeklyTokens int    `json:"weeklyTokens"`
}

// Quota is the weekly usage bucket from /api/ai/credits.
type Quota struct {
	Used    int   `json:"used"`
	Limit   int   `json:"limit"`
	ResetAt int64 `json:"resetAt"` // unix milliseconds
}

// Percent returns used/limit as 0-100, or 0 when no limit is reported.
func (q Quota) Percent() float64 {
	if q.Limit <= 0 {
		return 0
	}
	pct := float64(q.Used) / float64(q.Limit) * 100
	if pct < 0 {
		return 0
	}
	if pct > 100 {
		return 100
	}
	return pct
}

// Reset returns when the quota refills, or the zero time when unknown.
func (q Quota) Reset() time.Time {
	if q.ResetAt <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(q.ResetAt)
}

// Status is everything the CLI needs to describe the signed-in state.
type Status struct {
	Account  Account
	Quota    Quota
	HasQuota bool
}

// apiError is the site's error envelope, with a plain-language fallback.
type apiError struct {
	Status  int
	Code    string
	Message string
}

func (e *apiError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Code != "" {
		return e.Code
	}
	return "the Mihani site returned HTTP " + fmt.Sprint(e.Status)
}

// IsAuthError reports whether err means "not signed in / session expired".
// Bad credentials are NOT this: that is a login failure the user can fix by
// retyping, whereas a session error sends the caller back through /login.
func IsAuthError(err error) bool {
	var ae *apiError
	if !errors.As(err, &ae) {
		return false
	}
	// Anything with a specific, actionable code is not a session problem.
	switch aesafe(ae.Code) {
	case "login_required", "unauthorized", "session_expired":
		return true
	}
	if ae.Code != "" {
		return false
	}
	return ae.Status == 401 || ae.Status == 403
}

func aesafe(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// do performs a request and decodes a JSON body into out (which may be nil).
func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Mihani-Code/1.6.0")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return unreachableError(err)
	}
	defer resp.Body.Close()
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if readErr != nil {
		return fmt.Errorf("the Mihani site closed the connection early")
	}
	if resp.StatusCode >= 300 {
		return parseError(resp.StatusCode, data)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("the Mihani site sent an unexpected response — it is probably under maintenance")
		}
	}
	return nil
}

// unreachableError is the one message the CLI ever shows for a transport
// failure. It is deliberately free of dial errors, IP addresses and ports:
// those read as noise (or as a crash) to the person using the terminal.
func unreachableError(err error) error {
	reason := "could not reach the Mihani site — check your connection and try again"
	var ue *url.Error
	if errors.As(err, &ue) && ue.Timeout() {
		reason = "the Mihani site took too long to answer — check your connection and try again"
	}
	return &apiError{Status: 0, Code: "network", Message: reason}
}

// unwrapURLError is kept for internal detail; it is never shown to the user.
func unwrapURLError(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		if ue.Timeout() {
			return "timed out"
		}
		return ue.Err.Error()
	}
	return err.Error()
}

// parseError turns a non-2xx body into an apiError with a readable message.
func parseError(status int, data []byte) error {
	var payload struct {
		Error  string `json:"error"`
		OK     bool   `json:"ok"`
		Reason string `json:"reason"`
	}
	_ = json.Unmarshal(data, &payload)
	code := strings.TrimSpace(payload.Error)
	msg := ""
	switch code {
	case "invalid_credentials":
		msg = "wrong email or password. If you sign in to Mihani with Google, add a password on the site first (" + LoginPage + ")"
	case "gmail_required":
		msg = "that is not a Gmail address — the site accepts @gmail.com accounts only (or sign in with Google on the site)"
	case "email_taken":
		msg = "that email is already registered"
	case "weak_password":
		msg = "the password must be at least 6 characters"
	case "invalid_email":
		msg = "that is not a valid email address"
	case "password_disabled":
		msg = "password sign-in is disabled by the site — use Google sign-in on the site instead"
	case "banned":
		msg = "this account is blocked"
		if payload.Reason != "" {
			msg += ": " + payload.Reason
		}
	case "login_required", "unauthorized":
		msg = "not signed in — run /login"
	case "too_many_attempts", "rate_limited":
		msg = "too many attempts — wait a few minutes and try again"
	case "label_required":
		msg = "the key needs a name"
	case "banned_network", "network_limit":
		msg = "this network cannot sign in right now — try again later"
	case "device_limit":
		msg = "this device already has the maximum number of accounts — sign in with the existing one"
	case "captcha_required", "captcha_failed":
		msg = "the site requires a browser challenge for that request — sign in on the website once, then run /login again"
	}
	return &apiError{Status: status, Code: code, Message: msg}
}

// Me returns the signed-in account, or nil when the session is not valid.
// It also captures credits.monthly when the site embeds usage in /api/auth/me
// (as iran.ai.mihani-circle.ir does).
func (c *Client) Me(ctx context.Context) (*Account, error) {
	var payload struct {
		User *struct {
			Email   string `json:"email"`
			Plan    string `json:"plan"`
			ID      any    `json:"id"`
			Credits *struct {
				Monthly Quota `json:"monthly"`
			} `json:"credits"`
		} `json:"user"`
		Credits *struct {
			Monthly Quota `json:"monthly"`
		} `json:"credits"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/auth/me", nil, &payload); err != nil {
		return nil, err
	}
	if payload.User == nil || payload.User.Email == "" {
		return nil, nil
	}
	acct := &Account{
		Email: payload.User.Email,
		Plan:  strings.ToLower(payload.User.Plan),
		ID:    fmt.Sprint(payload.User.ID),
	}
	if payload.User.Credits != nil && payload.User.Credits.Monthly.Limit > 0 {
		acct.Quota = payload.User.Credits.Monthly
		acct.HasQuota = true
	} else if payload.Credits != nil && payload.Credits.Monthly.Limit > 0 {
		acct.Quota = payload.Credits.Monthly
		acct.HasQuota = true
	}
	return acct, nil
}

// SignIn logs in with email + password and returns the account. The session
// cookie stays in the client's jar for the following calls.
func (c *Client) SignIn(ctx context.Context, email, password string) (*Account, error) {
	email = strings.TrimSpace(email)
	if email == "" || password == "" {
		return nil, errors.New("email and password are required")
	}
	if err := c.do(ctx, http.MethodPost, "/api/auth/login", map[string]any{
		"email":    email,
		"password": password,
		// The site takes a device fingerprint with the credentials: it counts
		// how many accounts one device opens. A stable value keeps this machine
		// recognised as one device instead of looking new on every launch.
		"fp": deviceFingerprint(),
	}, nil); err != nil {
		return nil, err
	}
	account, err := c.Me(ctx)
	if err != nil {
		return nil, err
	}
	if account == nil {
		return nil, errors.New("the site accepted the login but no account came back — try again")
	}
	account.Email = firstNonEmpty(account.Email, email)
	account.Session = c.SessionCookie()
	return account, nil
}

// SessionCookie returns the mc_session cookie value the site set, or "".
// It is what the account-scoped endpoints (credits) authenticate with.
func (c *Client) SessionCookie() string {
	u, err := url.Parse(c.BaseURL)
	if err != nil {
		return ""
	}
	for _, cookie := range c.HTTP.Jar.Cookies(u) {
		if cookie.Name == "mc_session" {
			return cookie.Value
		}
	}
	return ""
}

// UseSession seeds the cookie jar from a stored session value, so a later
// Credits call authenticates without a fresh password round trip.
func (c *Client) UseSession(value string) {
	value = strings.TrimSpace(value)
	if value == "" {
		return
	}
	u, err := url.Parse(c.BaseURL)
	if err != nil {
		return
	}
	c.HTTP.Jar.SetCookies(u, []*http.Cookie{{
		Name:   "mc_session",
		Value:  value,
		Path:   "/",
		Domain: u.Hostname(),
	}})
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// Keys lists the API keys already on the account.
func (c *Client) Keys(ctx context.Context) ([]APIKey, error) {
	var payload struct {
		Keys []APIKey `json:"keys"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/ai/keys", nil, &payload); err != nil {
		return nil, err
	}
	return payload.Keys, nil
}

// CreateKey makes a new API key for the signed-in account.
func (c *Client) CreateKey(ctx context.Context, label string) (APIKey, error) {
	if strings.TrimSpace(label) == "" {
		label = "Mihani Code CLI"
	}
	var payload struct {
		OK  bool   `json:"ok"`
		Key string `json:"key"`
		ID  string `json:"id"`
	}
	if err := c.do(ctx, http.MethodPost, "/api/ai/keys", map[string]any{"label": label}, &payload); err != nil {
		return APIKey{}, err
	}
	if payload.Key == "" {
		return APIKey{}, errors.New("the site did not return an API key — your plan may not include API access")
	}
	return APIKey{ID: payload.ID, Key: payload.Key, Label: label}, nil
}

// ResolveActiveKey checks the account's live key list on /api/ai/keys.
// If preferredKey is already present and active on this host, it is kept;
// otherwise the first active key (preferring a "Mihani Code CLI" key) is
// returned so a stale/unrecognized callback key never causes 401s.
func (c *Client) ResolveActiveKey(ctx context.Context, preferredKey string) (APIKey, bool) {
	keys, err := c.Keys(ctx)
	if err != nil || len(keys) == 0 {
		return APIKey{}, false
	}
	preferredKey = strings.TrimSpace(preferredKey)
	var first, cliLabeled *APIKey
	for i := range keys {
		k := keys[i]
		if !k.IsActive() {
			continue
		}
		if preferredKey != "" && k.Key == preferredKey {
			return k, true
		}
		if first == nil {
			cp := k
			first = &cp
		}
		if cliLabeled == nil && strings.EqualFold(strings.TrimSpace(k.Label), "Mihani Code CLI") {
			cp := k
			cliLabeled = &cp
		}
	}
	if cliLabeled != nil {
		return *cliLabeled, true
	}
	if first != nil {
		return *first, true
	}
	return APIKey{}, false
}

// EnsureKey returns a usable API key, reusing an existing one when the account
// already has one and creating it otherwise.
func (c *Client) EnsureKey(ctx context.Context) (APIKey, error) {
	if k, ok := c.ResolveActiveKey(ctx, ""); ok {
		return k, nil
	}
	return c.CreateKey(ctx, "Mihani Code CLI")
}

// Credits returns the weekly usage bucket for the signed-in account.
// It checks /api/ai/credits first and falls back to /api/auth/me (used by
// iran.ai.mihani-circle.ir, where credits are embedded inside user.credits).
func (c *Client) Credits(ctx context.Context) (Quota, error) {
	var payload struct {
		Credits struct {
			Monthly Quota `json:"monthly"`
		} `json:"credits"`
	}
	err := c.do(ctx, http.MethodGet, "/api/ai/credits", nil, &payload)
	if err == nil && (payload.Credits.Monthly.Limit > 0 || payload.Credits.Monthly.Used > 0) {
		return payload.Credits.Monthly, nil
	}
	// Fallback: iran.ai.mihani-circle.ir exposes user.credits.monthly on /api/auth/me.
	if acct, meErr := c.Me(ctx); meErr == nil && acct != nil && acct.HasQuota {
		return acct.Quota, nil
	}
	if err != nil {
		return Quota{}, err
	}
	return payload.Credits.Monthly, nil
}

// Plans lists the site's plan catalogue (public endpoint).
func (c *Client) Plans(ctx context.Context) ([]Plan, error) {
	var payload struct {
		Plans []Plan `json:"plans"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/billing", nil, &payload); err != nil {
		return nil, err
	}
	return payload.Plans, nil
}

// Status gathers the account and usage. It checks the embedded credits in
// /api/auth/me first, then /api/ai/credits if needed.
func (c *Client) Status(ctx context.Context) (Status, error) {
	account, err := c.Me(ctx)
	if err != nil {
		return Status{}, err
	}
	if account == nil {
		return Status{}, &apiError{Status: 401, Code: "login_required", Message: "not signed in — run /login"}
	}
	st := Status{Account: *account, Quota: account.Quota, HasQuota: account.HasQuota}
	if !st.HasQuota {
		if quota, qErr := c.Credits(ctx); qErr == nil {
			st.Quota = quota
			st.HasQuota = quota.Limit > 0
		}
	}
	return st, nil
}

// StatusAcrossSites checks the AI web app (iran.ai.mihani-circle.ir) and the
// main site (iran.mihani-circle.ir) with the same session cookie so account
// plan and weekly usage are retrieved reliably regardless of which host serves
// /api/auth/me vs /api/ai/credits.
func StatusAcrossSites(ctx context.Context, primarySite, fallbackSite, session string) (Status, error) {
	if strings.TrimSpace(session) == "" {
		return Status{}, &apiError{Status: 401, Code: "login_required", Message: "not signed in — run /login"}
	}
	sites := []string{}
	if s := strings.TrimRight(strings.TrimSpace(primarySite), "/"); s != "" {
		sites = append(sites, s)
	}
	if s := strings.TrimRight(strings.TrimSpace(fallbackSite), "/"); s != "" && (len(sites) == 0 || sites[0] != s) {
		sites = append(sites, s)
	}
	var (
		best    Status
		hasAcct bool
		lastErr error
	)
	for _, base := range sites {
		cl := NewClient(base)
		cl.UseSession(session)
		st, err := cl.Status(ctx)
		if err != nil {
			lastErr = err
			continue
		}
		if !hasAcct {
			best = st
			hasAcct = true
		} else {
			if best.Account.Email == "" {
				best.Account.Email = st.Account.Email
			}
			if best.Account.Plan == "" {
				best.Account.Plan = st.Account.Plan
			}
			if best.Account.ID == "" {
				best.Account.ID = st.Account.ID
			}
			if !best.HasQuota && st.HasQuota {
				best.Quota = st.Quota
				best.HasQuota = true
			}
		}
		if hasAcct && best.HasQuota {
			break
		}
	}
	if hasAcct {
		best.Account.Session = session
		return best, nil
	}
	if lastErr != nil {
		return Status{}, lastErr
	}
	return Status{}, &apiError{Status: 401, Code: "login_required", Message: "not signed in — run /login"}
}

// Models lists model ids the API serves (public endpoint).
func Models(ctx context.Context, apiBase, apiKey string) ([]string, error) {
	if strings.TrimSpace(apiBase) == "" {
		apiBase = config.APIBaseURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(apiBase, "/")+"/models", nil)
	if err != nil {
		return nil, err
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	req.Header.Set("User-Agent", "Mihani-Code/1.6.0")
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not reach the Mihani API — check your connection")
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		return nil, parseError(resp.StatusCode, data)
	}
	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, fmt.Errorf("the Mihani API sent an unexpected model list")
	}
	out := make([]string, 0, len(payload.Data))
	seen := make(map[string]bool, len(payload.Data))
	hasMihaniPrefix := false
	for _, m := range payload.Data {
		id := strings.TrimSpace(m.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if strings.HasPrefix(id, "Mihani/") {
			hasMihaniPrefix = true
		}
		out = append(out, id)
	}
	if hasMihaniPrefix && strings.Contains(strings.ToLower(apiBase), "mihani-circle.ir") {
		filtered := make([]string, 0, len(out))
		for _, id := range out {
			if strings.HasPrefix(id, "Mihani/") {
				filtered = append(filtered, id)
			}
		}
		if len(filtered) > 0 {
			return filtered, nil
		}
	}
	return out, nil
}

// LoginPage is the browser sign-in site (iran.ai.mihani-circle.ir).
const LoginPage = config.AISiteBaseURL

// KeysPage is the API keys & billing page on the main Mihani Circle site.
const KeysPage = config.SiteBaseURL + "/ai.html"

// deviceFingerprint returns a stable, non-identifying id for this machine, in
// the same shape the site's browser script produces (32 lowercase hex chars).
// It is derived from the hostname and OS only — no hardware serials, no user
// data — and it is only ever sent as the site's own `fp` field.
func deviceFingerprint() string {
	host, _ := os.Hostname()
	seed := runtime.GOOS + "|" + runtime.GOARCH + "|" + strings.ToLower(host)
	sum := sha256.Sum256([]byte("mihani-code-device|" + seed))
	return hex.EncodeToString(sum[:16])
}
