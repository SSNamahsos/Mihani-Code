package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// CompactSmart asks the active model to summarize older conversation turns into
// a compact, structured handoff while keeping the most recent turns verbatim.
// If the model cannot be reached or the history is too short, it falls back
// cleanly to CompactNow().
func (a *Agent) CompactSmart(ctx context.Context) string {
	p, ok := a.Cfg.Providers[a.Cfg.CurrentProvider]
	if !ok || len(a.history) < 4 {
		return a.CompactNow()
	}

	before := 0
	for _, msg := range a.history {
		before += contentSize(msg["content"])
	}

	// Preserve leading system prompt (if present) and the most recent tail.
	startIdx := 0
	var sysMsg map[string]any
	if len(a.history) > 0 && fmt.Sprint(a.history[0]["role"]) == "system" {
		sysMsg = a.history[0]
		startIdx = 1
	}

	// Keep the last user+assistant exchange if possible; summarize everything earlier.
	keepTail := 2
	if len(a.history)-startIdx <= keepTail+1 {
		return a.CompactNow()
	}
	toSummarize := a.history[startIdx : len(a.history)-keepTail]
	tail := a.history[len(a.history)-keepTail:]

	// Ensure tail does not start with an orphaned tool message.
	for len(tail) > 0 && fmt.Sprint(tail[0]["role"]) == "tool" {
		toSummarize = append(toSummarize, tail[0])
		tail = tail[1:]
	}
	if len(toSummarize) == 0 {
		return a.CompactNow()
	}

	transcript := renderTranscriptForSummary(toSummarize, 48_000)
	summaryPrompt := "Summarize this earlier coding session into a concise, factual handoff so the assistant can continue seamlessly without re-reading everything. Use bullet sections:\n" +
		"- **Goal**: what the user is trying to accomplish\n" +
		"- **Key Findings**: important file paths, symbols, and constraints discovered\n" +
		"- **Changes Made**: files created, edited, or deleted\n" +
		"- **Decisions & Open Tasks**: agreed design choices and remaining work\n\n" +
		"Keep it under 400 words. Do not invent facts.\n\nEarlier conversation:\n" + transcript

	sumCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()

	summary, err := a.requestSummary(sumCtx, p, summaryPrompt)
	if err != nil || strings.TrimSpace(summary) == "" {
		return a.CompactNow()
	}

	newHistory := make([]map[string]any, 0, len(tail)+3)
	if sysMsg != nil {
		newHistory = append(newHistory, sysMsg)
	}
	newHistory = append(newHistory,
		map[string]any{
			"role":    "user",
			"content": "[Compacted earlier conversation summary]\n" + strings.TrimSpace(summary),
		},
		map[string]any{
			"role":    "assistant",
			"content": "Understood — I have the compacted context and will continue from here.",
		},
	)
	newHistory = append(newHistory, tail...)
	a.history = newHistory
	a.sanitizeHistory()
	if p.Type == "anthropic" {
		a.sanitizeAnthropicHistory()
	}
	a.recount()

	after := 0
	for _, msg := range a.history {
		after += contentSize(msg["content"])
	}
	freed := before - after
	if freed < 0 {
		freed = 0
	}
	return fmt.Sprintf("smart compacted: %d -> %d chars of context (%d freed, %d messages summarized)",
		before, after, freed, len(toSummarize))
}

func (a *Agent) requestSummary(ctx context.Context, p interface{ UseNativeTools() bool }, prompt string) (string, error) {
	prov := a.Cfg.Providers[a.Cfg.CurrentProvider]
	helper := &Agent{
		Cfg:    a.Cfg,
		Root:   a.Root,
		Client: a.Client,
	}
	helper.history = []map[string]any{
		{"role": "system", "content": "You produce concise, accurate technical session summaries."},
		{"role": "user", "content": prompt},
	}
	noop := func(Event) {}
	if prov.Type == "anthropic" {
		helper.history = []map[string]any{{"role": "user", "content": prompt}}
		msg, _, _, _, _, err := helper.anthropicRequest(ctx, prov, "ask", noop)
		if err != nil {
			return "", err
		}
		return extractAssistantText(msg), nil
	}
	text, _, _, _, err := helper.openAIChatText(ctx, prov, noop)
	return text, err
}

func extractAssistantText(msg map[string]any) string {
	switch c := msg["content"].(type) {
	case string:
		return c
	case []map[string]any:
		var parts []string
		for _, item := range c {
			if fmt.Sprint(item["type"]) == "text" {
				if t, ok := item["text"].(string); ok && t != "" {
					parts = append(parts, t)
				}
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func renderTranscriptForSummary(msgs []map[string]any, maxChars int) string {
	var b strings.Builder
	for _, m := range msgs {
		role := fmt.Sprint(m["role"])
		var text string
		switch c := m["content"].(type) {
		case string:
			text = c
		default:
			if t, imgCount, isToolRes := ExtractUserParts(c); !isToolRes && (imgCount > 0 || t != "") {
				if imgCount > 0 {
					prefix := fmt.Sprintf("[%d attached image(s)]", imgCount)
					if t != "" {
						text = prefix + " " + t
					} else {
						text = prefix
					}
				} else {
					text = t
				}
			} else if raw, err := json.Marshal(c); err == nil {
				text = string(raw)
			}
		}
		text = clip(strings.TrimSpace(text), 1500)
		if text == "" {
			continue
		}
		line := fmt.Sprintf("[%s]: %s\n", role, text)
		if b.Len()+len(line) > maxChars {
			b.WriteString("…[earlier lines truncated]\n")
			break
		}
		b.WriteString(line)
	}
	return b.String()
}
