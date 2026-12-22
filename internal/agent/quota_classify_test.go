package agent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SSNamahsos/Mihani-Code/internal/config"
)

func providerErrorFor(t *testing.T, status int, body, model string) error {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	return providerError(resp, model)
}

func isOwnQuota(err error) bool {
	var ce *providerCreditError
	return errors.As(err, &ce) && (ce.message == ownQuotaMessage() || ce.message == apiCreditMessage())
}

// A model error that arrives inside a 200 SSE stream has no HTTP status. It
// used to be classified as a fake 402 and shown as "weekly quota used up".
func TestInlineStreamModelErrorIsNotOwnQuota(t *testing.T) {
	bodies := []string{
		`{"error":{"message":"The server is busy handling claude-opus, please try later","type":"server_error"}}`,
		`{"error":{"message":"model claude-opus-5 requires the Ultra tier","type":"permission_error"}}`,
		`{"error":{"message":"something odd happened","type":"weird_error"}}`,
	}
	for _, body := range bodies {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: %s\n\n", body)
		}))
		cfg := config.Config{CurrentProvider: "test", CurrentModel: "claude-opus-5", MaxTokens: 100,
			Providers: map[string]config.Provider{"test": {Type: "openai", BaseURL: srv.URL}}}
		a := Agent{Cfg: cfg, Root: t.TempDir(), Client: srv.Client()}
		_, _, _, _, _, _, err := a.openAIRequestFull(context.Background(), cfg.Providers["test"], true, func(Event) {})
		srv.Close()
		if err == nil {
			t.Fatalf("expected an error for %s", body)
		}
		if isOwnQuota(err) || strings.Contains(DescribeError(err), "weekly quota") {
			t.Fatalf("inline model error mislabelled as quota: %v (body %s)", DescribeError(err), body)
		}
	}
}

func TestNonStreamModelErrorIsNotOwnQuota(t *testing.T) {
	a := Agent{Cfg: config.Config{CurrentModel: "claude-opus-5"}}
	body := `{"error":{"message":"The server is busy handling claude-opus, please try later","type":"server_error"}}`
	_, _, _, _, _, _, err := a.parseOpenAINonStreamResponse(strings.NewReader(body), time.Now(), func(Event) {})
	if err == nil || isOwnQuota(err) {
		t.Fatalf("non-stream model error mislabelled as quota: %v", err)
	}
}

// The site's own explicit codes still mean the user's allowance is spent, even
// when they arrive inline.
func TestInlineExplicitQuotaCodeStillOwnQuota(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"error":{"message":"credits_exhausted","type":"billing"}}`+"\n\n")
	}))
	defer srv.Close()
	cfg := config.Config{CurrentProvider: "test", CurrentModel: "m", MaxTokens: 100,
		Providers: map[string]config.Provider{"test": {Type: "openai", BaseURL: srv.URL}}}
	a := Agent{Cfg: cfg, Root: t.TempDir(), Client: srv.Client()}
	_, _, _, _, _, _, err := a.openAIRequestFull(context.Background(), cfg.Providers["test"], true, func(Event) {})
	if !isOwnQuota(err) {
		t.Fatalf("explicit credits_exhausted must stay a quota error, got: %v", err)
	}
}

// A 402 whose text is about the model (plan gating, not enabled, ...) is a
// model refusal. The server's own words must reach the user.
func TestModelRefusal402ShowsServerReason(t *testing.T) {
	err := providerErrorFor(t, 402,
		`{"error":{"message":"model claude-opus-5 is not enabled for your plan","type":"permission_error"}}`, "claude-opus-5")
	if isOwnQuota(err) {
		t.Fatalf("model refusal mislabelled as weekly quota: %v", err)
	}
	var me *providerModelError
	if !errors.As(err, &me) {
		t.Fatalf("expected providerModelError, got %T: %v", err, err)
	}
	for _, want := range []string{"claude-opus-5", "not enabled for your plan", "/models"} {
		if !strings.Contains(me.message, want) {
			t.Fatalf("message should contain %q, got: %v", want, me.message)
		}
	}
	if Retriable(err) {
		t.Fatal("model refusal must not be retriable")
	}
}

// A bare 402 with no credit/quota wording must not claim the weekly quota is
// used up; show what the server said, and never retry it.
func TestBare402WithoutCreditWordingShowsServerText(t *testing.T) {
	err := providerErrorFor(t, 402, `{"error":{"message":"request could not be processed for this key","type":"x_error"}}`, "m")
	if isOwnQuota(err) {
		t.Fatalf("bare 402 mislabelled as weekly quota: %v", err)
	}
	if !strings.Contains(err.Error(), "request could not be processed for this key") {
		t.Fatalf("server text missing: %v", err)
	}
	if Retriable(err) {
		t.Fatal("402 must not be retriable")
	}
}

func TestChannelQuotaStillRecognised(t *testing.T) {
	err := providerErrorFor(t, 500, `{"error":{"message":"All upstream attempts failed: 403 额度不足","type":"upstream_error"}}`, "m")
	var ce *providerCreditError
	if !errors.As(err, &ce) || isOwnQuota(err) {
		t.Fatalf("upstream balance failure should be a channel error, got: %v", err)
	}
}

// An unfamiliar relay error inside the stream (New-API's generic type) is
// retried in the background, but only a few times.
func TestUnfamiliarInlineErrorRetriesSoftly(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"error":{"message":"upstream load saturated, please try again later","type":"new_api_error"}}`+"\n\n")
	}))
	defer srv.Close()
	cfg := config.Config{CurrentProvider: "test", CurrentModel: "m", MaxTokens: 100,
		Providers: map[string]config.Provider{"test": {Type: "openai", BaseURL: srv.URL}}}
	a := Agent{Cfg: cfg, Root: t.TempDir(), Client: srv.Client()}
	_, _, _, _, _, _, err := a.openAIRequestFull(context.Background(), cfg.Providers["test"], true, func(Event) {})
	if err == nil || !Retriable(err) || !SoftRetry(err) {
		t.Fatalf("unfamiliar inline error should be soft-retriable, got err=%v retriable=%v soft=%v", err, Retriable(err), SoftRetry(err))
	}
	// Known-permanent shapes stay immediate failures.
	_, soft := classifyInlineSSEErrorStatus("content_filter_error", "content_filter", "blocked")
	if soft {
		t.Fatal("content filter must not be soft")
	}
	if Retriable(&providerHTTPError{status: 400}) {
		t.Fatal("400 must stay non-retriable")
	}
	if !Retriable(&providerHTTPError{status: 425}) {
		t.Fatal("425 Too Early should be retried")
	}
	if SoftRetry(errors.New("connection reset")) {
		t.Fatal("a plain network error is not soft: it gets the full retry budget")
	}
}
