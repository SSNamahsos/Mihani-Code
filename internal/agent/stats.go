package agent

import (
	"fmt"
	"sync"
	"time"
)

// ContextBreakdown splits the current active context window into its three
// components (system prompt, tool definitions, and conversation messages).
type ContextBreakdown struct {
	SystemTokens     int
	ToolSchemaTokens int
	MessageTokens    int
	TotalTokens      int
	WindowTokens     int
}

// SessionStats tracks cumulative performance and token metrics across a session
// (turns, steps, LLM time, tool time, TTFT, TPS, and prompt cache hit rate).
type SessionStats struct {
	Turns          int
	Steps          int
	TotalInputTok  int64
	CachedInputTok int64
	TotalOutputTok int64
	LLMDuration    time.Duration
	GenDuration    time.Duration
	ToolDuration   time.Duration
	TTFTTotal      time.Duration
	TTFTCount      int
	LastTPS        float64
	LastTTFT       time.Duration
	CacheReported  bool
}

// TotalTokens returns cumulative input + output tokens across the session.
func (s SessionStats) TotalTokens() int64 {
	return s.TotalInputTok + s.TotalOutputTok
}

// UncachedInputTok returns non-cached input tokens.
func (s SessionStats) UncachedInputTok() int64 {
	u := s.TotalInputTok - s.CachedInputTok
	if u < 0 {
		return 0
	}
	return u
}

// CacheHitPct returns prompt cache hit rate in [0, 100].
func (s SessionStats) CacheHitPct() float64 {
	if s.TotalInputTok <= 0 || s.CachedInputTok <= 0 {
		return 0
	}
	pct := float64(s.CachedInputTok) / float64(s.TotalInputTok) * 100
	if pct > 100 {
		return 100
	}
	return pct
}

// AvgTTFT returns the mean time to first token across completed steps.
func (s SessionStats) AvgTTFT() time.Duration {
	if s.TTFTCount <= 0 {
		return 0
	}
	return s.TTFTTotal / time.Duration(s.TTFTCount)
}

// AvgTPS returns the average output tokens per second across generation time,
// falling back to LastTPS if only one step ran.
func (s SessionStats) AvgTPS() float64 {
	if s.GenDuration > 100*time.Millisecond && s.TotalOutputTok > 0 {
		return float64(s.TotalOutputTok) / s.GenDuration.Seconds()
	}
	return s.LastTPS
}

type statsTracker struct {
	mu    sync.Mutex
	stats SessionStats
}

func (st *statsTracker) reset() {
	st.mu.Lock()
	st.stats = SessionStats{}
	st.mu.Unlock()
}

func (st *statsTracker) addTurn() {
	st.mu.Lock()
	st.stats.Turns++
	st.mu.Unlock()
}

func (st *statsTracker) addToolDuration(d time.Duration) {
	if d <= 0 {
		return
	}
	st.mu.Lock()
	st.stats.ToolDuration += d
	st.mu.Unlock()
}

func (st *statsTracker) recordStep(inTok, cachedTok, outTok, responseChars int, totalDur, ttft, genDur time.Duration) SessionStats {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.stats.Steps++
	if inTok > 0 {
		st.stats.TotalInputTok += int64(inTok)
	}
	if cachedTok > 0 {
		if inTok > 0 && cachedTok > inTok {
			cachedTok = inTok
		}
		st.stats.CachedInputTok += int64(cachedTok)
		st.stats.CacheReported = true
	}
	effectiveOut := outTok
	if effectiveOut <= 0 && responseChars > 0 {
		effectiveOut = responseChars / 4
		if effectiveOut < 1 {
			effectiveOut = 1
		}
	}
	if effectiveOut > 0 {
		st.stats.TotalOutputTok += int64(effectiveOut)
	}
	if totalDur > 0 {
		st.stats.LLMDuration += totalDur
	}
	if ttft > 0 {
		st.stats.TTFTTotal += ttft
		st.stats.TTFTCount++
		st.stats.LastTTFT = ttft
	}
	if genDur > 50*time.Millisecond && effectiveOut > 0 {
		st.stats.GenDuration += genDur
		st.stats.LastTPS = float64(effectiveOut) / genDur.Seconds()
	} else if totalDur > 50*time.Millisecond && effectiveOut > 0 {
		st.stats.GenDuration += totalDur
		st.stats.LastTPS = float64(effectiveOut) / totalDur.Seconds()
	}
	return st.stats
}

func (st *statsTracker) snapshot() SessionStats {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.stats
}

// Stats returns a thread-safe snapshot of the agent's cumulative session metrics.
func (a *Agent) Stats() SessionStats {
	if a == nil {
		return SessionStats{}
	}
	return a.stats.snapshot()
}

// ContextBreakdown returns the live token breakdown across system prompt,
// tool definitions, and conversation messages.
func (a *Agent) ContextBreakdown() ContextBreakdown {
	if a == nil {
		return ContextBreakdown{}
	}
	bd := ContextBreakdown{WindowTokens: a.contextWindow()}
	p, ok := a.Cfg.Providers[a.Cfg.CurrentProvider]
	if ok && p.UseNativeTools() {
		if p.Type == "anthropic" {
			bd.ToolSchemaTokens = estimateTokens(serialized(a.anthropicTools()))
			bd.SystemTokens = estimateTokens(SystemPrompt(a.mode, a.Root))
		} else {
			bd.ToolSchemaTokens = estimateTokens(serialized(a.openAITools()))
		}
	}
	for _, m := range a.history {
		role := fmt.Sprint(m["role"])
		if role == "system" {
			bd.SystemTokens += estimateMessageTokens(m)
		} else {
			bd.MessageTokens += estimateMessageTokens(m)
		}
	}
	bd.TotalTokens = bd.SystemTokens + bd.ToolSchemaTokens + bd.MessageTokens
	if a.tokens > bd.TotalTokens {
		bd.TotalTokens = a.tokens
	}
	return bd
}
