package agent

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SSNamahsos/Mihani-Code/internal/config"
)

// The context meter is the number the user reads to judge how much of the
// conversation the model still holds. These tests pin it to the conversation,
// not to whichever token count a gateway happened to send.

func meterConfig(server *httptest.Server, providerType string) config.Config {
	return config.Config{
		CurrentProvider: "p", CurrentModel: "m", MaxTokens: 100, ContextWindow: 200_000,
		Providers: map[string]config.Provider{"p": {Type: providerType, BaseURL: server.URL}},
	}
}

// offlineConfig is for the tests that only inspect stored history, never a
// response.
func offlineConfig(providerType string) config.Config {
	return config.Config{
		CurrentProvider: "p", CurrentModel: "m", MaxTokens: 100, ContextWindow: 200_000,
		Providers: map[string]config.Provider{"p": {Type: providerType}},
	}
}

func alwaysAllow(string, map[string]any) bool { return true }

// capture records every event so ordering assertions can be made about the
// stream, not just the final value.
type capture struct {
	kinds   []string
	tokens  []int
	lastUse Event
	sawUse  bool
}

func (c *capture) handle(e Event) {
	c.kinds = append(c.kinds, e.Kind)
	if e.Kind == "usage" {
		c.tokens = append(c.tokens, e.Tokens)
		c.lastUse, c.sawUse = e, true
	}
}

func sse(w io.Writer, lines ...string) {
	for _, line := range lines {
		fmt.Fprint(w, "data: "+line+"\n\n")
	}
}

func sseServer(t *testing.T, reply func(io.Writer)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		reply(w)
	}))
}

// A closing usage chunk that leaves prompt_tokens out must not collapse the
// meter to the length of the reply. The prompt size is recovered from the
// reported total instead.
func TestMeterSurvivesUsageChunkWithoutPromptTokens(t *testing.T) {
	server := sseServer(t, func(w io.Writer) {
		sse(w,
			`{"choices":[{"delta":{"content":"done"}}]}`,
			`{"choices":[{"delta":{}}],"usage":{"completion_tokens":500,"total_tokens":12500}}`,
			"[DONE]")
	})
	defer server.Close()
	a := Agent{Cfg: meterConfig(server, "openai"), Root: t.TempDir(), Client: server.Client()}
	var got capture
	if err := a.Send(context.Background(), "hi", "build", alwaysAllow, got.handle); err != nil {
		t.Fatal(err)
	}
	if !got.sawUse {
		t.Fatal("no usage event emitted")
	}
	if got.lastUse.InputTok != 12000 {
		t.Fatalf("prompt tokens should be derived from total minus completion: got %d", got.lastUse.InputTok)
	}
	if got.lastUse.Tokens < 12500 {
		t.Fatalf("meter collapsed to %d — the reply alone, as if the conversation had been forgotten", got.lastUse.Tokens)
	}
}

// Positive control for the same code path: a gateway that does report the full
// split is taken at its word.
func TestMeterUsesCompleteProviderUsage(t *testing.T) {
	server := sseServer(t, func(w io.Writer) {
		sse(w,
			`{"choices":[{"delta":{"content":"done"}}]}`,
			`{"choices":[{"delta":{}}],"usage":{"prompt_tokens":9000,"completion_tokens":1000,"total_tokens":10000}}`,
			"[DONE]")
	})
	defer server.Close()
	a := Agent{Cfg: meterConfig(server, "openai"), Root: t.TempDir(), Client: server.Client()}
	var got capture
	if err := a.Send(context.Background(), "hi", "build", alwaysAllow, got.handle); err != nil {
		t.Fatal(err)
	}
	if got.lastUse.Tokens != 10000 {
		t.Fatalf("meter = %d, want the provider's own 10000", got.lastUse.Tokens)
	}
}

