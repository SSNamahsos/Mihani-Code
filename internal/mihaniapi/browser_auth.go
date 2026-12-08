package mihaniapi

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SSNamahsos/Mihani-Code/internal/config"
)

// BrowserCallbackPayload is the authorization result delivered to the local
// loopback callback server after the user signs in on iran.ai.mihani-circle.ir.
type BrowserCallbackPayload struct {
	Key     string `json:"key"`
	Session string `json:"session"`
	Email   string `json:"email"`
	Plan    string `json:"plan"`
	UserID  string `json:"user_id"`
	Used    int    `json:"used"`
	Limit   int    `json:"limit"`
	ResetAt int64  `json:"resetAt"`
}

// BrowserAuthServer runs a localhost-only loopback listener for browser login.
type BrowserAuthServer struct {
	CallbackURL string
	State       string
	AuthURL     string
	Result      <-chan BrowserCallbackPayload

	srv      *http.Server
	ln       net.Listener
	closeOne sync.Once
	sendOne  sync.Once
}

// StartBrowserAuth starts a loopback HTTP server on 127.0.0.1:<random-port>
// and builds the browser login URL targeting aiSite (default iran.ai.mihani-circle.ir).
func StartBrowserAuth(aiSite string) (*BrowserAuthServer, error) {
	if strings.TrimSpace(aiSite) == "" {
		aiSite = config.AISiteBaseURL
	}
	aiSite = strings.TrimRight(aiSite, "/")

	var stateBytes [16]byte
	if _, err := rand.Read(stateBytes[:]); err != nil {
		return nil, err
	}
	state := hex.EncodeToString(stateBytes[:])

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	callbackURL := fmt.Sprintf("http://%s/callback", ln.Addr().String())
	authURL := fmt.Sprintf("%s/?cli_callback=%s&state=%s",
		aiSite, url.QueryEscape(callbackURL), url.QueryEscape(state))

	resCh := make(chan BrowserCallbackPayload, 1)
	b := &BrowserAuthServer{
		CallbackURL: callbackURL,
		State:       state,
		AuthURL:     authURL,
		Result:      resCh,
		ln:          ln,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		// Allow browser-side POST callbacks from Mihani origins only.
		origin := r.Header.Get("Origin")
		if origin == config.AISiteBaseURL || origin == config.SiteBaseURL || origin == aiSite {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		var payload BrowserCallbackPayload
		gotState := r.URL.Query().Get("state")

		if r.Method == http.MethodPost {
			var body struct {
				BrowserCallbackPayload
				State string `json:"state"`
			}
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&body); err != nil {
				http.Error(w, "invalid callback payload", http.StatusBadRequest)
				return
			}
			payload = body.BrowserCallbackPayload
			if body.State != "" {
				gotState = body.State
			}
		} else {
			q := r.URL.Query()
			payload.Key = strings.TrimSpace(q.Get("key"))
			if payload.Key == "" {
				payload.Key = strings.TrimSpace(q.Get("api_key"))
			}
			payload.Session = strings.TrimSpace(q.Get("session"))
			if payload.Session == "" {
				payload.Session = strings.TrimSpace(q.Get("mc_session"))
			}
			payload.Email = strings.TrimSpace(q.Get("email"))
			payload.Plan = strings.TrimSpace(q.Get("plan"))
			payload.UserID = strings.TrimSpace(q.Get("user_id"))
			payload.Used, _ = strconv.Atoi(q.Get("used"))
			payload.Limit, _ = strconv.Atoi(q.Get("limit"))
			payload.ResetAt, _ = strconv.ParseInt(q.Get("resetAt"), 10, 64)
		}

		if subtle.ConstantTimeCompare([]byte(gotState), []byte(state)) != 1 {
			http.Error(w, "invalid state token", http.StatusForbidden)
			return
		}
		if payload.Key == "" && payload.Session == "" {
			http.Error(w, "missing key or session", http.StatusBadRequest)
			return
		}

		b.sendOne.Do(func() { resCh <- payload })

		if r.Method == http.MethodPost {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(callbackSuccessHTML))
	})

	b.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() { _ = b.srv.Serve(ln) }()
	return b, nil
}

