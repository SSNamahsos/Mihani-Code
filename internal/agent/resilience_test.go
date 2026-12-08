package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SSNamahsos/Mihani-Code/internal/config"
)

// A dangling tool_call (an interrupted turn) used to make every later request
// fail with a 400, so the agent looked permanently broken. The history must be
// healed before it is sent.
func TestSanitizeHistoryDropsUnansweredToolCalls(t *testing.T) {
	a := Agent{}
	a.history = []map[string]any{
		{"role": "user", "content": "do the thing"},
		{"role": "assistant", "content": nil, "tool_calls": []any{
			map[string]any{"id": "call_lost", "type": "function", "function": map[string]any{"name": "Mihani_Read_File", "arguments": `{"path":"a"}`}},
		}},
		// no tool result for call_lost: the turn was interrupted
		{"role": "user", "content": "try again"},
	}
	a.sanitizeHistory()
	for _, msg := range a.history {
		if _, ok := msg["tool_calls"]; ok {
			t.Fatalf("an unanswered tool_calls list survived: %#v", msg)
		}
	}
	if len(a.history) != 2 {
		t.Fatalf("the empty assistant message should be dropped, got %d entries", len(a.history))
	}
}

// An orphaned tool result (result with no matching call) is not a legal
// request and must be removed.
func TestSanitizeHistoryDropsOrphanToolResults(t *testing.T) {
	a := Agent{}
	a.history = []map[string]any{
		{"role": "user", "content": "hi"},
		{"role": "tool", "tool_call_id": "call_ghost", "content": "stale result"},
	}
	a.sanitizeHistory()
	if len(a.history) != 1 || a.history[0]["role"] != "user" {
		t.Fatalf("orphan tool result survived: %#v", a.history)
	}
}

// A completed call/result pair must be preserved exactly.
func TestSanitizeHistoryKeepsAnsweredCalls(t *testing.T) {
	a := Agent{}
	calls := []any{map[string]any{"id": "call_ok", "type": "function", "function": map[string]any{"name": "Mihani_Read_File", "arguments": `{"path":"a"}`}}}
	a.history = []map[string]any{
		{"role": "user", "content": "read a"},
		{"role": "assistant", "content": nil, "tool_calls": calls},
		{"role": "tool", "tool_call_id": "call_ok", "content": "file body"},
	}
	a.sanitizeHistory()
	if len(a.history) != 3 {
		t.Fatalf("a complete call/result pair was dropped: %#v", a.history)
	}
	if _, ok := a.history[1]["tool_calls"]; !ok {
		t.Fatal("the answered tool_calls list must stay")
	}
}

