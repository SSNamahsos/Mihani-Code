package agent

import "sync"

// turnView is what the UI may read while a turn goroutine owns the history. The
// turn rewrites stored messages in place, so reading them from another
// goroutine aborts the whole process; the UI gets copies instead.
type turnView struct {
	mu        sync.Mutex
	running   int
	history   []map[string]any
	breakdown ContextBreakdown
}

// BeginTurn hands the history over to a turn. Call it before starting the turn
// goroutine, and call the returned func from that goroutine once it is done
// with the agent, retries included.
func (a *Agent) BeginTurn() (done func()) {
	history, breakdown := cloneHistory(a.history), a.liveBreakdown()
	a.view.mu.Lock()
	defer a.view.mu.Unlock()
	a.view.running++
	a.view.history, a.view.breakdown = history, breakdown
	return func() {
		a.view.mu.Lock()
		defer a.view.mu.Unlock()
		a.view.running--
		if a.view.running == 0 {
			a.view.history = nil
		}
	}
}

// publish refreshes the UI's copy. Only the turn goroutine may call it.
func (a *Agent) publish() {
	a.view.mu.Lock()
	running := a.view.running > 0
	a.view.mu.Unlock()
	if !running {
		return
	}
	history, breakdown := cloneHistory(a.history), a.liveBreakdown()
	a.view.mu.Lock()
	defer a.view.mu.Unlock()
	a.view.history, a.view.breakdown = history, breakdown
}

// SessionHistory is the history that is safe to read from the UI goroutine: the
// live one between turns, the last published copy during one.
func (a *Agent) SessionHistory() []map[string]any {
	a.view.mu.Lock()
	defer a.view.mu.Unlock()
	if a.view.running > 0 {
		return a.view.history
	}
	return a.history
}

// ContextBreakdown returns the token breakdown across system prompt, tool
// definitions and conversation messages. Safe to call from the UI goroutine.
func (a *Agent) ContextBreakdown() ContextBreakdown {
	if a == nil {
		return ContextBreakdown{}
	}
	a.view.mu.Lock()
	defer a.view.mu.Unlock()
	if a.view.running > 0 {
		return a.view.breakdown
	}
	return a.liveBreakdown()
}

func cloneHistory(history []map[string]any) []map[string]any {
	if history == nil {
		return nil
	}
	out := make([]map[string]any, len(history))
	for i, m := range history {
		out[i] = cloneValue(m).(map[string]any)
	}
	return out
}

// cloneValue copies the containers a message is built from. Strings and other
// values are immutable and shared.
func cloneValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, item := range x {
			out[k] = cloneValue(item)
		}
		return out
	case []map[string]any:
		return cloneHistory(x)
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = cloneValue(item)
		}
		return out
	}
	return v
}
