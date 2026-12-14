package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/SSNamahsos/Mihani-Code/internal/config"
)

func TestResumeTurnPreservesCompletedToolWorkOnReconnect(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("secret project fact: alpha-42\n"), 0644); err != nil {
		t.Fatal(err)
	}

	var reqNum atomic.Int32
	var sawToolResultOnResume atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := reqNum.Add(1)
		var body struct {
			Messages []map[string]any `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch n {
		case 1:
			// Iteration 1: model calls Mihani_Read_File on notes.txt.
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"Mihani_Read_File","arguments":"{\"path\":\"notes.txt\"}"}}]}}]}` + "\n\n"))
			_, _ = w.Write([]byte(`data: {"choices":[{"finish_reason":"tool_calls"}]}` + "\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		case 2:
			// Iteration 2: upstream drops with retriable 502!
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":{"message":"upstream dropped"}}`))
		default:
			// Resumed call must STILL contain the completed tool result from iteration 1!
			for _, m := range body.Messages {
				if m["role"] == "tool" && strings.Contains(m["content"].(string), "alpha-42") {
					sawToolResultOnResume.Store(true)
				}
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"content":"Found alpha-42."}}]}` + "\n\n"))
			_, _ = w.Write([]byte(`data: {"choices":[{"finish_reason":"stop"}]}` + "\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}
	}))
	defer srv.Close()

	a := &Agent{
		Root: dir,
		Cfg: config.Config{
			CurrentProvider: "test",
			CurrentModel:    "m1",
			MaxTokens:       1024,
			ContextWindow:   200_000,
			Providers: map[string]config.Provider{
				"test": {Type: "openai", BaseURL: srv.URL, Models: []string{"m1"}},
			},
		},
	}

	before := len(a.History())
	err := a.Send(context.Background(), "read notes.txt", "ask", nil, func(Event) {})
	if err == nil || !Retriable(err) {
		t.Fatalf("expected retriable 502 error on iteration 2, got %v", err)
	}
	if !a.HasTurnProgress(before) {
		t.Fatal("HasTurnProgress should be true after iteration 1 tool call completed")
	}

	a.SanitizeForResume()
	var reply strings.Builder
	err = a.ResumeTurn(context.Background(), "ask", nil, func(ev Event) {
		if ev.Kind == "text" {
			reply.WriteString(ev.Text)
		}
	})
	if err != nil {
		t.Fatalf("ResumeTurn failed: %v", err)
	}
	if !sawToolResultOnResume.Load() {
		t.Fatal("resumed request lost completed tool result from iteration 1")
	}
	if reply.String() != "Found alpha-42." {
		t.Fatalf("reply = %q", reply.String())
	}
}

func TestLargeContextWindowNotPrematurelyCompacted(t *testing.T) {
	a := &Agent{
		Cfg: config.Config{
			ContextWindow: 1_000_000,
		},
	}
	big := strings.Repeat("x", 500_000)
	a.history = []map[string]any{
		{"role": "system", "content": "sys"},
		{"role": "user", "content": "read big file"},
		{"role": "assistant", "content": nil, "tool_calls": []any{}},
		{"role": "tool", "tool_call_id": "1", "content": big},
	}
	a.compactHistory()
	if got := len(a.history[3]["content"].(string)); got != len(big) {
		t.Fatalf("1M context window prematurely compacted 500k chars down to %d", got)
	}
}
