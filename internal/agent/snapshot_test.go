package agent

import (
	"strings"
	"testing"
)

// The sidebar redraws while a turn runs, and the turn rewrites stored messages
// in place (compaction, history repair). Run with -race; without the snapshot
// this aborted the process with "concurrent map iteration and map write".
func TestUIReadsDuringTurnDoNotTouchLiveHistory(t *testing.T) {
	a := &Agent{}
	long := strings.Repeat("x", 4000)
	a.history = []map[string]any{{"role": "tool", "tool_call_id": "1", "content": long}}

	done := a.BeginTurn()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		defer done()
		for i := 0; i < 200; i++ {
			a.history = append(a.history, map[string]any{"role": "tool", "tool_call_id": "n", "content": long})
			a.compactHistoryAt(0)
			a.publish()
		}
	}()
	for running := true; running; {
		select {
		case <-finished:
			running = false
		default:
		}
		_ = a.ContextBreakdown()
		for _, m := range a.SessionHistory() {
			_ = serialized(m)
		}
	}

	if got := len(a.SessionHistory()); got != 201 {
		t.Fatalf("after the turn the live history must be returned, got %d messages", got)
	}
}