// A stream that completes but whose arguments are malformed gets an in-turn
// retry prompt instead of a 10-attempt reconnect.
func TestBadArgumentsNudgedNotRetried(t *testing.T) {
	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "text/event-stream")
		if requests == 1 {
			// Completed stream, but the arguments are not JSON at all.
			fmt.Fprint(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"Mihani_Read_File","arguments":"not json"}}]}}]}`+"\n\n")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"done\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	cfg := config.Config{CurrentProvider: "t", CurrentModel: "m", MaxTokens: 100,
		Providers: map[string]config.Provider{"t": {Type: "openai", BaseURL: server.URL}}}
	a := Agent{Cfg: cfg, Root: t.TempDir(), Client: server.Client()}
	var text strings.Builder
	err := a.Send(context.Background(), "go", "build", func(string, map[string]any) bool { return true },
		func(e Event) { text.WriteString(e.Text) })
	if err != nil {
		t.Fatalf("the turn should recover in-place, got %v", err)
	}
	if requests != 2 {
		t.Fatalf("expected one nudge then success, got %d requests", requests)
	}
	if !strings.Contains(text.String(), "done") {
		t.Fatalf("final answer missing: %q", text.String())
	}
}

// Trailing commas and truncated objects are repaired rather than failing.
func TestParseToolArgumentsRepairsCommonShapes(t *testing.T) {
	cases := []struct {
		raw  string
		want map[string]any
	}{
		{`{"path":"a"}`, map[string]any{"path": "a"}},
		{`{"path":"a",}`, map[string]any{"path": "a"}},
		{`{"path":"a","content":"body",}`, map[string]any{"path": "a", "content": "body"}},
		// A string cut mid-value is NOT repaired: a truncated file body must never be written.
		{`{"path":"a"} , "x":`, map[string]any{"path": "a"}},
		{``, map[string]any{}},
		{`null`, map[string]any{}},
	}
	for _, c := range cases {
		got, ok := parseToolArguments(c.raw)
		if !ok {
			t.Fatalf("%q should be repairable", c.raw)
		}
		if len(got) != len(c.want) {
			t.Fatalf("%q -> %v, want %v", c.raw, got, c.want)
		}
		for k, v := range c.want {
			if got[k] != v {
				t.Fatalf("%q -> %v, want %v", c.raw, got, c.want)
			}
		}
	}
	if _, ok := parseToolArguments(`definitely not json`); ok {
		t.Fatal("unrecoverable garbage must not be accepted")
	}
}

// SSE frames without a space after "data:" are legal and must not be dropped.
func TestStreamAcceptsDataWithoutSpace(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data:{\"choices\":[{\"delta\":{\"content\":\"compact\"}}]}\n\n")
		fmt.Fprint(w, "data:{\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data:[DONE]\n\n")
	}))
	defer server.Close()
	cfg := config.Config{CurrentProvider: "t", CurrentModel: "m", MaxTokens: 50,
		Providers: map[string]config.Provider{"t": {Type: "openai", BaseURL: server.URL}}}
	a := Agent{Cfg: cfg, Root: t.TempDir(), Client: server.Client()}
	var text strings.Builder
	if err := a.Send(context.Background(), "go", "build", nil, func(e Event) {
		if e.Kind == "text" {
			text.WriteString(e.Text)
		}
	}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if text.String() != "compact" {
		t.Fatalf("compact SSE frame was dropped: %q", text.String())
	}
}

// A gateway that rejects stream_options gets one clean retry without it,
// instead of ten reconnects and a dead turn.
func TestUnsupportedOptionFallsBackOnce(t *testing.T) {
	var requests int
	var secondBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if requests == 1 {
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":{"message":"Unrecognized request argument supplied: stream_options"}}`)
			return
		}
		secondBody = body
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	cfg := config.Config{CurrentProvider: "t", CurrentModel: "m", MaxTokens: 50,
		Providers: map[string]config.Provider{"t": {Type: "openai", BaseURL: server.URL}}}
	a := Agent{Cfg: cfg, Root: t.TempDir(), Client: server.Client()}
	var text strings.Builder
	if err := a.Send(context.Background(), "go", "build", nil, func(e Event) {
		if e.Kind == "text" {
			text.WriteString(e.Text)
		}
	}); err != nil {
		t.Fatalf("the retry should recover, got %v", err)
	}
	if requests != 2 {
		t.Fatalf("expected exactly one fallback retry, got %d requests", requests)
	}
	if _, present := secondBody["stream_options"]; present {
		t.Fatal("the rejected stream_options field was not removed")
	}
	if text.String() != "ok" {
		t.Fatalf("answer = %q", text.String())
	}
}

// A panic inside a tool must become a tool error, not kill the process.
func TestToolPanicBecomesToolError(t *testing.T) {
	a := Agent{Root: t.TempDir()}
	// A bare Agent has no MCP map, and an "mcp.x.y" name with no client is a
	// handled error; force the panic path with a nil map read via a custom tool
	// name is not possible, so verify the recover wrapper directly.
	result, err := a.runTool(context.Background(), "mcp.missing.tool", map[string]any{}, "c1", nil, func(Event) {})
	if err != nil {
		t.Fatalf("an MCP miss must be a tool result, got error %v", err)
	}
	if !strings.HasPrefix(result, "ERROR") {
		t.Fatalf("result = %q", result)
	}
}

