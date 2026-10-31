package ui

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The status row is the only place the user can see how much of the session the
// model still holds. It has to be the size of the conversation, not whatever a
// gateway decided to bill for a cached prompt — and it has to move while the
// reply streams instead of sitting on the last finished request.

var headerTokensRe = regexp.MustCompile(`([0-9]+(?:\.[0-9]+)?)(k)? tokens \(`)

// parseHeaderTokens reads the token count off a rendered status row. It is the
// non-fatal half, so a polling condition can use it while the screen is still
// changing under it.
func parseHeaderTokens(frame string) (int, bool) {
	m := headerTokensRe.FindStringSubmatch(stripANSI(frame))
	if m == nil {
		return 0, false
	}
	value, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, false
	}
	if m[2] == "k" {
		value *= 1000
	}
	return int(value + 0.5), true
}

// headerTokens reads the token count off the rendered status row, the way the
// user sees it.
func headerTokens(t *testing.T, frame string) int {
	t.Helper()
	tokens, ok := parseHeaderTokens(frame)
	if !ok {
		t.Fatalf("no context reading in the status row:\n%s", stripANSI(frame))
	}
	return tokens
}

func TestE2EContextMeterTracksTheSession(t *testing.T) {
	const toolRounds = 8
	var mu sync.Mutex
	calls := 0
	handler := func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		// A caching gateway bills only the uncached tail: the same ~930 tokens
		// however much the session actually holds.
		const billed = `"usage":{"prompt_tokens":900,"completion_tokens":30,"total_tokens":930}`
		if n <= toolRounds {
			fmt.Fprintf(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c%d","function":{"name":"read_file","arguments":"{\"path\":\"big.txt\"}"}}]}}]}`+"\n\n", n)
			fmt.Fprintf(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}],%s}`+"\n\n", billed)
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"that is the whole file"}}]}`+"\n\n")
		fmt.Fprintf(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}],%s}`+"\n\n", billed)
		fmt.Fprint(w, "data: [DONE]\n\n")
	}

	d, srv := newE2EWithServer(t, 100, 30, handler)
	defer srv.Close()
	defer d.quit()
	d.waitFor("first frame", func(s string) bool { return strings.TrimSpace(stripANSI(s)) != "" })

	// Each read lands a full tool result in history. Sized to stay under the
	// 240k-char compaction budget, so what the meter has to track is an ordinary
	// long session rather than a compacted one.
	if err := os.WriteFile(filepath.Join(d.m.root, "big.txt"), []byte(strings.Repeat("context ", 2_000)), 0600); err != nil {
		t.Fatal(err)
	}

	d.typeText("read big.txt over and over until you have it all")
	d.send("\r")
	d.waitForState("turn completed", func(r probeResult) bool {
		return strings.Contains(r.blockText, "that is the whole file")
	})

	// Control on the other side of the same fix: the conversation really did
	// grow, so a meter pinned to the gateway's 930 billed tokens is provably
	// wrong here rather than merely small.
	stored := d.m.agent.Tokens()
	if stored < 10_000 {
		t.Fatalf("%d tokens of history after %d tool rounds — the session never got big enough to prove anything", stored, toolRounds)
	}
	shown := headerTokens(t, d.screen())
	if diff := shown - stored; diff > 100 || diff < -100 {
		t.Fatalf("status row shows %d tokens but the agent holds %d", shown, stored)
	}
	if shown <= 1_000 {
		t.Fatalf("status row shows %d tokens: the meter reported the gateway's cached-prompt bill, so the session looked forgotten", shown)
	}

	// A second turn must not read as a reset either.
	startBlocks := d.state().blocks
	d.send("\x1b")
	d.typeText("and now summarise it")
	d.send("\r")
	d.waitForState("second turn completed", func(r probeResult) bool {
		return !r.busy && r.blocks > startBlocks
	})
	if after := headerTokens(t, d.screen()); after < shown {
		t.Fatalf("meter dropped from %d to %d tokens between turns — the reading reset as if the AI forgot the session", shown, after)
	}
}

// The number has to climb while the reply is still streaming, not only once it
// lands: a frozen meter reads to the user as a stalled app.
func TestE2EContextMeterMovesWhileStreaming(t *testing.T) {
	hold := make(chan struct{})
	handler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"working"}}]}`+"\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		// Keep the stream open until the test has read the meter mid-reply.
		select {
		case <-hold:
		case <-time.After(20 * time.Second):
		}
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":" and that is the end"}}]}`+"\n\n")
		// What a caching gateway bills: a fraction of the session it holds.
		fmt.Fprint(w, `data: {"choices":[{"delta":{}}],"usage":{"prompt_tokens":40,"completion_tokens":2,"total_tokens":42}}`+"\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}

	d, srv := newE2EWithServer(t, 100, 30, handler)
	defer srv.Close()
	defer d.quit()
	d.waitFor("first frame", func(s string) bool { return strings.TrimSpace(stripANSI(s)) != "" })

	// 30k tokens of stored history, against the 42 tokens this request bills.
	d.m.agent.Restore([]map[string]any{
		{"role": "system", "content": "you are a coding agent"},
		{"role": "user", "content": strings.Repeat("x", 120_000)},
	})
	d.typeText("carry on")
	d.send("\r")

	// The reading must already be the real one while the reply is in flight:
	// "working" on screen, "the end" not yet.
	d.waitFor("meter moving mid-stream", func(frame string) bool {
		text := stripANSI(frame)
		tokens, ok := parseHeaderTokens(text)
		return ok && tokens >= 25_000 && strings.Contains(text, "working") && !strings.Contains(text, "the end")
	})
	close(hold)
	d.waitForState("reply finished", func(r probeResult) bool {
		return strings.Contains(r.blockText, "that is the end")
	})
	if seen := headerTokens(t, d.screen()); seen < 25_000 {
		t.Fatalf("status row shows %d tokens against 30k tokens of stored history", seen)
	}
}
