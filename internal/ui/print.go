package ui

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/SSNamahsos/Mihani-Code/internal/agent"
	"github.com/SSNamahsos/Mihani-Code/internal/config"
	"github.com/SSNamahsos/Mihani-Code/internal/tools"
	"github.com/SSNamahsos/Mihani-Code/internal/usage"
)

// RunPrint executes one prompt headlessly: assistant text streams to stdout,
// progress goes to stderr, and the process exits when the turn completes.
func RunPrint(cfg config.Config, prompt string, imagePaths ...string) error {
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	var images []agent.ImageAttachment
	for _, p := range imagePaths {
		if strings.TrimSpace(p) == "" {
			continue
		}
		att, err := agent.LoadImageFile(p, root)
		if err != nil {
			return err
		}
		images = append(images, att)
	}
	images, warnings := extractImageMentions(prompt, root, images)
	for _, w := range warnings {
		fmt.Fprintf(os.Stderr, "· warning: %s\n", w)
	}
	expanded := expandMentions(prompt, root)
	// The Mihani provider runs on the signed-in account's API key; there is no
	// shared embedded key or local budget any more. Say so clearly in headless
	// mode instead of failing later with an opaque 401.
	if cfg.IsBuiltinProvider(cfg.CurrentProvider) {
		if !cfg.SignedIn() {
			return fmt.Errorf("the Mihani provider needs a signed-in account — run `mihani` and use /login first (Plus or higher includes API access)")
		}
		if !cfg.PlanAllowsAPI() {
			return fmt.Errorf("your Mihani plan (%s) does not include API access — upgrade to Plus or higher, then run /login again", cfg.PlanName())
		}
	}
	kind := usage.Personal
	a := &agent.Agent{Cfg: cfg, Root: root}
	a.MaxIterations = cfg.MaxIterations

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	// Same automatic reconnect as the TUI: retriable provider failures
	// (network drop, 5xx/429/408, empty dropped responses) are retried
	// with growing backoff so headless runs don't die on one flaky stream.
	var lastErr error
	soft := 0
	before := len(a.History())
	for attempt := 1; attempt <= maxTurnAttempts; attempt++ {
		if attempt > 1 {
			delay := turnBackoffs[minInt(attempt-2, len(turnBackoffs)-1)]
			reason := ""
			if lastErr != nil {
				reason = " (" + truncateText(firstLine(agent.DescribeError(lastErr)), 90) + ")"
			}
			fmt.Fprintf(os.Stderr, "· reconnecting %d/%d%s · retry in %ds\n", attempt, maxTurnAttempts, reason, int(delay.Seconds()))
			select {
			case <-time.After(delay):
			case <-ctx.Done():
				return ctx.Err()
			}
			a.ForceFreshConnection()
		}
		approveFn := func(name string, input map[string]any) bool {
			if cfg.MihaniMode || cfg.AutoConfirm {
				return true
			}
			canon := tools.Normalize(name)
			if cfg.Permissions["shell"] == "allow" && canon == tools.ToolBash {
				return true
			}
			if cfg.AllowsTool(canon, input) {
				return true
			}
			return !tools.Lookup(name).Dangerous
		}
		emitFn := func(ev agent.Event) {
			switch ev.Kind {
			case "text":
				fmt.Print(ev.Text)
			case "tool_start":
				detail := summarizeInput(ev.Tool, ev.Input)
				if detail != "" {
					fmt.Fprintf(os.Stderr, "· %s %s\n", ev.Tool, detail)
				} else {
					fmt.Fprintf(os.Stderr, "· %s\n", ev.Tool)
				}
			case "tool_done":
				if strings.HasPrefix(ev.ToolResult, "ERROR") {
					fmt.Fprintf(os.Stderr, "✗ %s\n", firstLine(ev.ToolResult))
				}
			case "usage":
				if ev.CostUSD > 0 {
					usage.Add(usage.Entry{
						Time:     time.Now(),
						Provider: cfg.CurrentProvider,
						Model:    cfg.CurrentModel,
						Input:    ev.InputTok,
						Output:   ev.OutputTok,
						CostUSD:  ev.CostUSD,
						KeyKind:  keyKindOf(cfg, kind),
					})
					fmt.Fprintf(os.Stderr, "$ %.4f this request · %.2f today\n",
						ev.CostUSD, usage.WindowSumFor(cfg.CurrentProvider, usage.Embedded))
				}
			}
		}
		if attempt > 1 && a.HasTurnProgress(before) {
			a.SanitizeForResume()
			lastErr = a.ResumeTurn(ctx, "build", approveFn, emitFn)
		} else {
			if attempt > 1 {
				a.TrimHistory(before)
			}
			lastErr = a.SendWithImages(ctx, expanded, "build", images, approveFn, emitFn)
		}
		if lastErr == nil {
			break
		}
		if ctx.Err() != nil || !agent.Retriable(lastErr) {
			break
		}
		if agent.SoftRetry(lastErr) {
			if soft++; soft >= agent.SoftRetryLimit {
				break
			}
		} else {
			soft = 0
		}
	}
	fmt.Println()
	a.Close()
	return lastErr
}

// keyKindOf attributes local usage tracking. Every provider now runs on the
// user's own credentials (the Mihani account key, or a key they added), so all
// usage is personal.
func keyKindOf(cfg config.Config, fallback string) string {
	return usage.Personal
}