// Prompt caching: the gateway bills only the uncached tail of the prompt, so
// its count says ~1k for a session holding a hundred and fifty thousand tokens
// of context. The stored conversation is the floor.
func TestMeterCountsHistoryWhenProviderBillsOnlyUncachedPrompt(t *testing.T) {
	server := sseServer(t, func(w io.Writer) {
		sse(w,
			`{"choices":[{"delta":{"content":"ok"}}]}`,
			`{"choices":[{"delta":{}}],"usage":{"prompt_tokens":900,"completion_tokens":40,"total_tokens":940}}`,
			"[DONE]")
	})
	defer server.Close()
	a := Agent{Cfg: meterConfig(server, "openai"), Root: t.TempDir(), Client: server.Client()}
	a.Restore([]map[string]any{
		{"role": "system", "content": "you are a coding agent"},
		{"role": "user", "content": strings.Repeat("x", 200_000)},
	})
	var got capture
	if err := a.Send(context.Background(), "keep going", "build", alwaysAllow, got.handle); err != nil {
		t.Fatal(err)
	}
	if got.lastUse.Tokens < 45_000 {
		t.Fatalf("meter = %d, should track the ~50k tokens of stored history rather than the 940 the gateway billed", got.lastUse.Tokens)
	}
}

// Tool call arguments are the bulk of a coding agent's context and, unlike
// plain text, they sit outside the message "content". The estimate has to see
// them or a long session looks tiny.
func TestMeterCountsToolCallArgumentsAndSchemas(t *testing.T) {
	a := Agent{Cfg: offlineConfig("openai"), Root: t.TempDir()}
	a.Restore([]map[string]any{
		{"role": "system", "content": "sys"},
		{"role": "assistant", "content": nil, "tool_calls": []map[string]any{
			{"id": "c1", "type": "function", "function": map[string]any{"name": "Mihani_Write_File", "arguments": strings.Repeat("y", 80_000)}},
		}},
	})
	if n := a.historyTokens(); n < 20_000 {
		t.Fatalf("historyTokens = %d: a 80k-character tool call argument was invisible", n)
	}
	if a.schemaTokens() == 0 {
		t.Fatal("tool schemas ship with every request but were not counted")
	}
}

// While the model is thinking/writing, the number used to sit frozen at the
// last completed request. A usage event has to arrive mid-stream.
func TestMeterMovesWhileTheReplyStreams(t *testing.T) {
	server := sseServer(t, func(w io.Writer) {
		sse(w,
			`{"choices":[{"delta":{"content":"first "}}]}`,
			`{"choices":[{"delta":{"content":"second "}}]}`,
			`{"choices":[{"delta":{"content":"third"}}]}`,
			"[DONE]")
	})
	defer server.Close()
	a := Agent{Cfg: meterConfig(server, "openai"), Root: t.TempDir(), Client: server.Client()}
	var got capture
	if err := a.Send(context.Background(), "hi", "build", alwaysAllow, got.handle); err != nil {
		t.Fatal(err)
	}
	firstUsage, lastText := -1, -1
	for i, kind := range got.kinds {
		if kind == "usage" && firstUsage < 0 {
			firstUsage = i
		}
		if kind == "text" {
			lastText = i
		}
	}
	if firstUsage < 0 {
		t.Fatal("the context meter never moved during the stream")
	}
	if firstUsage > lastText {
		t.Fatalf("meter only updated after the reply ended (usage at %d, last text at %d)", firstUsage, lastText)
	}
	// Control: the frozen-meter bug would leave a single trailing usage event,
	// so a mid-stream one has to carry a real number.
	if got.tokens[0] <= 0 {
		t.Fatalf("mid-stream usage event carried no context size: %+v", got.tokens)
	}
}

func withIdleTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	prev := streamIdleTimeout
	streamIdleTimeout = d
	t.Cleanup(func() { streamIdleTimeout = prev })
}

