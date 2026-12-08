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

func TestMeParsesEmbeddedCreditsAndStatusAcrossSites(t *testing.T) {
	reset := time.Now().Add(72 * time.Hour).UnixMilli()
	aiSite := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth/me":
			c, err := r.Cookie("mc_session")
			if err != nil || c.Value != "sess-xyz" {
				_, _ = w.Write([]byte(`{"user":null}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"user": map[string]any{
					"email": "ali@gmail.com",
					"plan":  "pro",
					"id":    99,
					"credits": map[string]any{
						"monthly": map[string]any{
							"used":    450000,
							"limit":   3000000,
							"resetAt": reset,
						},
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer aiSite.Close()

	st, err := StatusAcrossSites(context.Background(), aiSite.URL, "", "sess-xyz")
	if err != nil {
		t.Fatal(err)
	}
	if st.Account.Email != "ali@gmail.com" || st.Account.Plan != "pro" {
		t.Fatalf("unexpected account: %+v", st.Account)
	}
	if !st.HasQuota || st.Quota.Used != 450000 || st.Quota.Limit != 3000000 {
		t.Fatalf("embedded credits not parsed: %+v", st)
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
