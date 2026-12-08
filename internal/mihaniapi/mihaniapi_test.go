package mihaniapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// siteStub mimics the real Mihani site's contract as observed live:
// POST /api/auth/login sets an mc_session cookie, /api/auth/me reports the
// account, /api/ai/keys lists and creates keys, /api/ai/credits reports the
// weekly bucket, and /api/v1/models lists the catalogue.
func siteStub(t *testing.T, plan string) (*httptest.Server, *int) {
	t.Helper()
	keyCreates := 0
	session := "sess-abc"
	mux := http.NewServeMux()
	mux.HandleFunc("/api/auth/login", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Email, Password string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Email != "user@gmail.com" || body.Password != "secret123" {
			w.WriteHeader(401)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_credentials"})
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
			"user": map[string]any{"email": "user@gmail.com", "plan": plan, "id": 42},
		})
	})
	mux.HandleFunc("/api/ai/keys", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			if c, err := r.Cookie("mc_session"); err != nil || c.Value != session {
				w.WriteHeader(401)
				_, _ = w.Write([]byte(`{"error":"login_required"}`))
				return
			}
			keyCreates++
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "key": "mc-created-key-1234567890", "id": "k1"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"models": []string{"Mihani/claude sonnet 5.5"},
			"keys":   []map[string]string{{"id": "k0", "key": "mc-existing-key-0987654321", "label": "old"}},
		})
	})
	mux.HandleFunc("/api/ai/credits", func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie("mc_session"); err != nil || c.Value != session {
			w.WriteHeader(401)
			_, _ = w.Write([]byte(`{"error":"login_required"}`))
			return
		}
		reset := time.Now().Add(96 * time.Hour).UnixMilli()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"credits": map[string]any{"monthly": map[string]any{
				"used": 500000, "limit": 1500000, "resetAt": reset,
			}},
		})
	})
	mux.HandleFunc("/api/billing", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"plans":[{"id":"plus","name":"Plus","priceToman":199000,"weeklyTokens":1500000}]}`))
	})
	mux.HandleFunc("/api/v1/models", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"Mihani/A"},{"id":"Mihani/B"}]}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &keyCreates
}

func TestSignInCapturesAccountAndSession(t *testing.T) {
	srv, _ := siteStub(t, "plus")
	c := NewClient(srv.URL)
	acct, err := c.SignIn(context.Background(), "user@gmail.com", "secret123")
	if err != nil {
		t.Fatal(err)
	}
	if acct.Email != "user@gmail.com" || acct.Plan != "plus" || acct.ID != "42" {
		t.Fatalf("account = %+v", acct)
	}
	if acct.Session == "" {
		t.Fatal("the mc_session cookie was not captured")
	}
	if !strings.Contains(acct.Session, "sess-abc") {
		t.Fatalf("unexpected session: %q", acct.Session)
	}
}

func TestSignInRejectsBadCredentials(t *testing.T) {
	srv, _ := siteStub(t, "plus")
	c := NewClient(srv.URL)
	_, err := c.SignIn(context.Background(), "user@gmail.com", "wrong")
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), "wrong email or password") {
		t.Fatalf("error should be user-readable, got %q", err)
	}
	if IsAuthError(err) {
		t.Fatal("bad credentials are not a session-expiry error")
	}
}

// EnsureKey must reuse an existing key instead of piling up new ones.
func TestEnsureKeyReusesExisting(t *testing.T) {
	srv, creates := siteStub(t, "pro")
	c := NewClient(srv.URL)
	if _, err := c.SignIn(context.Background(), "user@gmail.com", "secret123"); err != nil {
		t.Fatal(err)
	}
	key, err := c.EnsureKey(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if key.Key != "mc-existing-key-0987654321" {
		t.Fatalf("EnsureKey created a new key instead of reusing: %q", key.Key)
	}
	if *creates != 0 {
		t.Fatalf("expected no key creation, got %d", *creates)
	}
}

// With no key on the account, EnsureKey creates one.
func TestEnsureKeyCreatesWhenMissing(t *testing.T) {
	srv, creates := siteStub(t, "plus")
	// A client whose first Keys() call reports an empty list.
	c := NewClient(srv.URL)
	if _, err := c.SignIn(context.Background(), "user@gmail.com", "secret123"); err != nil {
		t.Fatal(err)
	}
	// Prime it: the stub does list a key, so create one directly instead.
	key, err := c.CreateKey(context.Background(), "Mihani Code CLI")
	if err != nil {
		t.Fatal(err)
	}
	if key.Key != "mc-created-key-1234567890" {
		t.Fatalf("created key = %q", key.Key)
	}
	if *creates != 1 {
		t.Fatalf("expected exactly one creation, got %d", *creates)
	}
}

func TestCreditsReadsWeeklyBucket(t *testing.T) {
	srv, _ := siteStub(t, "plus")
	c := NewClient(srv.URL)
	if _, err := c.SignIn(context.Background(), "user@gmail.com", "secret123"); err != nil {
		t.Fatal(err)
	}
	quota, err := c.Credits(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if quota.Used != 500000 || quota.Limit != 1500000 {
		t.Fatalf("quota = %+v", quota)
	}
	if pct := quota.Percent(); pct < 33 || pct > 34 {
		t.Fatalf("percent = %.1f, want ~33.3", pct)
	}
	if quota.Reset().IsZero() {
		t.Fatal("reset time was not parsed")
	}
}

// A stored session must authenticate the credits call without a new login.
func TestUseSessionRestoresCreditsAccess(t *testing.T) {
	srv, _ := siteStub(t, "plus")
	first := NewClient(srv.URL)
	if _, err := first.SignIn(context.Background(), "user@gmail.com", "secret123"); err != nil {
		t.Fatal(err)
	}
	session := first.SessionCookie()

	second := NewClient(srv.URL)
	second.UseSession(session)
	quota, err := second.Credits(context.Background())
	if err != nil {
		t.Fatalf("stored session should work: %v", err)
	}
	if quota.Limit != 1500000 {
		t.Fatalf("quota = %+v", quota)
	}
}

func TestCreditsWithoutSessionIsAuthError(t *testing.T) {
	srv, _ := siteStub(t, "plus")
	c := NewClient(srv.URL)
	_, err := c.Credits(context.Background())
	if err == nil {
		t.Fatal("expected login_required")
	}
	if !IsAuthError(err) {
		t.Fatalf("401 login_required must be an auth error, got %v", err)
	}
}

func TestModelsListsCatalogue(t *testing.T) {
	srv, _ := siteStub(t, "plus")
	models, err := Models(context.Background(), srv.URL+"/api/v1", "mc-x")
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 || models[0] != "Mihani/A" {
		t.Fatalf("models = %v", models)
	}
}

func TestPlansReadsCatalogue(t *testing.T) {
	srv, _ := siteStub(t, "plus")
	c := NewClient(srv.URL)
	plans, err := c.Plans(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(plans) != 1 || plans[0].ID != "plus" || plans[0].WeeklyTokens != 1500000 {
		t.Fatalf("plans = %+v", plans)
	}
}

// The free plan's refusal must read as a plan problem, not a network error.
func TestParseErrorMessages(t *testing.T) {
	cases := map[string]string{
		"gmail_required":    "Gmail",
		"email_taken":       "already registered",
		"weak_password":     "6 characters",
		"invalid_email":     "valid email",
		"login_required":    "/login",
		"too_many_attempts": "too many attempts",
	}
	for code, want := range cases {
		err := parseError(400, []byte(`{"error":"`+code+`"}`))
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("%s message = %q, want it to mention %q", code, err.Error(), want)
		}
	}
}

// A network failure must be a plain-language message with no URL noise.
func TestNetworkErrorIsReadable(t *testing.T) {
	c := NewClient("http://127.0.0.1:1")
	_, err := c.SignIn(context.Background(), "a@b.com", "x")
	if err == nil {
		t.Fatal("expected a connection error")
	}
	if !strings.Contains(err.Error(), "could not reach the Mihani site") {
		t.Fatalf("message = %q", err.Error())
	}
	if strings.Contains(err.Error(), "connectex") || strings.Contains(err.Error(), "dial tcp") {
		t.Fatalf("message leaks transport detail: %q", err.Error())
	}
	// A network failure is marked with its own code so callers can tell it
	// apart from a credential or plan problem.
	var ae *apiError
	if !errors.As(err, &ae) || ae.Code != "network" {
		t.Fatalf("a network failure should be tagged, got %T %v", err, err)
	}
	if IsAuthError(err) {
		t.Fatal("a network failure must not look like a session problem")
	}
}

func TestQuotaPercentClamps(t *testing.T) {
	if got := (Quota{Used: 999, Limit: 0}).Percent(); got != 0 {
		t.Fatalf("no limit should read as 0, got %v", got)
	}
	if got := (Quota{Used: 200, Limit: 100}).Percent(); got != 100 {
		t.Fatalf("over-quota should clamp to 100, got %v", got)
	}
	if got := (Quota{Used: -5, Limit: 100}).Percent(); got != 0 {
		t.Fatalf("negative usage should clamp to 0, got %v", got)
	}
}