// Close shuts down the loopback server cleanly.
func (b *BrowserAuthServer) Close() {
	if b == nil {
		return
	}
	b.closeOne.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if b.srv != nil {
			_ = b.srv.Shutdown(ctx)
		}
		if b.ln != nil {
			_ = b.ln.Close()
		}
	})
}

// OpenBrowser opens url in the user's default web browser.
func OpenBrowser(rawURL string) error {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return fmt.Errorf("empty url")
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("unsupported url scheme")
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		// rundll32 passes the URL verbatim without cmd.exe interpreting '&'.
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", rawURL)
	case "darwin":
		cmd = exec.Command("open", rawURL)
	default:
		cmd = exec.Command("xdg-open", rawURL)
	}
	return cmd.Start()
}

// ParsePastedToken extracts a key and/or session from whatever the user pasted
// into the browser-login input: a raw API key (mc-...), a raw session cookie,
// a cookie header ("mc_session=..."), a callback URL, or a small JSON snippet.
func ParsePastedToken(raw string) BrowserCallbackPayload {
	s := strings.TrimSpace(raw)
	s = strings.Trim(s, `"'`)
	if s == "" {
		return BrowserCallbackPayload{}
	}
	// JSON object pasted from a helper or callback.
	if strings.HasPrefix(s, "{") {
		var p BrowserCallbackPayload
		if json.Unmarshal([]byte(s), &p) == nil && (p.Key != "" || p.Session != "") {
			return p
		}
	}
	// Full callback URL or query string.
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil {
			q := u.Query()
			p := BrowserCallbackPayload{
				Key:     firstNonEmpty(strings.TrimSpace(q.Get("key")), strings.TrimSpace(q.Get("api_key"))),
				Session: firstNonEmpty(strings.TrimSpace(q.Get("session")), strings.TrimSpace(q.Get("mc_session"))),
				Email:   strings.TrimSpace(q.Get("email")),
				Plan:    strings.TrimSpace(q.Get("plan")),
			}
			if p.Key != "" || p.Session != "" {
				return p
			}
		}
	}
	// Cookie string such as "mc_session=abc123; other=1".
	if strings.Contains(s, "mc_session=") {
		for _, part := range strings.Split(s, ";") {
			kv := strings.TrimSpace(part)
			if strings.HasPrefix(kv, "mc_session=") {
				return BrowserCallbackPayload{Session: strings.TrimSpace(strings.TrimPrefix(kv, "mc_session="))}
			}
		}
	}
	// Bearer prefix stripped cleanly.
	if strings.HasPrefix(strings.ToLower(s), "bearer ") {
		s = strings.TrimSpace(s[7:])
	}
	if strings.HasPrefix(s, "mc-") {
		return BrowserCallbackPayload{Key: s}
	}
	// Otherwise treat as a browser session token (mc_session value).
	return BrowserCallbackPayload{Session: s}
}

const callbackSuccessHTML = `<!doctype html>
<html lang="fa" dir="rtl">
<head>
<meta charset="utf-8">
<title>Mihani Code — Signed In</title>
<style>
  body { background:#0b0d12; color:#eeeeee; font-family:system-ui,Segoe UI,Tahoma,sans-serif; display:grid; place-items:center; min-height:100vh; margin:0; }
  .card { border:1px solid #3c3c3c; border-radius:14px; padding:28px 34px; max-width:440px; text-align:center; background:#12151c; }
  h1 { color:#fab283; font-size:22px; margin:0 0 12px; }
  p { color:#b5b5b5; line-height:1.7; margin:8px 0; }
</style>
</head>
<body>
  <div class="card">
    <h1>✓ به Mihani Code متصل شدید</h1>
    <p>ورود با موفقیت انجام شد. می‌توانید این تب مرورگر را ببندید و به ترمینال برگردید.</p>
    <p dir="ltr" style="font-size:13px;color:#808080">Signed in to Mihani Code — you can close this tab.</p>
  </div>
</body>
</html>`
