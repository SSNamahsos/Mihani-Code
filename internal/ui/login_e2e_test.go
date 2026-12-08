package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// mihaniSiteStub is a minimal stand-in for the Mihani site: login sets a
// session cookie, /api/auth/me reports the account, /api/ai/keys reuses an
// existing key, and /api/ai/credits reports the weekly bucket.
func mihaniSiteStub(t *testing.T, plan string) *httptest.Server {
	t.Helper()
	const session = "sess-e2e"
	mux := http.NewServeMux()
	mux.HandleFunc("/api/auth/login", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["email"] != "user@gmail.com" || body["password"] != "secret123" {
			w.WriteHeader(401)
			_, _ = w.Write([]byte(`{"error":"invalid_credentials"}`))
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "mc_session", Value: session, Path: "/"})
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	mux.HandleFunc("/api/auth/me", func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie("mc_session")
		if err != nil || c.Value != session {
			_, _ = w.Write([]byte(`{"user":null}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"user": map[string]any{"email": "user@gmail.com", "plan": plan, "id": 7},
		})
	})
	mux.HandleFunc("/api/ai/keys", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			if c, err := r.Cookie("mc_session"); err != nil || c.Value != session {
				w.WriteHeader(401)
				_, _ = w.Write([]byte(`{"error":"login_required"}`))
				return
			}
			_, _ = w.Write([]byte(`{"ok":true,"key":"mc-e2e-created-key-123456","id":"k1"}`))
			return
		}
		_, _ = w.Write([]byte(`{"models":["test-model"],"keys":[]}`))
	})
	mux.HandleFunc("/api/ai/credits", func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie("mc_session"); err != nil || c.Value != session {
			w.WriteHeader(401)
			_, _ = w.Write([]byte(`{"error":"login_required"}`))
			return
		}
		reset := time.Now().Add(48 * time.Hour).UnixMilli()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"credits": map[string]any{"monthly": map[string]any{"used": 300000, "limit": 1500000, "resetAt": reset}},
		})
	})
	mux.HandleFunc("/api/v1/models", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"Mihani/Mihani auto"},{"id":"Mihani/claude sonnet 5.5"}]}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// The whole browser sign-in flow driven through the real program:
// /login opens the browser auth URL on iran.ai.mihani-circle.ir with a local
// loopback callback; once the callback arrives with the session, the CLI
// fetches plan, weekly usage, API key, and live account models automatically.
func TestE2ELoginFlow(t *testing.T) {
	site := mihaniSiteStub(t, "plus")
	oldSite, oldAI, oldAPI := siteBaseURL, aiSiteBaseURL, apiBaseURL
	siteBaseURL = func() string { return site.URL }
	aiSiteBaseURL = func() string { return site.URL }
	apiBaseURL = func() string { return site.URL + "/api/v1" }
	t.Cleanup(func() {
		siteBaseURL = oldSite
		aiSiteBaseURL = oldAI
		apiBaseURL = oldAPI
	})

	browserURLCh := make(chan string, 1)
	oldOpen := openBrowserFn
	openBrowserFn = func(u string) error {
		select {
		case browserURLCh <- u:
		default:
		}
		return nil
	}
	t.Cleanup(func() { openBrowserFn = oldOpen })

	d := newE2E(t, 110, 34)
	defer d.quit()

	d.waitFor("first frame", func(s string) bool { return strings.TrimSpace(stripANSI(s)) != "" })

	d.send("/login")
	time.Sleep(120 * time.Millisecond)
	d.send("\r")
	d.waitFor("browser login modal", func(s string) bool {
		plain := stripANSI(s)
		return strings.Contains(plain, "Sign in to Mihani") && strings.Contains(plain, "Browser")
	})

	// Simulate the browser completing login and redirecting back to cli_callback.
	var authURL string
	select {
	case authURL = <-browserURLCh:
	case <-time.After(3 * time.Second):
		t.Fatal("browser login URL was not opened")
	}
	parsed, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	cb := parsed.Query().Get("cli_callback")
	state := parsed.Query().Get("state")
	resp, err := http.Get(cb + "?state=" + url.QueryEscape(state) + "&session=sess-e2e")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	d.waitForState("signed in", func(p probeResult) bool {
		return strings.Contains(p.blockText, "signed in as user@gmail.com")
	})
	d.waitForState("turn gated off", func(p probeResult) bool { return !p.busy })

	// The status bar/usage must reflect the site's quota and plan.
	d.waitFor("usage meter", func(s string) bool {
		plain := stripANSI(s)
		return strings.Contains(plain, "20%") && strings.Contains(plain, "Plus")
	})
	d.requireNotEmpty("after login")

	// /usage prints the account, plan and quota.
	d.send("/usage")
	time.Sleep(150 * time.Millisecond)
	d.send("\r")
	d.waitFor("usage report", func(s string) bool {
		plain := stripANSI(s)
		return strings.Contains(plain, "user@gmail.com") && strings.Contains(plain, "Plus")
	})
}

// Switching to email/password fallback with a wrong password keeps the user in
// the form with a readable message and does not crash or sign them in.
func TestE2ELoginRejectsWrongPassword(t *testing.T) {
	site := mihaniSiteStub(t, "plus")
	oldSite, oldAI, oldAPI := siteBaseURL, aiSiteBaseURL, apiBaseURL
	siteBaseURL = func() string { return site.URL }
	aiSiteBaseURL = func() string { return site.URL }
	apiBaseURL = func() string { return site.URL + "/api/v1" }
	t.Cleanup(func() {
		siteBaseURL = oldSite
		aiSiteBaseURL = oldAI
		apiBaseURL = oldAPI
	})

	d := newE2E(t, 110, 34)
	defer d.quit()

	d.waitFor("first frame", func(s string) bool { return strings.TrimSpace(stripANSI(s)) != "" })
	d.send("/login")
	time.Sleep(120 * time.Millisecond)
	d.send("\r")
	d.waitFor("login modal", func(s string) bool {
		return strings.Contains(stripANSI(s), "Sign in to Mihani")
	})

	// Press 'e' to switch from browser mode to email/password mode.
	d.send("e")
	d.waitFor("password form", func(s string) bool {
		return strings.Contains(stripANSI(s), "Password")
	})

	d.typeText("user@gmail.com")
	d.send("\t")
	time.Sleep(100 * time.Millisecond)
	d.typeText("wrongpass")
	d.send("\r")

	d.waitFor("error shown", func(s string) bool {
		return strings.Contains(stripANSI(s), "wrong email or password")
	})
	// The form stays usable: the app is still alive and responsive.
	d.requireNotEmpty("after failed login")
	d.waitForState("not busy", func(p probeResult) bool { return !p.busy })
}

// A dangerous tool must not wedge the turn when no approval UI is reachable.
// This was a real "the agent stops after using a tool" hang: the agent blocked
// forever on an answer channel nobody would ever write to.
func TestApprovalNeverDeadlocksWithoutUI(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	approve := approvalFunc(nil, false, "build", ctx)
	done := make(chan bool, 1)
	go func() { done <- approve("Mihani_Bash", nil) }()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("a missing UI must not auto-approve a dangerous tool")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("approval deadlocked without a UI")
	}

	// Auto-approve (Mihani Mode) still works without a UI.
	if !approvalFunc(nil, true, "build", ctx)("Mihani_Bash", nil) {
		t.Fatal("Mihani Mode should approve without a UI")
	}

	// Read-only modes block mutating tools without ever asking.
	block := approvalFunc(nil, false, "plan", ctx)
	for _, name := range []string{"Mihani_Write_File", "Mihani_Edit_File", "Mihani_Delete_File", "Mihani_Bash"} {
		if block(name, nil) {
			t.Fatalf("%s must be blocked in plan mode", name)
		}
	}
}
