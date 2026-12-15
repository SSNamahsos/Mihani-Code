package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
)

// perfLabel renders a compact live TPS + cache-hit pill for the status bar.
func (m *Model) perfLabel() string {
	st := m.sessionStats
	if st.Steps == 0 && m.agent != nil {
		st = m.agent.Stats()
	}
	if st.Steps == 0 {
		return ""
	}
	var parts []string
	if tps := st.AvgTPS(); tps > 0 {
		parts = append(parts, lipgloss.NewStyle().Foreground(colCyan).Render(fmt.Sprintf("%.0f tok/s", tps)))
	}
	if st.CacheReported {
		pct := st.CacheHitPct()
		style := lipgloss.NewStyle().Foreground(colDim)
		if pct >= 70 {
			style = lipgloss.NewStyle().Foreground(colGreen)
		} else if pct >= 30 {
			style = lipgloss.NewStyle().Foreground(colAmber)
		}
		parts = append(parts, style.Render(fmt.Sprintf("cache %.0f%%", pct)))
	}
	return strings.Join(parts, " · ")
}

// statsReport formats the full session telemetry & context breakdown card
// displayed by /stats.
func (m *Model) statsReport() string {
	st := m.sessionStats
	if m.agent != nil {
		if live := m.agent.Stats(); live.Steps >= st.Steps {
			st = live
		}
	}
	window := m.cfg.ContextWindow
	if window <= 0 {
		window = 200_000
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Session statistics                %d turns · %d steps\n", st.Turns, st.Steps)
	fmt.Fprintf(&b, "  LLM time                        %s\n", formatShortDuration(st.LLMDuration))
	fmt.Fprintf(&b, "  Tool time                       %s\n", formatShortDuration(st.ToolDuration))
	if st.TTFTCount > 0 {
		fmt.Fprintf(&b, "  Avg time to first token (TTFT)  %s\n", formatShortDuration(st.AvgTTFT()))
	} else {
		b.WriteString("  Avg time to first token (TTFT)  -\n")
	}
	if tps := st.AvgTPS(); tps > 0 {
		fmt.Fprintf(&b, "  Tokens per second (TPS)         %.1f tok/s\n", tps)
	} else {
		b.WriteString("  Tokens per second (TPS)         -\n")
	}

	b.WriteString("\n")
	fmt.Fprintf(&b, "Token usage                       %s tok\n", formatCommaInt64(st.TotalTokens()))
	if st.CacheReported {
		fmt.Fprintf(&b, "  Cache hit                       %.0f%%\n", st.CacheHitPct())
	} else {
		b.WriteString("  Cache hit                       not reported by provider\n")
	}
	fmt.Fprintf(&b, "  Uncached input                  %s tok\n", formatCommaInt64(st.UncachedInputTok()))
	fmt.Fprintf(&b, "  Cached input                    %s tok\n", formatCommaInt64(st.CachedInputTok))
	fmt.Fprintf(&b, "  Output                          %s tok\n", formatCommaInt64(st.TotalOutputTok))

	b.WriteString("\n")
	used := m.tokens
	var sysTok, toolTok, msgTok int
	if m.agent != nil {
		bd := m.agent.ContextBreakdown()
		sysTok, toolTok, msgTok = bd.SystemTokens, bd.ToolSchemaTokens, bd.MessageTokens
		if bd.TotalTokens > used {
			used = bd.TotalTokens
		}
	}
	pct := float64(used) / float64(window) * 100
	fmt.Fprintf(&b, "Context breakdown                 %sk / %sk (%.0f%%)\n", formatK(used), formatK(window), pct)
	fmt.Fprintf(&b, "  System prompt                   ~%sk\n", formatK(sysTok))
	fmt.Fprintf(&b, "  Tool definitions                ~%sk\n", formatK(toolTok))
	fmt.Fprintf(&b, "  Messages                        ~%sk", formatK(msgTok))
	return b.String()
}

func formatShortDuration(d time.Duration) string {
	if d <= 0 {
		return "0s"
	}
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	if d < time.Minute {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	mins := int(d / time.Minute)
	secs := int((d % time.Minute) / time.Second)
	return fmt.Sprintf("%dm%02ds", mins, secs)
}

func formatBigTokens(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fK", float64(n)/1_000)
	default:
		return fmt.Sprint(n)
	}
}

func formatCommaInt64(n int64) string {
	neg := n < 0
	if neg {
		n = -n
	}
	s := fmt.Sprint(n)
	if len(s) <= 3 {
		if neg {
			return "-" + s
		}
		return s
	}
	var out strings.Builder
	if neg {
		out.WriteByte('-')
	}
	rem := len(s) % 3
	if rem > 0 {
		out.WriteString(s[:rem])
		if len(s) > rem {
			out.WriteByte(',')
		}
	}
	for i := rem; i < len(s); i += 3 {
		if i > rem {
			out.WriteByte(',')
		}
		out.WriteString(s[i : i+3])
	}
	return out.String()
}