// A stream that goes quiet is dropped as a retriable timeout — the reconnect
// loop picks it up — and never reported as if the user had cancelled.
func TestStalledStreamIsRetriable(t *testing.T) {
	withIdleTimeout(t, 60*time.Millisecond)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		sse(w, `{"choices":[{"delta":{"content":"thinking so far"}}]}`)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		// Go quiet forever: the handler ends when the client gives up on the
		// stream, so a missing watchdog fails loudly instead of deadlocking on
		// server.Close().
		select {
		case <-r.Context().Done():
		case <-time.After(20 * time.Second):
		}
	}))
	defer server.Close()

	a := Agent{Cfg: meterConfig(server, "openai"), Root: t.TempDir(), Client: server.Client()}
	err := a.Send(context.Background(), "hi", "build", alwaysAllow, func(Event) {})
	if err == nil {
		t.Fatal("a stream that stopped sending data was treated as a finished reply")
	}
	if !Retriable(err) {
		t.Fatalf("a stalled stream must reconnect, got %T: %v", err, err)
	}
	if !strings.Contains(DescribeError(err), "went quiet") {
		t.Fatalf("the user should be told the model stopped sending, got %q", DescribeError(err))
	}
}

// Control for the watchdog: a reply that keeps trickling in must be allowed to
// run far longer than the idle limit. This is exactly what the old whole-request
// deadline killed, which the user saw as unexplained reconnects mid-thought.
func TestLongButLiveStreamIsNotCutOff(t *testing.T) {
	withIdleTimeout(t, 200*time.Millisecond)
	server := sseServer(t, func(w io.Writer) {
		f, _ := w.(http.Flusher)
		for i := 0; i < 12; i++ {
			sse(w, `{"choices":[{"delta":{"content":"chunk"}}]}`)
			if f != nil {
				f.Flush()
			}
			time.Sleep(40 * time.Millisecond)
		}
		sse(w, "[DONE]")
	})
	defer server.Close()
	a := Agent{Cfg: meterConfig(server, "openai"), Root: t.TempDir(), Client: server.Client()}
	start := time.Now()
	err := a.Send(context.Background(), "hi", "build", alwaysAllow, func(Event) {})
	if err != nil {
		t.Fatalf("a healthy %s-long stream was dropped: %v", time.Since(start), err)
	}
	if time.Since(start) < 200*time.Millisecond {
		t.Fatalf("the stream finished in %s — the test never outlived the idle limit, so it proved nothing", time.Since(start))
	}
}

// A user interrupt must stay a cancel (never retried), even with the watchdog
// watching the same context.
func TestUserInterruptIsStillACancel(t *testing.T) {
	withIdleTimeout(t, time.Hour)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		sse(w, `{"choices":[{"delta":{"content":"working"}}]}`)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-time.After(20 * time.Second):
		}
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	a := Agent{Cfg: meterConfig(server, "openai"), Root: t.TempDir(), Client: server.Client()}
	done := make(chan error, 1)
	go func() { done <- a.Send(ctx, "hi", "build", alwaysAllow, func(Event) {}) }()
	time.Sleep(150 * time.Millisecond)
	cancel()
	err := <-done
	if err == nil {
		t.Fatal("cancelling mid-stream was swallowed")
	}
	if Retriable(err) {
		t.Fatalf("a user interrupt must not reconnect, got %T: %v", err, err)
	}
}