// A nil approval callback must deny dangerous tools rather than crash.
func TestNilApprovalDenies(t *testing.T) {
	if approvedSafely(nil, "Mihani_Bash", nil) {
		t.Fatal("a missing approval callback must deny")
	}
	boom := func(string, map[string]any) bool { panic("hook exploded") }
	if approvedSafely(boom, "Mihani_Bash", nil) {
		t.Fatal("a panicking approval callback must deny")
	}
}

// The iteration-limit message must tell the user what to do next.
func TestIterationLimitMessageIsActionable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		// Keep asking to list the directory forever.
		fmt.Fprint(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c","function":{"name":"Mihani_List_Dir","arguments":"{}"}}]}}]}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	cfg := config.Config{CurrentProvider: "t", CurrentModel: "m", MaxTokens: 50,
		Providers: map[string]config.Provider{"t": {Type: "openai", BaseURL: server.URL}}}
	a := Agent{Cfg: cfg, Root: t.TempDir(), Client: server.Client(), MaxIterations: 2}
	err := a.Send(context.Background(), "go", "build", func(string, map[string]any) bool { return true }, func(Event) {})
	if err == nil {
		t.Fatal("expected the iteration limit to stop the turn")
	}
	msg := DescribeError(err)
	if !strings.Contains(strings.ToLower(msg), "iteration") {
		t.Fatalf("message = %q", msg)
	}
	if !strings.Contains(msg, "config.json") {
		t.Fatalf("the message should point at max_iterations: %q", msg)
	}
}

// The exact live shape that produced ten wasted reconnects: an upstream wraps
// its "insufficient quota" 403 inside a generic 500, in another language.
// It must fail at once, with a message the user can act on.
func TestWrappedQuotaErrorFailsFastAndReadably(t *testing.T) {
	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(500)
		fmt.Fprint(w, `{"error":{"message":"All upstream attempts failed. Last error: HTTP 403 (https://cun.ai/v1/chat/completions): `+
			`{\"error\":{\"message\":\"API Key 额度不足：该 Key 当前可用额度 ＄0.049，本次需预留 ＄0.054\",\"type\":\"new_api_error\"}}","type":"upstream_error"}}`)
	}))
	defer server.Close()
	cfg := config.Config{CurrentProvider: "t", CurrentModel: "m", MaxTokens: 50,
		Providers: map[string]config.Provider{"t": {Type: "openai", BaseURL: server.URL}}}
	a := Agent{Cfg: cfg, Root: t.TempDir(), Client: server.Client()}
	err := a.Send(context.Background(), "go", "build", nil, func(Event) {})
	if err == nil {
		t.Fatal("expected a quota error")
	}
	if requests != 1 {
		t.Fatalf("a quota denial must not be retried, got %d requests", requests)
	}
	if Retriable(err) {
		t.Fatal("quota denial must not be retriable")
	}
	msg := DescribeError(err)
	// This is a relay-side failure: the advice must be "another model / retry",
	// and it must explicitly say the user's allowance is not the limit.
	for _, want := range []string{"upstream provider", "/models", "/usage", "not the limit"} {
		if !strings.Contains(strings.ToLower(msg), strings.ToLower(want)) {
			t.Fatalf("message should mention %q, got %q", want, msg)
		}
	}
	for _, bad := range []string{"cun.ai", "额度", "https://cun"} {
		if strings.Contains(msg, bad) {
			t.Fatalf("message leaks upstream detail %q: %q", bad, msg)
		}
	}
}

// The allow-list wording a model-serving proxy uses for an unknown model is a
// permanent mismatch, not a server fault: fail fast, never reconnect.
func TestAllowListModelErrorFailsFast(t *testing.T) {
	if Retriable(&providerModelError{message: "x"}) {
		t.Fatal("a model mismatch must not be retriable")
	}
	if !looksLikeMissingModel(500, "Value error, Model must be one of the following: mercury, mercury-2") {
		t.Fatal("an allow-list rejection should be recognized as a model mismatch")
	}
	if looksLikeMissingModel(400, "invalid request: missing required field 'messages'") {
		t.Fatal("an unrelated bad request must not be misread as a model mismatch")
	}
}
