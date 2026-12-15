package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SSNamahsos/Mihani-Code/internal/config"
)

func TestSessionStatsCacheHitTPSAndContextBreakdown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"content":"Hello "}}]}` + "\n\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		time.Sleep(80 * time.Millisecond)
		_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"content":"world!"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10000,"completion_tokens":50,"total_tokens":10050,"prompt_tokens_details":{"cached_tokens":9000}}}` + "\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	a := &Agent{
		Root: t.TempDir(),
		Cfg: config.Config{
			CurrentProvider: "test",
			CurrentModel:    "m1",
			MaxTokens:       1024,
			ContextWindow:   1_000_000,
			Providers: map[string]config.Provider{
				"test": {Type: "openai", BaseURL: srv.URL, Models: []string{"m1"}},
			},
		},
	}

	var gotStats *SessionStats
	err := a.Send(context.Background(), "hi", "ask", nil, func(ev Event) {
		if ev.Kind == "usage" && ev.Stats != nil {
			cp := *ev.Stats
			gotStats = &cp
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotStats == nil {
		t.Fatal("expected SessionStats on usage event")
	}
	if gotStats.Turns != 1 || gotStats.Steps != 1 {
		t.Fatalf("turns/steps = %d/%d, want 1/1", gotStats.Turns, gotStats.Steps)
	}
	if !gotStats.CacheReported || gotStats.CacheHitPct() < 89 || gotStats.CacheHitPct() > 91 {
		t.Fatalf("CacheHitPct = %.1f%% (reported=%v), want 90%%", gotStats.CacheHitPct(), gotStats.CacheReported)
	}
	if gotStats.UncachedInputTok() != 1000 || gotStats.CachedInputTok != 9000 || gotStats.TotalOutputTok != 50 {
		t.Fatalf("token split wrong: %+v", *gotStats)
	}
	if gotStats.AvgTPS() <= 0 {
		t.Fatalf("expected positive TPS, got %.2f", gotStats.AvgTPS())
	}

	bd := a.ContextBreakdown()
	if bd.SystemTokens <= 0 || bd.ToolSchemaTokens <= 0 || bd.MessageTokens <= 0 || bd.WindowTokens != 1_000_000 {
		t.Fatalf("unexpected ContextBreakdown: %+v", bd)
	}
	_ = strings.TrimSpace
}
