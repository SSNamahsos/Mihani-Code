package mihaniapi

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

func TestBrowserAuthLoopbackCallbackAndStateCheck(t *testing.T) {
	srv, err := StartBrowserAuth("https://iran.ai.mihani-circle.ir")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	if !strings.HasPrefix(srv.AuthURL, "https://iran.ai.mihani-circle.ir/?cli_callback=") {
		t.Fatalf("unexpected AuthURL: %q", srv.AuthURL)
	}

	// Wrong state must be rejected with 403.
	resp, err := http.Get(srv.CallbackURL + "?state=wrong&session=abc")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("wrong state status = %d, want 403", resp.StatusCode)
	}

	// Valid state delivers payload over Result channel.
	u := srv.CallbackURL + "?state=" + url.QueryEscape(srv.State) + "&session=sess-browser-1&key=mc-browser-key-123"
	resp, err = http.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("valid callback status = %d, want 200", resp.StatusCode)
	}

	select {
	case got := <-srv.Result:
		if got.Session != "sess-browser-1" || got.Key != "mc-browser-key-123" {
			t.Fatalf("unexpected callback payload: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("did not receive browser callback payload")
	}
}

// The weekly buckets the site still embeds are ignored: the CLI reads only the
// dollar API credit, and takes it from whichever mirror reports it.
func TestStatusAcrossSitesReadsAPICredit(t *testing.T) {
	handler := func(withCredit bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/api/auth/me":
				_, _ = w.Write([]byte(`{"user":{"email":"ali@gmail.com","plan":"pro","id":99,"credits":{"monthly":{"used":450000,"limit":3000000}}}}`))
			case r.URL.Path == "/api/ai/credits" && withCredit:
				_, _ = w.Write([]byte(`{"credits":{"monthly":{"used":1,"limit":2}},"apiCredit":{"balance":7.5,"granted":10,"spent":2.5}}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}
	}
	ai := httptest.NewServer(handler(false))
	defer ai.Close()
	main := httptest.NewServer(handler(true))
	defer main.Close()

	st, err := StatusAcrossSites(context.Background(), ai.URL, main.URL, "sess-xyz")
	if err != nil {
		t.Fatal(err)
	}
	if st.Account.Email != "ali@gmail.com" || st.Account.Plan != "pro" {
		t.Fatalf("unexpected account: %+v", st.Account)
	}
	if !st.HasCredit || st.Credit != (Credit{Balance: 7.5, Granted: 10, Spent: 2.5}) {
		t.Fatalf("API credit not read: %+v", st)
	}
}

func TestParsePastedTokenFormats(t *testing.T) {
	if p := ParsePastedToken("mc-abcdef123456"); p.Key != "mc-abcdef123456" || p.Session != "" {
		t.Fatalf("api key parse = %+v", p)
	}
	if p := ParsePastedToken("Bearer mc-abcdef123456"); p.Key != "mc-abcdef123456" {
		t.Fatalf("bearer parse = %+v", p)
	}
	if p := ParsePastedToken("mc_session=tok123; Path=/"); p.Session != "tok123" {
		t.Fatalf("cookie parse = %+v", p)
	}
	if p := ParsePastedToken(`{"key":"mc-1","session":"s-1","plan":"ultra"}`); p.Key != "mc-1" || p.Session != "s-1" || p.Plan != "ultra" {
		t.Fatalf("json parse = %+v", p)
	}
	if p := ParsePastedToken("http://127.0.0.1:9999/callback?key=mc-2&session=s-2"); p.Key != "mc-2" || p.Session != "s-2" {
		t.Fatalf("url parse = %+v", p)
	}
}

func TestResolveActiveKeyReplacesStaleKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ai/keys" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]any{
				{"id": "k-revoked", "key": "mc-revoked-000", "label": "Mihani Code CLI", "active": false},
				{"id": "k-other", "key": "mc-other-111", "label": "Web Key", "active": true},
				{"id": "k-cli", "key": "mc-cli-222", "label": "Mihani Code CLI", "active": true},
			},
		})
	}))
	defer srv.Close()

	cl := NewClient(srv.URL)
	cl.UseSession("sess-1")

	// Stale/cross-mirror key not in /api/ai/keys is replaced by the active CLI key.
	got, ok := cl.ResolveActiveKey(context.Background(), "mc-stale-999")
	if !ok || got.Key != "mc-cli-222" || got.ID != "k-cli" {
		t.Fatalf("stale key resolution = (%+v, %v), want mc-cli-222", got, ok)
	}

	// Inactive preferred key is skipped in favor of an active key.
	got, ok = cl.ResolveActiveKey(context.Background(), "mc-revoked-000")
	if !ok || got.Key != "mc-cli-222" {
		t.Fatalf("revoked key resolution = (%+v, %v), want mc-cli-222", got, ok)
	}

	// An active preferred key present on the API host is kept as-is.
	got, ok = cl.ResolveActiveKey(context.Background(), "mc-other-111")
	if !ok || got.Key != "mc-other-111" || got.ID != "k-other" {
		t.Fatalf("active preferred key resolution = (%+v, %v), want mc-other-111", got, ok)
	}
}
