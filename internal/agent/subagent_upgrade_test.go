package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/SSNamahsos/Mihani-Code/internal/config"
	"github.com/SSNamahsos/Mihani-Code/internal/gitx"
	"github.com/SSNamahsos/Mihani-Code/internal/tools"
)

func TestOpenAISSEInlineErrorFailsFast(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(`data: {"error":{"message":"model_not_found: bad-model","type":"invalid_request_error"}}` + "\n\n"))
	}))
	defer srv.Close()

	a := &Agent{
		Root: t.TempDir(),
		Cfg: config.Config{
			CurrentProvider: "test",
			CurrentModel:    "bad-model",
			MaxTokens:       1024,
			Providers: map[string]config.Provider{
				"test": {Type: "openai", BaseURL: srv.URL, Models: []string{"bad-model"}},
			},
		},
	}
	err := a.Send(context.Background(), "hello", "ask", nil, func(Event) {})
	if err == nil {
		t.Fatal("expected error from inline SSE error event")
	}
	if Retriable(err) {
		t.Fatalf("inline model_not_found SSE error must not be retriable, got %v", err)
	}
}

func TestUserAgentJSONFallbackAndContentFilterFailFast(t *testing.T) {
	// 1. Custom User-Agent (never Go-http-client/1.1) + non-stream JSON fallback.
	var gotUA string
	var hadStreamOpts bool
	srvJSON := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, hadStreamOpts = body["stream_options"]
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"Hello from JSON fallback"},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":5}}`))
	}))
	defer srvJSON.Close()

	a := &Agent{
		Root: t.TempDir(),
		Cfg: config.Config{
			CurrentProvider: "test",
			CurrentModel:    "m1",
			MaxTokens:       1024,
			Providers: map[string]config.Provider{
				"test": {Type: "openai", BaseURL: srvJSON.URL, Models: []string{"m1"}},
			},
		},
	}
	a.ForceFreshConnection() // should also omit stream_options on retry
	var reply strings.Builder
	err := a.Send(context.Background(), "say hi", "ask", nil, func(ev Event) {
		if ev.Kind == "text" {
			reply.WriteString(ev.Text)
		}
	})
	if err != nil {
		t.Fatalf("JSON fallback failed: %v", err)
	}
	if !strings.HasPrefix(gotUA, "Mihani-Code/") {
		t.Fatalf("User-Agent = %q, want Mihani-Code/...", gotUA)
	}
	if hadStreamOpts {
		t.Fatal("ForceFreshConnection should omit stream_options on retry")
	}
	if reply.String() != "Hello from JSON fallback" {
		t.Fatalf("reply = %q", reply.String())
	}

	// 2. Inline SSE content_filter_error fails fast (not retriable 502).
	srvFilter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(`data: {"error":{"message":"blocked by content filter","type":"content_filter_error","code":"content_filter"}}` + "\n\n"))
	}))
	defer srvFilter.Close()

	b := &Agent{
		Root: t.TempDir(),
		Cfg: config.Config{
			CurrentProvider: "test",
			CurrentModel:    "m1",
			MaxTokens:       1024,
			Providers: map[string]config.Provider{
				"test": {Type: "openai", BaseURL: srvFilter.URL, Models: []string{"m1"}},
			},
		},
	}
	err = b.Send(context.Background(), "say hi", "ask", nil, func(Event) {})
	if err == nil || Retriable(err) {
		t.Fatalf("content_filter_error should fail fast (non-retriable), got err=%v retriable=%v", err, Retriable(err))
	}
}