// Anthropic-format usage reports cached prompt tokens separately. Reading only
// input_tokens is what kept the meter pinned near 10k no matter how long the
// session ran.
func TestAnthropicMeterCountsCachedPromptTokens(t *testing.T) {
	server := sseServer(t, func(w io.Writer) {
		fmt.Fprint(w, `data: {"type":"message_start","message":{"usage":{"input_tokens":900,"cache_read_input_tokens":150000,"cache_creation_input_tokens":200}}}`+"\n\n")
		fmt.Fprint(w, `data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`+"\n\n")
		fmt.Fprint(w, `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}`+"\n\n")
		fmt.Fprint(w, `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	defer server.Close()
	a := Agent{Cfg: meterConfig(server, "anthropic"), Root: t.TempDir(), Client: server.Client()}
	var got capture
	if err := a.Send(context.Background(), "hi", "build", alwaysAllow, got.handle); err != nil {
		t.Fatal(err)
	}
	if got.lastUse.InputTok != 151100 {
		t.Fatalf("cached prompt tokens were dropped: input = %d, want 151100", got.lastUse.InputTok)
	}
	if got.lastUse.Tokens < 151105 {
		t.Fatalf("meter = %d, want the full cached context", got.lastUse.Tokens)
	}
}

// Rewinding the conversation has to rewind the reading too, otherwise a
// reconnect shows a context size the model no longer has.
func TestTrimHistoryRecountsTheMeter(t *testing.T) {
	a := Agent{Cfg: offlineConfig("openai"), Root: t.TempDir()}
	a.Restore([]map[string]any{
		{"role": "system", "content": "sys"},
		{"role": "user", "content": "first"},
		{"role": "assistant", "content": strings.Repeat("z", 40_000)},
		{"role": "user", "content": "second"},
		{"role": "assistant", "content": strings.Repeat("w", 40_000)},
	})
	if a.Tokens() <= 0 {
		t.Fatalf("a restored session reported %d tokens — the meter was never re-derived", a.Tokens())
	}
	full := a.Tokens()
	a.TrimHistory(2)
	if a.Tokens() >= full {
		t.Fatalf("dropping %d of 5 history entries left the meter at %d (was %d)", 3, a.Tokens(), full)
	}
	if a.Tokens() != a.historyTokens() {
		t.Fatalf("meter %d does not match the %d tokens actually stored", a.Tokens(), a.historyTokens())
	}
}

// A small context window must not be fed a history sized for a 200k model: the
// request is rejected, and what the user sees is the app reconnecting over and
// over.
func TestCompactionFollowsTheConfiguredWindow(t *testing.T) {
	fresh := func() []map[string]any {
		return []map[string]any{
			{"role": "system", "content": "sys"},
			{"role": "user", "content": "read it"},
			{"role": "tool", "tool_call_id": "c1", "content": strings.Repeat("t", 100_000)},
		}
	}
	cfg := offlineConfig("openai")
	small := cfg
	small.ContextWindow = 8_000
	a := Agent{Cfg: small, Root: t.TempDir()}
	a.Restore(fresh())
	a.compactHistory()
	if kept := len(fmt.Sprint(a.History()[2]["content"])); kept > 1_000 {
		t.Fatalf("an 8k-token window was handed %d bytes of tool output, which the provider will reject", kept)
	}

	// Control: the shipped 200k window keeps the old ceiling, so ordinary
	// sessions are not newly trimmed by this change.
	wide := cfg
	wide.ContextWindow = 200_000
	b := Agent{Cfg: wide, Root: t.TempDir()}
	b.Restore(fresh())
	b.compactHistory()
	if kept := len(fmt.Sprint(b.History()[2]["content"])); kept != 100_000 {
		t.Fatalf("the default window started trimming at %d bytes instead of 240k", kept)
	}
}

// The prompt-based path used to append a whole system prompt and tool catalog
// per Send, so every retry grew the context by another copy.
func TestPromptBasedPathKeepsOneSystemEntry(t *testing.T) {
	server := sseServer(t, func(w io.Writer) {
		sse(w, `{"choices":[{"delta":{"content":"nothing to do"}}]}`, "[DONE]")
	})
	defer server.Close()
	off := false
	cfg := config.Config{
		CurrentProvider: "p", CurrentModel: "m", MaxTokens: 100, ContextWindow: 200_000,
		Providers: map[string]config.Provider{"p": {Type: "openai", BaseURL: server.URL, NativeTools: &off}},
	}
	a := Agent{Cfg: cfg, Root: t.TempDir(), Client: server.Client()}
	for i := 0; i < 3; i++ {
		if err := a.Send(context.Background(), fmt.Sprintf("turn %d", i), "build", alwaysAllow, func(Event) {}); err != nil {
			t.Fatal(err)
		}
	}
	systems := 0
	for _, msg := range a.History() {
		if msg["role"] == "system" {
			systems++
		}
	}
	if systems != 1 {
		t.Fatalf("%d system entries in history: the prompt and tool catalog are being re-sent every turn", systems)
	}
}