func TestSubagentCustomProfileRetryAndModelOverride(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	root := t.TempDir()
	agentDir := filepath.Join(root, ".mihani", "agents")
	if err := os.MkdirAll(agentDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "auditor.md"), []byte("---\nname: auditor\nmodel: fast-audit-1\nmode: read-only\n---\nAudit carefully.\n"), 0644); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	var seenModel string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		seenModel = body.Model
		if n == 1 {
			// Simulate transient Iran proxy drop on attempt 1.
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":{"message":"gateway timeout"}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"content":"Audit passed: 0 critical bugs."}}]}` + "\n\n"))
		_, _ = w.Write([]byte(`data: {"choices":[{"finish_reason":"stop"}]}` + "\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	a := &Agent{
		Root: root,
		Cfg: config.Config{
			CurrentProvider: "test",
			CurrentModel:    "main-model",
			MaxTokens:       1024,
			Providers: map[string]config.Provider{
				"test": {Type: "openai", BaseURL: srv.URL, Models: []string{"main-model", "fast-audit-1"}},
			},
		},
	}

	var sawProgress bool
	res, err := a.runSubagent(context.Background(), map[string]any{
		"agent":  "auditor",
		"prompt": "check auth",
	}, "sub-1", nil, func(ev Event) {
		if ev.Kind == "tool_output" && strings.Contains(ev.ToolResult, "[auditor]") {
			sawProgress = true
		}
	})
	if err != nil {
		t.Fatalf("runSubagent failed: %v", err)
	}
	if seenModel != "fast-audit-1" {
		t.Fatalf("subagent model = %q, want fast-audit-1", seenModel)
	}
	if !sawProgress {
		t.Fatal("expected live tool_output progress events from subagent")
	}
	if !strings.Contains(res, "Audit passed") {
		t.Fatalf("unexpected subagent result: %q", res)
	}
}

func TestSubagentIsolatedGitWorktreeAndCleanup(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v (%s)", args, err, out)
		}
	}
	runGit("init")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test User")
	if err := os.WriteFile(filepath.Join(root, "hello.txt"), []byte("original\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "hello.txt")
	runGit("commit", "-m", "initial")

	var step atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := step.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"Mihani_Edit_File","arguments":"{\"path\":\"hello.txt\",\"old_str\":\"original\",\"new_str\":\"updated-in-worktree\"}"}}]}}]}` + "\n\n"))
			_, _ = w.Write([]byte(`data: {"choices":[{"finish_reason":"tool_calls"}]}` + "\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"content":"Edited hello.txt in isolated worktree."}}]}` + "\n\n"))
		_, _ = w.Write([]byte(`data: {"choices":[{"finish_reason":"stop"}]}` + "\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	a := &Agent{
		Root: root,
		Cfg: config.Config{
			CurrentProvider: "test",
			CurrentModel:    "m1",
			MaxTokens:       1024,
			Providers: map[string]config.Provider{
				"test": {Type: "openai", BaseURL: srv.URL, Models: []string{"m1"}},
			},
		},
	}

	res, err := a.runSubagent(context.Background(), map[string]any{
		"agent":  "coder",
		"prompt": "update hello.txt",
	}, "sub-wt-1", nil, func(Event) {})
	if err != nil {
		t.Fatalf("coder subagent failed: %v", err)
	}
	if !strings.Contains(res, "[worktree changes]") || !strings.Contains(res, "mihani-agent/coder-") {
		t.Fatalf("expected worktree changes report, got:\n%s", res)
	}

	// Main working tree MUST remain completely untouched!
	mainData, err := os.ReadFile(filepath.Join(root, "hello.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(mainData) != "original\n" {
		t.Fatalf("main workspace file was mutated: %q", string(mainData))
	}

	// Worktree list & cleanup work cleanly.
	wts, err := gitx.ListMihaniWorktrees(context.Background(), root)
	if err != nil || len(wts) != 1 || !wts[0].Dirty {
		t.Fatalf("ListMihaniWorktrees = (%+v, %v)", wts, err)
	}
	_ = tools.ToolSubagent
	if err := gitx.RemoveWorktree(context.Background(), root, wts[0]); err != nil {
		t.Fatalf("RemoveWorktree failed: %v", err)
	}
}
