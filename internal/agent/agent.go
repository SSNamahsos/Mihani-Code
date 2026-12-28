package agent

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SSNamahsos/Mihani-Code/internal/agents"
	"github.com/SSNamahsos/Mihani-Code/internal/config"
	"github.com/SSNamahsos/Mihani-Code/internal/gitx"
	"github.com/SSNamahsos/Mihani-Code/internal/lsp"
	"github.com/SSNamahsos/Mihani-Code/internal/mcp"
	"github.com/SSNamahsos/Mihani-Code/internal/pricing"
	"github.com/SSNamahsos/Mihani-Code/internal/providers"
	"github.com/SSNamahsos/Mihani-Code/internal/repomap"
	"github.com/SSNamahsos/Mihani-Code/internal/secrets"
	"github.com/SSNamahsos/Mihani-Code/internal/skills"
	"github.com/SSNamahsos/Mihani-Code/internal/tools"
)

type Event struct {
	Kind       string
	Text       string
	Tool       string
	Input      map[string]any
	Tokens     int
	MaxTokens  int
	InputTok   int           // input tokens billed for the latest request
	OutputTok  int           // output tokens billed for the latest request
	CachedTok  int           // prompt cache-hit tokens for the latest request
	CostUSD    float64       // USD billed for the latest request (delta, not cumulative)
	Stats      *SessionStats // live cumulative session telemetry snapshot
	ToolCallID string
	ToolResult string
	Iteration  int
	Done       bool
	Approval   chan bool
	Answer     chan string       // Mihani_Ask_User: UI delivers the user's answer over this channel
	Change     *tools.FileChange // populated on successful file write/edit/multi-edit/delete
}

type Agent struct {
	Cfg           config.Config
	Root          string
	Client        *http.Client
	MaxIterations int
	history       []map[string]any
	mcp           map[string]*mcp.Client
	mcpTools      []map[string]any
	tokens        int
	lastFinish    string // finish_reason of the latest request ("stop", "length", "tool_calls")
	mode          string // current mode for this turn (build/plan/research/ask), used for tool gating
	lengthNudges  int    // per-turn continuation nudges after a "length" finish
	proseNudges   int    // per-turn nudges when the model dumps file content as text
	botchedNudges int    // per-turn nudges when a tool call was botched (unparseable)
	argsNudges    int    // per-turn nudges when tool arguments were not valid JSON
	subagentDepth  int    // nesting depth (0 = main agent, >=1 = subagent)
	watch          *idleWatch
	forceFreshConn    bool // next outgoing HTTP request dials a clean TCP/TLS socket
	omitStreamOptions bool // drop optional stream_options after a failed attempt

	view turnView // copies the UI reads while a turn owns history

	lspMu     sync.Mutex
	lspMgr    *lsp.Manager
	sharedLSP bool // true on child subagents borrowing parent's LSP manager

	stats          statsTracker
	lastStepCached int
	lastStepDur    time.Duration
	lastStepTTFT   time.Duration
	lastStepGen    time.Duration
}

// LSP returns the workspace's lazy LSP manager, initializing it on first use.
func (a *Agent) LSP() *lsp.Manager {
	if a == nil || a.Root == "" {
		return nil
	}
	a.lspMu.Lock()
	defer a.lspMu.Unlock()
	if a.lspMgr == nil {
		a.lspMgr = lsp.NewManager(a.Root)
	}
	return a.lspMgr
}

func (a *Agent) Reset()                           { a.history = nil; a.tokens = 0; a.stats.reset() }
func (a *Agent) History() []map[string]any        { return a.history }
func (a *Agent) Restore(history []map[string]any) { a.history = history; a.recount() }
func (a *Agent) Tokens() int                      { return a.tokens }

// TrimHistory reverts the stored conversation to n entries, dropping the
// partial work of a failed turn so a retry re-sends the prompt cleanly.
func (a *Agent) TrimHistory(n int) {
	if n < 0 {
		n = 0
	}
	if n < len(a.history) {
		a.history = a.history[:n]
		a.recount()
	}
}

// recount re-derives the context meter from the history actually stored. It
// runs whenever history shrinks — a reconnect rewind, /compact, a resume — so
// the meter follows the conversation instead of keeping the count of a request
// that no longer describes it.
func (a *Agent) recount() { a.tokens = a.historyTokens() }

func (a *Agent) iterations() int {
	if a.MaxIterations > 0 {
		return a.MaxIterations
	}
	return 40
}

// HasTurnProgress reports whether the current turn (starting after history
// index before) has already completed at least one assistant or tool step.
// Reconnect uses this so a mid-turn drop resumes from the completed tool
// results instead of wiping the entire turn and restarting from scratch.
func (a *Agent) HasTurnProgress(before int) bool {
	if before < 0 {
		before = 0
	}
	for i := before; i < len(a.history); i++ {
		role := fmt.Sprint(a.history[i]["role"])
		if role == "assistant" || role == "tool" {
			return true
		}
	}
	return false
}

// SanitizeForResume prepares stored history to resume an interrupted turn
// without losing completed steps: orphaned tool calls/results are cleaned up,
// and if history ends on an assistant message a brief continuation cue is added
// so strict providers accept the resumed request.
func (a *Agent) SanitizeForResume() {
	a.sanitizeHistory()
	if p, ok := a.Cfg.Providers[a.Cfg.CurrentProvider]; ok && p.Type == "anthropic" {
		a.sanitizeAnthropicHistory()
	}
	if len(a.history) > 0 && fmt.Sprint(a.history[len(a.history)-1]["role"]) == "assistant" {
		a.history = append(a.history, map[string]any{
			"role":    "user",
			"content": "The connection dropped mid-turn. Continue from where you left off without repeating completed work.",
		})
	}
}

// Send runs one full agent turn. mode is one of build, plan, research, ask.
func (a *Agent) Send(ctx context.Context, prompt, mode string, approve func(string, map[string]any) bool, emit func(Event)) error {
	return a.SendWithImages(ctx, prompt, mode, nil, approve, emit)
}

// SendWithImages runs one full agent turn, optionally attaching one or more
// validated images to the user's message.
func (a *Agent) SendWithImages(ctx context.Context, prompt, mode string, images []ImageAttachment, approve func(string, map[string]any) bool, emit func(Event)) error {
	return a.runTurn(ctx, prompt, mode, images, false, approve, emit)
}

// ResumeTurn continues an interrupted turn from the existing history without
// re-appending the user's prompt or discarding completed tool calls.
func (a *Agent) ResumeTurn(ctx context.Context, mode string, approve func(string, map[string]any) bool, emit func(Event)) error {
	return a.runTurn(ctx, "", mode, nil, true, approve, emit)
}

func (a *Agent) runTurn(ctx context.Context, prompt, mode string, images []ImageAttachment, resume bool, approve func(string, map[string]any) bool, emit func(Event)) (err error) {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// A panic anywhere in a turn used to unwind through the tool goroutine and
	// kill the whole TUI (bubbletea restores the terminal and exits), which is
	// the "the CLI crashes" report. Convert it into a normal turn error so the
	// session survives and the user sees a readable message.
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("internal error while running the turn: %v", r)
		}
	}()
	pricing.SetOverrides(a.Cfg.Pricing)
	a.mode = strings.ToLower(mode)
	if !resume {
		a.stats.addTurn()
	}
	a.lengthNudges = 0  // continuation budget is per turn
	a.proseNudges = 0   // prose-dump nudge budget is per turn
	a.botchedNudges = 0 // botched-tool-call nudge budget is per turn
	a.argsNudges = 0    // malformed-arguments nudge budget is per turn
	if err := a.ensureMCP(ctx, emit); err != nil {
		emit(Event{Kind: "activity", Text: "MCP unavailable: " + err.Error()})
	}
	p := a.Cfg.Providers[a.Cfg.CurrentProvider]
	if !p.UseNativeTools() {
		return a.sendPromptBased(ctx, p, prompt, mode, images, resume, approve, emit)
	}
	if p.Type == "anthropic" {
		return a.sendAnthropic(ctx, p, prompt, mode, images, resume, approve, emit)
	}
	return a.sendOpenAI(ctx, p, prompt, mode, images, resume, approve, emit)
}

func (a *Agent) sendOpenAI(ctx context.Context, p config.Provider, prompt, mode string, images []ImageAttachment, resume bool, approve func(string, map[string]any) bool, emit func(Event)) error {
	system := map[string]any{"role": "system", "content": SystemPrompt(mode, a.Root)}
	if len(a.history) == 0 || a.history[0]["role"] != "system" {
		a.history = append([]map[string]any{system}, a.history...)
	} else {
		a.history[0] = system
	}
	if !resume {
		a.history = append(a.history, BuildUserMessage(prompt, images, "openai"))
	}
	for iteration := 1; iteration <= a.iterations(); iteration++ {
		emit(Event{Kind: "activity", Text: "thinking", Iteration: iteration})
		a.compactHistory()
		assistant, calls, apiIn, apiOut, responseChars, parseIssues, err := a.openAIRequestFull(ctx, p, true, emit)
		if err != nil {
			// The response hit the max output token limit: the model was cut
			// off (often mid tool call, leaving unparseable arguments that
			// used to fail the whole turn). Continue the same turn with a
			// nudge to split work into smaller chunks — the user sees the
			// agent carry on instead of a dead red error.
			if errors.Is(err, errTruncated) && a.lastFinish == "length" && a.lengthNudges < 3 {
				a.lengthNudges++
				a.history = append(a.history, map[string]any{"role": "user", "content": "Your previous reply was cut off at the maximum output token limit. " +
					"Continue the task from where it stopped. Split large file writes into several smaller Mihani_Write_File/Mihani_Edit_File calls so one reply never exceeds the limit."})
				emit(Event{Kind: "activity", Text: "continuing (previous reply hit the token limit)"})
				continue
			}
			return err
		}
		a.trackUsage(apiIn, apiOut, responseChars, emit)
		a.history = append(a.history, assistant)
		if len(calls) == 0 && len(parseIssues) > 0 {
			// The model tried to call a tool but its arguments never became
			// valid JSON, and no other call survived. Ask for a resend instead
			// of ending the turn (or retrying the identical request). One
			// bounded repair budget covers both shapes — cut off at the output
			// limit, or malformed JSON — so it can never ping-pong forever.
			if a.argsNudges < 3 {
				a.argsNudges++
				if a.lastFinish == "length" {
					a.lengthNudges++
					a.history = append(a.history, map[string]any{"role": "user", "content": "Your previous reply was cut off at the maximum output token limit, so its tool call never completed. " +
						"Continue the task from where it stopped. Split large file writes into several smaller Mihani_Write_File/Mihani_Edit_File calls so one reply never exceeds the limit."})
					emit(Event{Kind: "activity", Text: "continuing (previous reply hit the token limit)"})
				} else {
					a.history = append(a.history, map[string]any{"role": "user", "content": "Your tool call to " + strings.Join(parseIssues, ", ") +
						" had arguments that were not valid JSON, so it was not run. Call the same tool again with ONE complete, valid JSON object as its arguments " +
						"(double quotes, no trailing commas, no markdown fences). Keep large file content in smaller write calls."})
					emit(Event{Kind: "activity", Text: "nudging: tool arguments were not valid JSON"})
				}
				continue
			}
			// Budget exhausted: stop with a visible explanation. This must NOT
			// be retriable — the reconnect loop would replay the identical
			// request ten times and burn tokens for the same failure.
			emit(Event{Kind: "done", Done: true})
			return errBrokenToolCalls
		}
		if len(calls) == 0 {
			// Defense in depth #2 (build mode): some models still dump file
			// content as plain text instead of calling Mihani_Write_File — the exact
			// "here, save this as index.html" failure mode. A reply cut off
			// at the output token limit is treated the same: it almost always
			// means the model is writing a whole file in one giant reply.
			// Nudge them back to the tools in smaller chunks; the bounded
			// budget prevents nudge loops.
			if c, _ := assistant["content"].(string); c != "" && mode == "build" && a.proseNudges < 3 &&
				(looksLikeCodeDump(c) || (a.lastFinish == "length" && len(c) > 1000)) {
				a.proseNudges++
				reason := "it looks like pasted file content"
				if a.lastFinish == "length" {
					reason = "it was cut off at the maximum output token limit"
				}
				a.history = append(a.history, map[string]any{"role": "user", "content": "Your previous reply " + reason + ". Do not paste file content in chat. " +
					"Use the Mihani_Write_File / Mihani_Edit_File tools to create or modify files instead, " +
					"one file per call, in smaller chunks for large files. Continue the task."})
				emit(Event{Kind: "activity", Text: "nudging: use file tools instead of pasting code"})
				continue
			}
			if c, _ := assistant["content"].(string); c != "" {
				if textCalls, _ := extractToolCalls(c); len(textCalls) > 0 {
					emit(Event{Kind: "activity", Text: "parsing tool call from reply text"})
					var results strings.Builder
					for _, call := range textCalls {
						result, runErr := a.runTool(ctx, call.Name, call.Input, call.ID, approve, emit)
						if runErr != nil {
							return runErr
						}
						status := "ok"
						if strings.HasPrefix(result, "ERROR") || strings.Contains(result, "User declined") {
							status = "error"
						}
						fmt.Fprintf(&results, "<tool_result name=%q id=%q status=%q>\n%s\n</tool_result>\n",
							call.Name, call.ID, status, clip(result, historyToolLimit))
					}
					a.history = append(a.history, map[string]any{"role": "user", "content": results.String()})
					continue
				}
			}
			// Recovery for a BOTCHED tool call: the model tried to call a tool
			// but emitted it in a form Mihani can't parse (e.g. a custom tag like
			// <Longcat_tool_call> instead of the standard block, or malformed JSON).
			// Without this the turn would silently stop with a half-call shown to
			// the user. Nudge it to resend with valid syntax, bounded so we never
			// loop forever.
			if c, _ := assistant["content"].(string); c != "" && a.botchedNudges < 3 {
				if _, perr := extractToolCalls(c); perr != nil || looksLikeBotchedToolCall(c) {
					a.botchedNudges++
					a.history = append(a.history, map[string]any{"role": "user", "content": "Your previous reply tried to call a tool but did not use the required format, so it was not executed. " +
						"To call a tool, end your reply with exactly one block of the form: " +
						"<tool_call>{\"name\": \"tool_name\", \"arguments\": {...}}</tool_call> (valid JSON on one line). " +
						"Available tools: " + toolNames() + ". Please resend the tool call using that exact format. If the task is actually done, simply answer in plain text with no tool_call block."})
					emit(Event{Kind: "activity", Text: "nudging: resend tool call with valid syntax"})
					continue
				}
			}
			if c, _ := assistant["content"].(string); strings.TrimSpace(c) == "" {
				// Empty stream that ended at the token limit: continue the
				// turn with a nudge instead of a dead "empty response" error.
				if a.lastFinish == "length" && a.lengthNudges < 3 {
					a.lengthNudges++
					a.history = append(a.history, map[string]any{"role": "user", "content": "Your previous reply was empty and the stream ended at the maximum output token limit. " +
						"Continue: finish the task in smaller steps so each reply stays under the limit."})
					emit(Event{Kind: "activity", Text: "continuing (previous reply hit the token limit)"})
					continue
				}
				// If reasoning was emitted, the model gave its thoughts without a final answer or tool call yet.
				// Nudge it to continue rather than dropping into a reconnect loop.
				if responseChars > 0 && a.proseNudges < 3 {
					a.proseNudges++
					a.history = append(a.history, map[string]any{"role": "user", "content": "Your reasoning was received. Continue by executing the appropriate tool call or providing the final answer."})
					emit(Event{Kind: "activity", Text: "continuing (reasoning received, requesting action)"})
					continue
				}
				// A completed stream with no text and no tool calls means the
				// upstream dropped the response; retry via the reconnect loop
				// instead of showing a silent blank reply.
				return errEmptyResponse
			}
			emit(Event{Kind: "done", Done: true})
			return nil
		}
		batchResults, err := a.runToolBatch(ctx, calls, approve, emit)
		if err != nil {
			return err
		}
		for i, call := range calls {
			a.history = append(a.history, map[string]any{"role": "tool", "tool_call_id": call.ID, "content": clip(batchResults[i], historyToolLimit)})
		}
	}
	return &iterationLimitError{n: a.iterations()}
}

// iterationLimitError is the stop message when one turn exhausts its tool
// budget. It is deliberately not retriable: the same request would burn the
// same budget again.
type iterationLimitError struct{ n int }

func (e *iterationLimitError) Error() string {
	return fmt.Sprintf("agent stopped: it used %d tool iterations in one turn (the per-turn limit, raise max_iterations in config.json for longer jobs). Everything it completed is above — send a short follow-up to continue.", e.n)
}

type toolCall struct {
	ID, Name string
	Input    map[string]any
}

func (a *Agent) openAIRequest(ctx context.Context, p config.Provider, useTools bool, emit func(Event)) (map[string]any, []toolCall, int, int, int, error) {
	assistant, calls, apiIn, apiOut, chars, _, err := a.openAIRequestFull(ctx, p, useTools, emit)
	return assistant, calls, apiIn, apiOut, chars, err
}

// openAIRequestFull streams one completion. parseIssues lists tool calls the
// model emitted with arguments that were not valid JSON: they are dropped from
// the returned assistant message (so the history stays sendable) and reported
// to the caller so it can ask the model to resend them.
func (a *Agent) openAIRequestFull(ctx context.Context, p config.Provider, useTools bool, emit func(Event)) (map[string]any, []toolCall, int, int, int, []string, error) {
	// A turn interrupted mid-tool leaves an assistant message whose tool_calls
	// have no matching tool results. Some providers reject that history with a
	// 400 forever, which reads as "the agent stopped working after a tool". Heal
	// the stored history before every request.
	a.sanitizeHistory()
	body := map[string]any{
		"model":          a.Cfg.CurrentModel,
		"max_tokens":     a.Cfg.MaxTokens,
		"stream":         true,
		"messages":       a.history,
		"stream_options": map[string]any{"include_usage": true},
	}
	if effort := a.Cfg.CurrentEffort(); effort != "" {
		body["reasoning_effort"] = effort
	}
	if a.omitStreamOptions {
		delete(body, "stream_options")
	}
	if useTools {
		body["tools"] = a.openAITools()
	}
	base := providers.NormalizeBaseURL(p.BaseURL)
	if base == "" {
		base = "https://api.openai.com/v1"
	}
	reqStart := time.Now()
	a.lastStepCached, a.lastStepDur, a.lastStepTTFT, a.lastStepGen = 0, 0, 0, 0
	resp, err := a.postStream(ctx, base+"/chat/completions", body, true)
	if err != nil {
		// Some OpenAI-compatible gateways reject optional parameters outright
		// (400 on stream_options, reasoning_effort or max_tokens). Without this
		// fallback every single request failed and the reconnect loop retried
		// ten times before giving up — the "agent just stops" report.
		if pe, ok := err.(*providerHTTPError); ok && (pe.status == 400 || pe.status == 422) &&
			(pe.droppable != "" || strings.Contains(strings.ToLower(pe.message), "max_tokens")) {
			emit(Event{Kind: "activity", Text: "retrying without unsupported request options"})
			retry := map[string]any{}
			for k, v := range body {
				retry[k] = v
			}
			if pe.droppable != "" {
				delete(retry, pe.droppable)
			}
			if strings.Contains(strings.ToLower(pe.message), "max_tokens") && pe.droppable == "" {
				if _, ok := retry["max_tokens"]; ok {
					delete(retry, "max_tokens")
				}
				retry["max_completion_tokens"] = body["max_tokens"]
			}
			resp, err = a.postStream(ctx, base+"/chat/completions", retry, false)
		}
		if err != nil {
			return nil, nil, 0, 0, 0, nil, err
		}
	}
	defer resp.Body.Close()
	// Fallback for gateways/proxies that ignore stream=true and return a single
	// OpenAI JSON completion object (Content-Type: application/json). Without
	// this, the SSE scanner skips every line and loops 10x on errEmptyResponse.
	if ct := strings.ToLower(resp.Header.Get("Content-Type")); strings.Contains(ct, "application/json") && !strings.Contains(ct, "text/event-stream") {
		return a.parseOpenAINonStreamResponse(resp.Body, reqStart, emit)
	}
	var content strings.Builder
	calls := map[int]*toolCallState{}
	promptTokens, completionTokens, totalTokens, cachedTokens := 0, 0, 0, 0
	responseChars, argsChars := 0, 0
	completed := false // finish_reason or [DONE] actually arrived
	var firstTokAt time.Time
	meter := a.newStreamMeter()
	scanner := bufio.NewScanner(beatingReader{reader: resp.Body, watch: a.currentWatch()})
	scanner.Buffer(make([]byte, 4096), 16*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		// Accept both "data: {...}" and "data:{...}": the spec allows the
		// space to be omitted, and gateways that omit it used to have every
		// chunk dropped, producing a blank reply after a long wait.
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			completed = true
			continue
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Role             string `json:"role"`
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
					Reasoning        string `json:"reasoning"`
					ToolCalls        []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
			Usage struct {
				PromptTokens        int `json:"prompt_tokens"`
				CompletionTokens    int `json:"completion_tokens"`
				TotalTokens         int `json:"total_tokens"`
				PromptCacheHit      int `json:"prompt_cache_hit_tokens"`
				CacheReadInput      int `json:"cache_read_input_tokens"`
				PromptTokensDetails struct {
					CachedTokens int `json:"cached_tokens"`
				} `json:"prompt_tokens_details"`
			} `json:"usage"`
			Error *struct {
				Message string `json:"message"`
				Type    string `json:"type"`
				Code    any    `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(data), &chunk) != nil {
			continue
		}
		// Some OpenAI-compatible proxies return HTTP 200 SSE and then emit an
		// inline error event instead of choices. Surface it directly so
		// non-retriable errors fail fast instead of looping on errEmptyResponse.
		if chunk.Error != nil && strings.TrimSpace(chunk.Error.Message) != "" {
			if a.watch != nil {
				a.watch.stop()
				a.watch = nil
			}
			msg := chunk.Error.Message
			if chunk.Error.Type != "" {
				msg = chunk.Error.Type + ": " + msg
			}
			if looksLikeMissingModel(500, msg) {
				return nil, nil, 0, 0, 0, nil, &providerModelError{
					message: "The model \"" + a.Cfg.CurrentModel + "\" is not available on this provider right now — pick another one with /models.",
				}
			}
			// No HTTP status exists for an error inside a 200 stream: pass 0 so it
			// is never mistaken for a 402 "quota used up".
			if qerr := quotaFailure(0, msg, a.Cfg.CurrentModel); qerr != nil {
				return nil, nil, 0, 0, 0, nil, qerr
			}
			status, soft := classifyInlineSSEErrorStatus(chunk.Error.Type, fmt.Sprint(chunk.Error.Code), msg)
			return nil, nil, 0, 0, 0, nil, &providerHTTPError{status: status, message: "provider stream error — " + msg, soft: soft}
		}
		// Keep every field the chunk actually carries. Assigning all three at
		// once let a closing usage chunk that reports only completion tokens
		// wipe prompt_tokens to zero, and the meter then read as if the whole
		// conversation had been dropped.
		if chunk.Usage.PromptTokens > 0 {
			promptTokens = chunk.Usage.PromptTokens
		}
		if chunk.Usage.CompletionTokens > 0 {
			completionTokens = chunk.Usage.CompletionTokens
		}
		if chunk.Usage.TotalTokens > 0 {
			totalTokens = chunk.Usage.TotalTokens
		}
		if c := max(chunk.Usage.PromptTokensDetails.CachedTokens, max(chunk.Usage.PromptCacheHit, chunk.Usage.CacheReadInput)); c > 0 {
			cachedTokens = c
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		delta := chunk.Choices[0].Delta
		if chunk.Choices[0].FinishReason != "" {
			a.lastFinish = chunk.Choices[0].FinishReason
			completed = true
		}
		if delta.ReasoningContent != "" || delta.Reasoning != "" {
			if firstTokAt.IsZero() {
				firstTokAt = time.Now()
			}
			part := delta.ReasoningContent + delta.Reasoning
			responseChars += len(part)
			emit(Event{Kind: "reasoning", Text: part})
		}
		if delta.Content != "" {
			if firstTokAt.IsZero() {
				firstTokAt = time.Now()
			}
			content.WriteString(delta.Content)
			responseChars += len(delta.Content)
			emit(Event{Kind: "text", Text: delta.Content})
		}
		for _, deltaCall := range delta.ToolCalls {
			if firstTokAt.IsZero() {
				firstTokAt = time.Now()
			}
			state := calls[deltaCall.Index]
			if state == nil {
				state = &toolCallState{}
				calls[deltaCall.Index] = state
			}
			if deltaCall.ID != "" {
				state.ID = deltaCall.ID
			}
			if deltaCall.Function.Name != "" && state.Name == "" {
				state.Name = deltaCall.Function.Name
			}
			state.Arguments += deltaCall.Function.Arguments
			argsChars += len(deltaCall.Function.Arguments)
		}
		meter.update(responseChars+argsChars, emit)
	}
	if err := scanner.Err(); err != nil {
		watch := a.currentWatch()
		a.watch = nil
		watch.stop()
		ResetConnections()
		return nil, nil, 0, 0, 0, nil, classifyStream(watch, ctx, err)
	}
	// The stream is fully consumed: disarm the idle watchdog so its timer
	// cannot fire later and cancel an unrelated request's context.
	if a.watch != nil {
		a.watch.stop()
		a.watch = nil
	}
	assistant := map[string]any{"role": "assistant", "content": nil}
	if content.Len() > 0 {
		assistant["content"] = content.String()
	}
	// Preserve tool call order: Go maps are unordered, so sort by index.
	indexes := make([]int, 0, len(calls))
	for index := range calls {
		indexes = append(indexes, index)
	}
	sort.Ints(indexes)
	var result []toolCall
	var rawCalls []map[string]any
	var parseIssues []string
	for _, index := range indexes {
		state := calls[index]
		input := map[string]any{}
		if strings.TrimSpace(state.Arguments) == "" || strings.TrimSpace(state.Arguments) == "null" {
			input = map[string]any{}
		} else if err := json.Unmarshal([]byte(state.Arguments), &input); err != nil || input == nil {
			input = map[string]any{}
			if completed {
				// The stream finished on its own, so the arguments are simply
				// malformed: repair what is repairable and, failing that, drop
				// the call from history and ask the model to resend it.
				repaired, repairedOK := parseToolArguments(state.Arguments)
				if repairedOK {
					input = repaired
				} else {
					parseIssues = append(parseIssues, state.Name)
					continue
				}
			} else {
				// The stream died mid tool-call: partial JSON arguments are not
				// a valid payload for any tool. A sentinel error lets the caller
				// decide: "length" finish gets an in-turn continuation nudge,
				// anything else retries via the reconnect loop.
				return nil, nil, 0, 0, 0, nil, fmt.Errorf("%w: %s", errTruncated, state.Name)
			}
		}
		id := state.ID
		if id == "" {
			id = fmt.Sprintf("call_%d_%d", index, time.Now().UnixNano())
		}
		result = append(result, toolCall{ID: id, Name: state.Name, Input: input})
		rawCalls = append(rawCalls, map[string]any{"id": id, "type": "function", "function": map[string]any{"name": state.Name, "arguments": state.Arguments}})
	}
	if len(rawCalls) > 0 {
		assistant["tool_calls"] = rawCalls
	}
	if totalTokens == 0 {
		totalTokens = promptTokens + completionTokens
	}
	// A provider that reports only the grand total still gets its prompt size
	// recovered from it, instead of the turn being metered as an empty
	// conversation with a short reply.
	if promptTokens == 0 && totalTokens > completionTokens {
		promptTokens = totalTokens - completionTokens
	}
	now := time.Now()
	a.lastStepCached = cachedTokens
	a.lastStepDur = now.Sub(reqStart)
	if !firstTokAt.IsZero() {
		a.lastStepTTFT = firstTokAt.Sub(reqStart)
		a.lastStepGen = now.Sub(firstTokAt)
	}
	return assistant, result, promptTokens, completionTokens, responseChars + argsChars, parseIssues, nil
}

// clientUserAgent identifies Mihani Code cleanly instead of Go's default
// "Go-http-client/1.1", which Cloudflare Browser Integrity Check blocks with
// Error 1010 and several reverse-proxy WAFs throttle.
const clientUserAgent = "Mihani-Code/1.7.1"

func debugHTTPEnabled() bool {
	v := strings.TrimSpace(os.Getenv("MIHANI_DEBUG_HTTP"))
	return v == "1" || strings.EqualFold(v, "true")
}

// classifyInlineSSEErrorStatus maps an inline SSE {"error":{...}} payload to
// an HTTP-equivalent status so client/content-filter errors fail fast instead
// of burning 10 reconnect attempts.
func classifyInlineSSEErrorStatus(errType, errCode, msg string) (status int, soft bool) {
	combined := strings.ToLower(errType + " " + errCode + " " + msg)
	switch {
	case strings.Contains(combined, "rate_limit"), strings.Contains(combined, "too_many_requests"):
		return http.StatusTooManyRequests, false
	case strings.Contains(combined, "overloaded"), strings.Contains(combined, "timeout"),
		strings.Contains(combined, "server_error"), strings.Contains(combined, "upstream_error"),
		strings.Contains(combined, "unavailable"):
		return http.StatusBadGateway, false
	case strings.Contains(combined, "auth"), strings.Contains(combined, "invalid_api_key"),
		strings.Contains(combined, "unauthorized"):
		return http.StatusUnauthorized, false
	case strings.Contains(combined, "content_filter"), strings.Contains(combined, "invalid_request"),
		strings.Contains(combined, "bad_request"), strings.Contains(combined, "context_length"),
		strings.Contains(combined, "permission"):
		return http.StatusBadRequest, false
	default:
		// Unrecognised relay errors (New-API's generic "new_api_error" carries
		// things like "upstream load saturated, try again later") are far more
		// often transient than permanent. Retry them in the background a few
		// times instead of failing the turn on the first one.
		return http.StatusBadGateway, true
	}
}

// parseOpenAINonStreamResponse handles gateways that answer stream=true with a
// standard non-streaming OpenAI JSON body.
func (a *Agent) parseOpenAINonStreamResponse(body io.Reader, reqStart time.Time, emit func(Event)) (map[string]any, []toolCall, int, int, int, []string, error) {
	if a.watch != nil {
		a.watch.stop()
		a.watch = nil
	}
	raw, err := io.ReadAll(io.LimitReader(body, 16*1024*1024))
	if err != nil {
		return nil, nil, 0, 0, 0, nil, err
	}
	var payload struct {
		Choices []struct {
			Message struct {
				Role             string `json:"role"`
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				Reasoning        string `json:"reasoning"`
				ToolCalls        []struct {
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			PromptTokens        int `json:"prompt_tokens"`
			CompletionTokens    int `json:"completion_tokens"`
			TotalTokens         int `json:"total_tokens"`
			PromptCacheHit      int `json:"prompt_cache_hit_tokens"`
			CacheReadInput      int `json:"cache_read_input_tokens"`
			PromptTokensDetails struct {
				CachedTokens int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		} `json:"usage"`
		Error *struct {
			Message string `json:"message"`
			Type    string `json:"type"`
			Code    any    `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, nil, 0, 0, 0, nil, fmt.Errorf("provider returned unexpected JSON: %s", clip(strings.TrimSpace(string(raw)), 200))
	}
	if payload.Error != nil && strings.TrimSpace(payload.Error.Message) != "" {
		msg := payload.Error.Message
		if payload.Error.Type != "" {
			msg = payload.Error.Type + ": " + msg
		}
		if looksLikeMissingModel(500, msg) {
			return nil, nil, 0, 0, 0, nil, &providerModelError{
				message: "The model \"" + a.Cfg.CurrentModel + "\" is not available on this provider right now — pick another one with /models.",
			}
		}
		if qerr := quotaFailure(0, msg, a.Cfg.CurrentModel); qerr != nil {
			return nil, nil, 0, 0, 0, nil, qerr
		}
		status, soft := classifyInlineSSEErrorStatus(payload.Error.Type, fmt.Sprint(payload.Error.Code), msg)
		return nil, nil, 0, 0, 0, nil, &providerHTTPError{status: status, message: "provider error — " + msg, soft: soft}
	}
	if len(payload.Choices) == 0 {
		return nil, nil, 0, 0, 0, nil, errEmptyResponse
	}
	ch := payload.Choices[0]
	a.lastFinish = ch.FinishReason
	responseChars, argsChars := 0, 0
	if ch.Message.ReasoningContent != "" || ch.Message.Reasoning != "" {
		part := ch.Message.ReasoningContent + ch.Message.Reasoning
		responseChars += len(part)
		emit(Event{Kind: "reasoning", Text: part})
	}
	assistant := map[string]any{"role": "assistant", "content": nil}
	if ch.Message.Content != "" {
		assistant["content"] = ch.Message.Content
		responseChars += len(ch.Message.Content)
		emit(Event{Kind: "text", Text: ch.Message.Content})
	}
	var result []toolCall
	var rawCalls []map[string]any
	var parseIssues []string
	for i, tc := range ch.Message.ToolCalls {
		argsChars += len(tc.Function.Arguments)
		input, ok := parseToolArguments(tc.Function.Arguments)
		if !ok {
			parseIssues = append(parseIssues, tc.Function.Name)
			continue
		}
		id := tc.ID
		if id == "" {
			id = fmt.Sprintf("call_%d_%d", i, time.Now().UnixNano())
		}
		result = append(result, toolCall{ID: id, Name: tc.Function.Name, Input: input})
		rawCalls = append(rawCalls, map[string]any{"id": id, "type": "function", "function": map[string]any{"name": tc.Function.Name, "arguments": tc.Function.Arguments}})
	}
	if len(rawCalls) > 0 {
		assistant["tool_calls"] = rawCalls
	}
	promptTok, compTok, totalTok := payload.Usage.PromptTokens, payload.Usage.CompletionTokens, payload.Usage.TotalTokens
	if totalTok == 0 {
		totalTok = promptTok + compTok
	}
	if promptTok == 0 && totalTok > compTok {
		promptTok = totalTok - compTok
	}
	dur := time.Since(reqStart)
	a.lastStepCached = max(payload.Usage.PromptTokensDetails.CachedTokens, max(payload.Usage.PromptCacheHit, payload.Usage.CacheReadInput))
	a.lastStepDur = dur
	a.lastStepTTFT = dur
	a.lastStepGen = dur
	return assistant, result, promptTok, compTok, responseChars + argsChars, parseIssues, nil
}

// postStream issues the chat request and returns a 2xx streaming response. The
// idle watchdog it installs stays armed for the following scanner loop.
func (a *Agent) postStream(ctx context.Context, url string, body map[string]any, _ bool) (*http.Response, error) {
	a.publish() // history is consistent here: a request is about to go out
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	// Disarm any watchdog left over from a previous attempt before arming the
	// new one, so two timers can never race to cancel this request.
	if a.watch != nil {
		a.watch.stop()
	}
	watch, streamCtx := newIdleWatch(ctx)
	a.watch = watch
	req, err := http.NewRequestWithContext(streamCtx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		watch.stop()
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream, application/json")
	req.Header.Set("User-Agent", clientUserAgent)
	if a.forceFreshConn {
		// Reconnect attempts always open a fresh TCP/TLS connection instead of
		// risking a half-open pooled socket behind a reverse proxy or NAT.
		req.Close = true
		a.forceFreshConn = false
	}
	if key := a.Cfg.Key(a.Cfg.CurrentProvider); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	debug := debugHTTPEnabled()
	start := time.Now()
	toolCount := 0
	if ts, ok := body["tools"].([]map[string]any); ok {
		toolCount = len(ts)
	}
	resp, err := a.client().Do(req)
	if err != nil {
		if debug {
			fmt.Fprintf(os.Stderr, "[mihani-http] POST %s model=%q body=%dB tools=%d ua=%s -> ERR (%dms): %v\n",
				url, a.Cfg.CurrentModel, len(b), toolCount, clientUserAgent, time.Since(start).Milliseconds(), err)
		}
		err = classifyStream(watch, ctx, err)
		watch.stop()
		ResetConnections()
		return nil, err
	}
	watch.beat()
	if debug {
		fmt.Fprintf(os.Stderr, "[mihani-http] POST %s model=%q body=%dB tools=%d ua=%s -> HTTP %d ct=%q (%dms)\n",
			url, a.Cfg.CurrentModel, len(b), toolCount, clientUserAgent, resp.StatusCode, resp.Header.Get("Content-Type"), time.Since(start).Milliseconds())
	}
	if resp.StatusCode >= 300 {
		err := providerError(resp, a.Cfg.CurrentModel)
		if debug {
			fmt.Fprintf(os.Stderr, "[mihani-http] error detail: %v\n", err)
		}
		resp.Body.Close()
		watch.stop()
		return nil, err
	}
	// Gateways whose base URL is missing the API prefix answer chat requests
	// with their web app (200 + HTML) instead of a JSON stream. Failing loudly
	// beats a silent empty reply that looks like a cancelled turn.
	if ct := resp.Header.Get("Content-Type"); strings.Contains(ct, "text/html") {
		resp.Body.Close()
		watch.stop()
		return nil, fmt.Errorf("provider answered with a web page instead of a model stream — check the base URL for %s (it should point at the API, usually ending in /v1)", a.Cfg.CurrentProvider)
	}
	return resp, nil
}

func (a *Agent) currentWatch() *idleWatch {
	if a.watch != nil {
		return a.watch
	}
	// A detached watchdog that was never armed: beat/stop are cheap no-ops, so
	// a caller can still use it without nil checks.
	cancel := context.CancelFunc(func() {})
	return &idleWatch{cancel: cancel, timer: time.AfterFunc(time.Hour, func() {})}
}

// parseToolArguments decodes a tool call's argument string, repairing the two
// shapes models actually get wrong instead of failing the whole turn.
func parseToolArguments(raw string) (map[string]any, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" {
		return map[string]any{}, true
	}
	var input map[string]any
	if err := json.Unmarshal([]byte(trimmed), &input); err == nil {
		if input == nil {
			input = map[string]any{}
		}
		return input, true
	}
	// Repair 1: trailing commas before a closing brace/bracket.
	repaired := trailingCommaRe.ReplaceAllString(trimmed, "$1")
	if err := json.Unmarshal([]byte(repaired), &input); err == nil && input != nil {
		return input, true
	}
	// Repair 2: the object was truncated mid-stream; close whatever is open and
	// keep the fields that did arrive.
	if repaired, ok := closeOpenJSON(trimmed); ok {
		if err := json.Unmarshal([]byte(repaired), &input); err == nil && input != nil {
			return input, true
		}
	}
	return nil, false
}

var trailingCommaRe = regexp.MustCompile(`,(\s*[}\]])`)

// closeOpenJSON appends the missing closers to a truncated JSON object, and
// drops a trailing partial key/value that could not be salvaged.
func closeOpenJSON(s string) (string, bool) {
	if !strings.HasPrefix(strings.TrimSpace(s), "{") {
		return "", false
	}
	s = strings.TrimSpace(s)
	for len(s) > 0 {
		if suffix, ok := jsonSuffix(s); ok {
			return s + suffix, true
		}
		// Trim one rune off the end and try again; a partial string or number
		// at the tail is the usual culprit.
		r := []rune(s)
		s = strings.TrimRight(string(r[:len(r)-1]), " \t\r\n,:")
	}
	return "", false
}

// jsonSuffix returns the closers needed to balance s, or false when s ends in
// a state that cannot safely be closed. A string cut off mid-value is NOT
// repaired: closing the quote would hand a truncated file body to
// Mihani_Write_File and silently write corrupted content. Those cases get the
// "resend / split the write" nudge instead.
func jsonSuffix(s string) (string, bool) {
	var stack []rune
	inString, escaped := false, false
	for _, r := range s {
		if inString {
			switch {
			case escaped:
				escaped = false
			case r == '\\':
				escaped = true
			case r == '"':
				inString = false
			}
			continue
		}
		switch r {
		case '"':
			inString = true
		case '{':
			stack = append(stack, '}')
		case '[':
			stack = append(stack, ']')
		case '}', ']':
			if len(stack) == 0 || stack[len(stack)-1] != r {
				return "", false
			}
			stack = stack[:len(stack)-1]
		}
	}
	if inString || escaped {
		return "", false
	}
	trimmed := strings.TrimRight(s, " \t\r\n")
	if len(trimmed) == 0 || strings.HasSuffix(trimmed, ",") || strings.HasSuffix(trimmed, ":") {
		return "", false
	}
	var b strings.Builder
	for i := len(stack) - 1; i >= 0; i-- {
		b.WriteRune(stack[i])
	}
	return b.String(), b.Len() > 0
}

type toolCallState struct{ ID, Name, Arguments string }

func (a *Agent) sendAnthropic(ctx context.Context, p config.Provider, prompt, mode string, images []ImageAttachment, resume bool, approve func(string, map[string]any) bool, emit func(Event)) error {
	if len(a.history) == 0 {
		a.history = []map[string]any{}
	}
	if !resume {
		a.history = append(a.history, BuildUserMessage(prompt, images, "anthropic"))
	}
	for iteration := 1; iteration <= a.iterations(); iteration++ {
		emit(Event{Kind: "activity", Text: "thinking", Iteration: iteration})
		a.compactHistory()
		message, calls, apiIn, apiOut, responseChars, err := a.anthropicRequest(ctx, p, mode, emit)
		if err != nil {
			return err
		}
		a.trackUsage(apiIn, apiOut, responseChars, emit)
		a.history = append(a.history, message)
		if len(calls) == 0 {
			emit(Event{Kind: "done", Done: true})
			return nil
		}
		batchResults, runErr := a.runToolBatch(ctx, calls, approve, emit)
		if runErr != nil {
			return runErr
		}
		results := make([]map[string]any, 0, len(calls))
		for i, call := range calls {
			results = append(results, map[string]any{"type": "tool_result", "tool_use_id": call.ID, "content": clip(batchResults[i], historyToolLimit)})
		}
		a.history = append(a.history, map[string]any{"role": "user", "content": results})
	}
	return &iterationLimitError{n: a.iterations()}
}

func (a *Agent) anthropicRequest(ctx context.Context, p config.Provider, mode string, emit func(Event)) (map[string]any, []toolCall, int, int, int, error) {
	// Anthropic rejects a request whose tool_use blocks have no tool_result
	// (an interrupted turn leaves exactly that), so heal the history first.
	a.sanitizeAnthropicHistory()
	body := map[string]any{
		"model":      a.Cfg.CurrentModel,
		"max_tokens": a.Cfg.MaxTokens,
		"stream":     true,
		"system":     SystemPrompt(mode, a.Root),
		"messages":   a.history,
		"tools":      a.anthropicTools(),
	}
	b, err := json.Marshal(body)
	if err != nil {
		return nil, nil, 0, 0, 0, err
	}
	base := strings.TrimRight(p.BaseURL, "/")
	if base == "" {
		base = "https://api.anthropic.com/v1"
	}
	watch, streamCtx := newIdleWatch(ctx)
	defer watch.stop()
	req, err := http.NewRequestWithContext(streamCtx, http.MethodPost, base+"/messages", bytes.NewReader(b))
	if err != nil {
		return nil, nil, 0, 0, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", clientUserAgent)
	req.Header.Set("x-api-key", a.Cfg.Key(a.Cfg.CurrentProvider))
	req.Header.Set("anthropic-version", "2023-06-01")
	reqStart := time.Now()
	a.lastStepCached, a.lastStepDur, a.lastStepTTFT, a.lastStepGen = 0, 0, 0, 0
	resp, err := a.client().Do(req)
	if err != nil {
		return nil, nil, 0, 0, 0, classifyStream(watch, ctx, err)
	}
	watch.beat()
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, nil, 0, 0, 0, providerError(resp, a.Cfg.CurrentModel)
	}
	var blocks []map[string]any
	var text strings.Builder
	var current *map[string]any
	responseChars, liveChars := 0, 0
	inputTokens, outputTokens, cachedTokens := 0, 0, 0
	var firstTokAt time.Time
	meter := a.newStreamMeter()
	scanner := bufio.NewScanner(beatingReader{reader: resp.Body, watch: watch})
	scanner.Buffer(make([]byte, 4096), 16*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		var event struct {
			Type         string         `json:"type"`
			Index        int            `json:"index"`
			ContentBlock map[string]any `json:"content_block"`
			Delta        map[string]any `json:"delta"`
			Message      struct {
				Usage struct {
					InputTokens              int `json:"input_tokens"`
					OutputTokens             int `json:"output_tokens"`
					CacheReadInputTokens     int `json:"cache_read_input_tokens"`
					CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
				} `json:"usage"`
			} `json:"message"`
			Usage struct {
				OutputTokens int `json:"output_tokens"`
			} `json:"usage"`
			Error *struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(data), &event) != nil {
			continue
		}
		switch event.Type {
		case "message_start":
			// With prompt caching, input_tokens counts only the uncached tail of
			// the prompt; the bulk of the conversation sits in the cache fields.
			// Summing all three is what the context window actually holds.
			inputTokens = event.Message.Usage.InputTokens + event.Message.Usage.CacheReadInputTokens +
				event.Message.Usage.CacheCreationInputTokens
			cachedTokens = event.Message.Usage.CacheReadInputTokens
		case "message_delta":
			if event.Usage.OutputTokens > 0 {
				outputTokens = event.Usage.OutputTokens
			}
		case "error":
			if event.Error != nil {
				return nil, nil, 0, 0, 0, fmt.Errorf("provider returned %s: %s", event.Error.Type, event.Error.Message)
			}
			return nil, nil, 0, 0, 0, fmt.Errorf("provider returned a stream error")
		case "content_block_start":
			block := event.ContentBlock
			blocks = append(blocks, block)
			current = &blocks[len(blocks)-1]
		case "content_block_delta":
			if firstTokAt.IsZero() {
				firstTokAt = time.Now()
			}
			if event.Delta["type"] == "thinking_delta" {
				part := fmt.Sprint(event.Delta["thinking"])
				liveChars += len(part)
				emit(Event{Kind: "reasoning", Text: part})
			}
			if event.Delta["type"] == "text_delta" {
				part := fmt.Sprint(event.Delta["text"])
				text.WriteString(part)
				responseChars += len(part)
				liveChars += len(part)
				emit(Event{Kind: "text", Text: part})
			}
			if event.Delta["type"] == "input_json_delta" && current != nil {
				partial := fmt.Sprint(event.Delta["partial_json"])
				(*current)["input_json"] = fmt.Sprint((*current)["input_json"]) + partial
				liveChars += len(partial)
			}
		}
		meter.update(liveChars, emit)
	}
	if err := scanner.Err(); err != nil {
		return nil, nil, 0, 0, 0, classifyStream(watch, ctx, err)
	}
	// Drop unsigned thinking/redacted_thinking blocks: replaying them is a 400.
	stored := make([]map[string]any, 0, len(blocks))
	for _, block := range blocks {
		switch block["type"] {
		case "thinking", "redacted_thinking":
			continue
		}
		delete(block, "input_json") // never persist partial-json scratch fields
		stored = append(stored, block)
	}
	message := map[string]any{"role": "assistant", "content": stored}
	if len(stored) == 0 {
		message["content"] = text.String()
	}
	var calls []toolCall
	for _, block := range blocks {
		if block["type"] != "tool_use" {
			continue
		}
		input := map[string]any{}
		if raw, ok := block["input"].(map[string]any); ok {
			input = raw
		} else if raw := fmt.Sprint(block["input_json"]); raw != "<nil>" && raw != "" {
			_ = json.Unmarshal([]byte(raw), &input)
		}
		calls = append(calls, toolCall{ID: fmt.Sprint(block["id"]), Name: fmt.Sprint(block["name"]), Input: input})
	}
	now := time.Now()
	a.lastStepCached = cachedTokens
	a.lastStepDur = now.Sub(reqStart)
	if !firstTokAt.IsZero() {
		a.lastStepTTFT = firstTokAt.Sub(reqStart)
		a.lastStepGen = now.Sub(firstTokAt)
	}
	return message, calls, inputTokens, outputTokens, responseChars, nil
}

const historyToolLimit = 6000

// isParallelSafe reports whether a tool is read-only and non-interactive so
// multiple consecutive calls from the same turn can safely run concurrently.
func isParallelSafe(rawName string) bool {
	switch tools.Normalize(rawName) {
	case tools.ToolReadFile, tools.ToolListDir, tools.ToolSearchFiles,
		tools.ToolGrep, tools.ToolGlob, tools.ToolImageReader,
		tools.ToolWebSearch, tools.ToolWebFetch, tools.ToolSubagent,
		tools.ToolLSP, tools.ToolRepoMap:
		return true
	}
	return false
}

// runToolBatch executes a turn's tool calls while preserving result order.
// Consecutive read-only calls run in parallel; mutating or interactive calls
// run sequentially so approvals, snapshots, and file writes stay deterministic.
func (a *Agent) runToolBatch(ctx context.Context, calls []toolCall, approve func(string, map[string]any) bool, emit func(Event)) ([]string, error) {
	toolStart := time.Now()
	defer func() { a.stats.addToolDuration(time.Since(toolStart)) }()
	results := make([]string, len(calls))
	if len(calls) == 1 {
		res, err := a.runTool(ctx, calls[0].Name, calls[0].Input, calls[0].ID, approve, emit)
		if err != nil {
			return nil, err
		}
		results[0] = res
		return results, nil
	}

	var emitMu sync.Mutex
	safeEmit := func(ev Event) {
		emitMu.Lock()
		defer emitMu.Unlock()
		emit(ev)
	}

	for i := 0; i < len(calls); {
		if !isParallelSafe(calls[i].Name) {
			res, err := a.runTool(ctx, calls[i].Name, calls[i].Input, calls[i].ID, approve, safeEmit)
			if err != nil {
				return nil, err
			}
			results[i] = res
			i++
			continue
		}
		j := i + 1
		for j < len(calls) && isParallelSafe(calls[j].Name) {
			j++
		}
		if j-i == 1 {
			res, err := a.runTool(ctx, calls[i].Name, calls[i].Input, calls[i].ID, approve, safeEmit)
			if err != nil {
				return nil, err
			}
			results[i] = res
			i = j
			continue
		}
		var wg sync.WaitGroup
		errs := make([]error, j-i)
		for k := i; k < j; k++ {
			idx := k
			call := calls[idx]
			wg.Add(1)
			go func() {
				defer wg.Done()
				res, err := a.runTool(ctx, call.Name, call.Input, call.ID, approve, safeEmit)
				results[idx] = res
				errs[idx-i] = err
			}()
		}
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				return nil, err
			}
		}
		i = j
	}
	return results, nil
}

func (a *Agent) runTool(ctx context.Context, rawName string, input map[string]any, id string, approve func(string, map[string]any) bool, emit func(Event)) (result string, err error) {
	// Normalize legacy/case-variant names first so events, previews, and the
	// approval modal all show (and gate on) the canonical Mihani_* name.
	name := tools.Normalize(rawName)
	// A panic inside one tool (a nil map, a bad path, an unexpected upstream
	// payload) used to unwind through the command goroutine and take the whole
	// terminal down. Report it as a tool error instead so the turn continues.
	defer func() {
		if r := recover(); r != nil {
			result = fmt.Sprintf("ERROR: the %s tool crashed: %v (nothing was changed by this call — try a different approach)", name, r)
			emit(Event{Kind: "tool_done", Tool: name, ToolResult: result, ToolCallID: id, Input: input})
		}
	}()
	emit(Event{Kind: "tool_start", Tool: name, Input: input, ToolCallID: id})
	if name == tools.ToolAskUser {
		return a.askUser(ctx, input, emit)
	}
	if name == tools.ToolSubagent {
		return a.runSubagent(ctx, input, id, approve, emit)
	}
	definition := tools.Lookup(name)
	if preview := tools.Preview(name, input, a.Root); preview != "" {
		emit(Event{Kind: "tool_preview", Tool: name, ToolResult: secrets.Redact(preview), ToolCallID: id})
	}
	if definition.Dangerous && !approvedSafely(approve, name, input) {
		result = "User declined to run this tool."
		emit(Event{Kind: "tool_done", Tool: name, ToolResult: result, ToolCallID: id, Input: input})
		return result, nil
	}
	change, hasChange := tools.ComputeFileChange(name, input, a.Root)
	result = ""
	if strings.HasPrefix(name, "mcp.") {
		parts := strings.SplitN(strings.TrimPrefix(name, "mcp."), ".", 2)
		if len(parts) != 2 {
			result = "ERROR: invalid MCP tool name"
		} else {
			client := a.mcp[parts[0]]
			if client == nil {
				result = "ERROR: MCP server not connected"
			} else {
				data, err := client.Call(ctx, parts[1], input)
				if err != nil {
					result = "ERROR: " + err.Error()
				} else {
					result = string(data)
				}
			}
		}
	} else {
		runner := tools.Runner{Root: a.Root, LSP: a.LSP()}
		if name == tools.ToolBash {
			runner.OnOutput = func(text string) {
				emit(Event{Kind: "tool_output", Tool: name, ToolResult: text, ToolCallID: id})
			}
		}
		result = runner.Run(ctx, name, input)
	}
	// Never let a secret reach the transcript, the model history, or logs.
	result = secrets.Redact(result)
	doneEv := Event{Kind: "tool_done", Tool: name, ToolResult: result, ToolCallID: id, Input: input}
	if hasChange && strings.HasPrefix(result, "OK:") {
		change.Diff = secrets.Redact(change.Diff)
		doneEv.Change = &change
	}
	emit(doneEv)
	return result, nil
}

// approvedSafely asks the approval callback, treating a panic or a missing
// callback as a denial. A broken approval hook must never crash the app or be
// silently interpreted as consent.
func approvedSafely(approve func(string, map[string]any) bool, name string, input map[string]any) (ok bool) {
	if approve == nil {
		return false
	}
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	return approve(name, input)
}

// askUser pauses the agent loop and hands the question to the UI, which
// renders an answer menu. The user's choice is returned as the tool result so
// the model can continue the same turn (and ask again if it needs to).
func (a *Agent) askUser(ctx context.Context, input map[string]any, emit func(Event)) (string, error) {
	question, _ := input["question"].(string)
	if strings.TrimSpace(question) == "" {
		return "ERROR: Mihani_Ask_User requires a non-empty question", nil
	}
	answer := make(chan string, 1)
	emit(Event{Kind: "ask", Text: question, Input: input, Answer: answer})
	select {
	case a := <-answer:
		return "User answered: " + a, nil
	case <-ctx.Done():
		return "ERROR: the user cancelled the question; do not ask it again this turn", nil
	}
}

// compactHistory trims the oldest stored tool outputs once the raw history
// grows past its budget so long sessions do not overflow provider context.
func (a *Agent) compactHistory() { a.compactHistoryAt(a.compactBudget()) }

// compactBudget is how many characters of stored history are allowed before
// the oldest tool outputs are trimmed. It scales with the user's configured
// context window (so 500K–4M windows are never prematurely wiped at 60K tokens)
// while keeping the historical ceiling for the default 200K window and tighter
// limits for small windows.
func (a *Agent) compactBudget() int {
	win := a.contextWindow()
	room := win * 3 // ~75% of context window (at ~4 chars/token)
	if win <= 200_000 {
		const defaultCeiling = 280_000
		if room < defaultCeiling {
			return room
		}
		return defaultCeiling
	}
	return room
}

// CompactNow force-trims stored tool output regardless of the normal budget
// (/compact) and returns a human-readable summary of what was freed.
func (a *Agent) CompactNow() string {
	before := 0
	for _, msg := range a.history {
		before += contentSize(msg["content"])
	}
	a.compactHistoryAt(0)
	after := 0
	for _, msg := range a.history {
		after += contentSize(msg["content"])
	}
	a.recount()
	return fmt.Sprintf("history compacted: %d -> %d chars of context (%d freed)", before, after, before-after)
}

// compactHistoryAt trims the oldest stored tool outputs once the raw history
// grows past budget; budget 0 forces the trim. During automatic compaction
// (budget > 0), the most recent exchanges are protected first so the agent
// keeps full recall of the files it is actively working on.
func (a *Agent) compactHistoryAt(budget int) {
	total := 0
	for _, m := range a.history {
		total += contentSize(m["content"])
	}
	if total <= budget {
		return
	}
	target := budget * 3 / 4
	keepChars := 600
	if budget == 0 {
		target = 0
		keepChars = 400
	}
	trimRange := func(start, end, stopAt int) {
		for i := start; i < end && total > stopAt; i++ {
			m := a.history[i]
			role, _ := m["role"].(string)
			if role == "tool" {
				if c, ok := m["content"].(string); ok && len(c) > keepChars {
					total -= len(c) - keepChars
					m["content"] = clip(c, keepChars) + "\n[older tool output truncated to save context]"
				}
				continue
			}
			if role == "user" {
				for _, r := range toolResults(m["content"]) {
					if fmt.Sprint(r["type"]) != "tool_result" {
						continue
					}
					if c, ok := r["content"].(string); ok && len(c) > keepChars {
						total -= len(c) - keepChars
						r["content"] = clip(c, keepChars) + "\n[older tool output truncated to save context]"
					}
				}
			}
		}
	}
	const protectTail = 4
	if budget > 0 && len(a.history) > protectTail {
		trimRange(0, len(a.history)-protectTail, target)
		// Only trim the most recent messages if total STILL exceeds the hard budget.
		if total > budget {
			trimRange(len(a.history)-protectTail, len(a.history), budget)
		}
		return
	}
	trimRange(0, len(a.history), target)
}

// toolResults normalizes Anthropic user content (either []map[string]any built
// in-process or []any decoded from a restored session) into its item maps.
func toolResults(v any) []map[string]any {
	var out []map[string]any
	switch c := v.(type) {
	case []map[string]any:
		out = c
	case []any:
		for _, item := range c {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
	}
	return out
}

func contentSize(v any) int {
	switch c := v.(type) {
	case string:
		return len(c)
	case []map[string]any:
		n := 0
		for _, item := range c {
			switch fmt.Sprint(item["type"]) {
			case "image", "image_url":
				n += imageCharEstimate
			case "text":
				if t, ok := item["text"].(string); ok {
					n += len(t)
				}
			default:
				n += contentSize(item["content"])
			}
		}
		return n
	case []any:
		n := 0
		for _, item := range c {
			if m, ok := item.(map[string]any); ok {
				switch fmt.Sprint(m["type"]) {
				case "image", "image_url":
					n += imageCharEstimate
				case "text":
					if t, ok := m["text"].(string); ok {
						n += len(t)
					}
				default:
					n += contentSize(m["content"])
				}
			}
		}
		return n
	}
	return 0
}

// historyTokens estimates what the stored conversation costs the context
// window: every message as it will actually be serialized — so tool call
// arguments and Anthropic content blocks count, not just plain text — plus the
// tool schemas that ride outside the history on every request. Provider counts
// can raise this number but never replace it: a gateway that bills only the
// uncached slice of the prompt (prompt caching) reports roughly a thousand
// tokens for a session holding hundreds of thousands.
func (a *Agent) historyTokens() int {
	if len(a.history) == 0 {
		return 0
	}
	n := 0
	for _, m := range a.history {
		n += estimateMessageTokens(m)
	}
	n += a.schemaTokens()
	return n
}

func estimateMessageTokens(m map[string]any) int {
	if text, imgCount, isToolRes := ExtractUserParts(m["content"]); !isToolRes && imgCount > 0 {
		return estimateTokens(text) + imgCount*imageTokenEstimate + 16
	}
	return estimateTokens(serialized(m))
}

// schemaTokens counts the context shipped alongside the history rather than
// inside it: the tool definitions, and for the Anthropic wire format the system
// prompt, which travels as its own field. For the prompt-based path the catalog
// is already a history message, so it is not counted twice.
func (a *Agent) schemaTokens() int {
	p, ok := a.Cfg.Providers[a.Cfg.CurrentProvider]
	if !ok || !p.UseNativeTools() {
		return 0
	}
	if p.Type == "anthropic" {
		return estimateTokens(serialized(a.anthropicTools())) + estimateTokens(SystemPrompt(a.mode, a.Root))
	}
	return estimateTokens(serialized(a.openAITools()))
}

// serialized renders a history entry the way the request body will, so the
// estimate covers the JSON scaffolding as well as the text.
func serialized(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

// contextWindow is the context budget the meter is shown against.
func (a *Agent) contextWindow() int {
	if a.Cfg.ContextWindow > 0 {
		return a.Cfg.ContextWindow
	}
	return 200_000
}

// trackUsage meters context size and emits the billed delta for the latest
// request. The locally counted history is the floor and the provider's own
// totals raise it, because neither number alone is reliable: gateways omit
// prompt_tokens from the closing usage chunk or bill only the uncached part of
// the prompt, and a bare overwrite then reads as the agent having forgotten
// the session.
func (a *Agent) trackUsage(apiIn, apiOut, responseChars int, emit func(Event)) {
	a.publish()
	histTok := a.historyTokens()
	size := histTok + responseChars/4
	if billed := apiIn + apiOut; billed > size {
		size = billed
	}
	a.tokens = size
	inForStats := apiIn
	if inForStats <= 0 {
		inForStats = histTok
	}
	snap := a.stats.recordStep(inForStats, a.lastStepCached, apiOut, responseChars, a.lastStepDur, a.lastStepTTFT, a.lastStepGen)
	cost := pricing.Cost(a.Cfg.CurrentModel, apiIn, apiOut)
	emit(Event{
		Kind:      "usage",
		Tokens:    a.tokens,
		MaxTokens: a.contextWindow(),
		InputTok:  apiIn,
		OutputTok: apiOut,
		CachedTok: a.lastStepCached,
		CostUSD:   cost,
		Stats:     &snap,
	})
}

// streamMeter keeps the context number moving while a reply streams. Without
// it the meter only changes when a request finishes, so a long thinking phase
// looks frozen no matter how much the conversation has grown.
type streamMeter struct {
	agent   *Agent
	history int
	window  int
	shown   int
	last    time.Time
}

func (a *Agent) newStreamMeter() *streamMeter {
	return &streamMeter{agent: a, history: a.historyTokens(), window: a.contextWindow(), shown: -1}
}

// update reports the context with the reply-so-far counted in, at most twice a
// second and only when the number actually moved.
func (s *streamMeter) update(responseChars int, emit func(Event)) {
	tokens := s.history + responseChars/4
	if s.agent.tokens > tokens {
		tokens = s.agent.tokens
	}
	now := time.Now()
	if tokens == s.shown || (!s.last.IsZero() && now.Sub(s.last) < 500*time.Millisecond) {
		return
	}
	s.shown, s.last = tokens, now
	emit(Event{Kind: "usage", Tokens: tokens, MaxTokens: s.window})
}

// streamIdleTimeout is how long a streamed reply may go without delivering any
// bytes before Mihani drops that stream and lets the reconnect loop retry. It
// is a gap between data, not a cap on the reply. Overridable in tests.
var streamIdleTimeout = 90 * time.Second

// firstByteTimeout bounds the wait for the provider to answer the response
// headers before streaming starts.
const firstByteTimeout = 75 * time.Second

// streamingTransport is dedicated to SSE provider requests.
// HTTP/2 multiplexing is deliberately disabled (TLSNextProto empty +
// ForceAttemptHTTP2 false) because half-open HTTP/2 connections behind
// reverse proxies / NATs / restrictive networks silently blackhole every
// subsequent request on the same multiplexed socket, causing infinite
// "reconnecting" loops. HTTP/1.1 with short idle-conn lifetime and explicit
// pool resets on error eliminates zombie-socket freezes completely.
var streamingTransport = &http.Transport{
	Proxy: http.ProxyFromEnvironment,
	DialContext: (&net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 15 * time.Second,
	}).DialContext,
	ForceAttemptHTTP2:     false,
	TLSNextProto:          map[string]func(authority string, c *tls.Conn) http.RoundTripper{},
	MaxIdleConns:          16,
	MaxIdleConnsPerHost:   4,
	IdleConnTimeout:       20 * time.Second,
	TLSHandshakeTimeout:   15 * time.Second,
	ExpectContinueTimeout: 2 * time.Second,
	ResponseHeaderTimeout: firstByteTimeout,
}

// streamingClient is the shared client for provider calls. It deliberately has
// no overall Timeout — the request context still cancels instantly on user
// interrupt, and the idle watchdog handles a stream that hangs.
var streamingClient = &http.Client{Transport: streamingTransport}

// ResetConnections closes all idle pooled sockets on the shared streaming
// transport so the next retry always dials a clean TCP/TLS connection.
func ResetConnections() {
	streamingTransport.CloseIdleConnections()
}

// ForceFreshConnection marks the next outgoing request on this Agent to close
// and re-dial a fresh TCP socket (used before reconnect retries) and drops
// optional stream_options in case the gateway rejected it silently.
func (a *Agent) ForceFreshConnection() {
	a.forceFreshConn = true
	a.omitStreamOptions = true
	ResetConnections()
}

func (a *Agent) client() *http.Client {
	if a.Client != nil {
		return a.Client
	}
	return streamingClient
}

// idleWatch cancels a request whose stream has gone quiet for too long.
type idleWatch struct {
	cancel  context.CancelFunc
	timer   *time.Timer
	stalled atomic.Bool
}

func newIdleWatch(ctx context.Context) (*idleWatch, context.Context) {
	streamCtx, cancel := context.WithCancel(ctx)
	w := &idleWatch{cancel: cancel}
	w.timer = time.AfterFunc(streamIdleTimeout, func() {
		w.stalled.Store(true)
		cancel()
	})
	return w, streamCtx
}

// beat restarts the idle clock, so only a real gap in the stream fires it.
func (w *idleWatch) beat() { w.timer.Reset(streamIdleTimeout) }

// stop disarms the watchdog once the stream has been consumed.
func (w *idleWatch) stop() {
	w.timer.Stop()
	w.cancel()
}

// beatingReader restarts the watchdog around every read off the response body.
type beatingReader struct {
	reader io.Reader
	watch  *idleWatch
}

func (b beatingReader) Read(p []byte) (int, error) {
	b.watch.beat()
	n, err := b.reader.Read(p)
	b.watch.beat()
	return n, err
}

// classifyStream turns a failure of a request that was already streaming into a
// provider-neutral error. A gap the watchdog cut is a timeout on the model's
// side and stays retriable; anything else is judged off the parent context, so
// a user interrupt is never mistaken for a stall.
func classifyStream(watch *idleWatch, ctx context.Context, err error) error {
	if watch.stalled.Load() {
		return &providerTransportError{
			kind: "timeout",
			message: "The model went quiet mid-reply without sending anything, so Mihani dropped that stream. " +
				"Reconnecting — a long thinking run or an overloaded model can stall the connection.",
			// The cancelled read reports as context.Canceled, which Retriable
			// reserves for the user's own interrupt. Carrying the raw error here
			// would make a stalled model stream unretriable and a dead end.
			cause: fmt.Errorf("no data received for %s", streamIdleTimeout),
		}
	}
	return classifyTransportError(ctx, err)
}

func (a *Agent) ensureMCP(ctx context.Context, emit func(Event)) error {
	if a.mcp != nil {
		return nil
	}
	a.mcp = map[string]*mcp.Client{}
	for _, server := range mcp.Discover(a.Root) {
		if server.Command == "" {
			continue
		}
		emit(Event{Kind: "activity", Text: "connecting MCP " + server.Name})
		client, err := mcp.Start(ctx, server)
		if err != nil {
			return fmt.Errorf("%s: %w", server.Name, err)
		}
		a.mcp[server.Name] = client
		list, err := client.Tools()
		if err != nil {
			return fmt.Errorf("%s tools: %w", server.Name, err)
		}
		for _, item := range list {
			a.mcpTools = append(a.mcpTools, map[string]any{"name": "mcp." + server.Name + "." + item.Name, "description": item.Description, "input_schema": item.InputSchema})
		}
	}
	return nil
}

func (a *Agent) Close() {
	for _, client := range a.mcp {
		_ = client.Close()
	}
	a.mcp = nil
	a.lspMu.Lock()
	mgr := a.lspMgr
	shared := a.sharedLSP
	a.lspMgr = nil
	a.lspMu.Unlock()
	if mgr != nil && !shared {
		mgr.Close()
	}
}

// providerHTTPError wraps a non-2xx provider response so the UI can tell a
// retriable server failure (5xx/429/408) from an instant one (bad key, bad
// request) without parsing error strings.
type providerHTTPError struct {
	status  int
	message string
	// droppable names an optional request field the provider rejected, so the
	// caller can retry the same request without it instead of failing the turn.
	droppable string
	// soft marks a failure the CLI could not recognise (an unfamiliar inline
	// relay error). It is retried in the background, but only a few times: it
	// may be a transient relay hiccup or a permanent problem, and unlike a
	// network drop there is no proof that waiting helps.
	soft bool
}

func (e *providerHTTPError) Error() string { return e.message }

// providerTransportError is a network-level failure talking to a provider
// (timeout, connection reset, DNS, ...) as opposed to an HTTP status response.
// It carries the raw error for internal use but a short, provider-neutral
// message so the UI never shows the endpoint URL or raw transport detail.
type providerTransportError struct {
	kind    string // "timeout" | "network"
	message string
	cause   error
}

func (e *providerTransportError) Error() string { return e.message }
func (e *providerTransportError) Unwrap() error { return e.cause }

// classifyTransportError turns a raw *url.Error from a provider HTTP call into
// a provider-neutral error. A cancellation initiated by this request's context
// is the user interrupting — it passes through untouched so the UI reports a
// cancel (and does not retry). A provider timeout and any other network failure
// become retriable transport errors whose messages never expose the endpoint
// URL or raw transport detail.
func classifyTransportError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return err
	}
	if errors.Is(err, context.DeadlineExceeded) ||
		strings.Contains(err.Error(), "Client.Timeout") ||
		strings.Contains(err.Error(), "deadline exceeded") {
		return &providerTransportError{
			kind:    "timeout",
			message: "The model took too long to respond, so the request timed out. If this keeps happening the model or its connection may be overloaded — try again or switch provider/model.",
			cause:   err,
		}
	}
	return &providerTransportError{
		kind:    "network",
		message: "Could not reach the model (network error). Check your connection and try again, or switch provider/model.",
		cause:   err,
	}
}

// providerCreditError marks a provider response that says the account budget
// or credits are exhausted (402, or a 4xx whose body names credits/balance/
// quota). Never retriable: retrying repeats the same denial; the user must
// reset the local usage window, add a personal key, or switch provider.
type providerCreditError struct {
	status  int
	message string
}

func (e *providerCreditError) Error() string { return e.message }

// providerModelError marks a request for a model the upstream does not serve
// (e.g. a New-API distributor answering "No available channel for model X" or
// "model_not_found"). Retrying can never succeed — the model simply does not
// exist for this endpoint — so the reconnect loop must skip it and the user
// gets an actionable message instead of ten minutes of retries.
type providerModelError struct {
	message string
}

func (e *providerModelError) Error() string { return e.message }

var missingModelWords = []string{
	"model_not_found",
	"no available channel for model",
	"does not exist",
	"unknown model",
	// Upstreams that validate against an allow-list answer with a 500 and this
	// wording ("Value error, Model must be one of the following: ..."). That is
	// a permanent mismatch, not a server hiccup, so it must not be retried.
	"model must be one of",
	"invalid model",
	"unsupported model",
	"model is not supported",
	"no such model",
}

// looksLikeMissingModel reports whether a provider response says the requested
// model has no channel upstream.
func looksLikeMissingModel(status int, body string) bool {
	b := strings.ToLower(body)
	for _, w := range missingModelWords {
		if strings.Contains(b, w) {
			return true
		}
	}
	return false
}

// Sentinel stream failures. errTruncated is wrapped by errors.Is checks so
// the caller can branch on the finish reason instead of parsing strings.
var (
	errTruncated     = errors.New("provider response truncated mid tool-call")
	errEmptyResponse = errors.New("provider returned an empty response")

	// errBrokenToolCalls means the model repeatedly emitted tool calls whose
	// arguments were unusable. Retrying the same request cannot fix it, so the
	// reconnect loop must skip it and the user gets an explicit message.
	errBrokenToolCalls = &providerModelError{message: "The model kept sending tool calls with unusable arguments, so this turn was stopped. " +
		"Send the request again, switch model with /models, or ask for the work in smaller steps."}
)

// Two different "no money" failures reach the user through the same endpoint,
// and they need different advice:
//
//   - the user's own weekly plan allowance ran out (the site's own
//     credits_exhausted code). Fixable by the user: wait for the Saturday
//     refill or upgrade.
//   - the upstream relay behind the chosen model is out of balance or gone
//     ("All upstream attempts failed … 403 … 额度不足"). NOT the user's fault
//     and not fixable from the CLI: the honest advice is to try another model
//     and report it if it persists.
//
// Both must fail fast — retrying either burns time on a deterministic denial.
// API keys spend dollar credit (api_credit_exhausted). The weekly codes belong
// to the site's apps and chat, but are still honoured if the API sends them.
var apiCreditMarkers = []string{"api_credit_exhausted", "insufficient credits"}
var weeklyQuotaMarkers = []string{"credits_exhausted", "device_credits_exhausted", "weekly quota"}

// upstreamQuotaWords appear inside relay failures. Chinese is included because
// the New-API family relays answer in it.
var upstreamQuotaWords = []string{
	"额度不足", "余额不足", "欠费", "额度上限", "quota", "balance", "insufficient",
	"billing", "payment", "arrear", "pre_consume_token_quota_failed",
}

// looksLikeUpstreamFailure reports whether the response came wrapped as an
// upstream relay failure ("All upstream attempts failed", type upstream_error).
func looksLikeUpstreamFailure(body string) bool {
	b := strings.ToLower(body)
	return strings.Contains(b, "all upstream attempts failed") ||
		strings.Contains(b, `"type":"upstream_error"`) ||
		strings.Contains(b, "upstream provider error")
}

func containsAny(b string, words []string) bool {
	for _, w := range words {
		if strings.Contains(b, w) {
			return true
		}
	}
	return false
}

// creditWords are the wording a genuine "you are out of credit" answer uses.
// A bare 402 only counts as the user's own quota when it talks like this;
// otherwise it is some other denial and the server's own text must be shown.
var creditWords = []string{
	"credit", "quota", "balance", "top up", "top-up", "topup", "recharge", "exhaust",
	"insufficient fund", "out of fund",
}

// modelRefusalWords, together with the word "model", mark a denial that is
// about the chosen model (plan gating, not enabled, retired, ...) rather than
// about the user's allowance.
var modelRefusalWords = []string{
	"not enabled", "not allowed", "not permitted", "not available", "not included",
	"no access", "access denied", "permission", "requires", "restricted", "disabled",
	"upgrade", "tier", "your plan", "deprecated", "retired",
}

// looksLikeModelRefusal reports whether a denial is about the model itself.
func looksLikeModelRefusal(body string) bool {
	b := strings.ToLower(body)
	return strings.Contains(b, "model") && containsAny(b, modelRefusalWords)
}

// looksLikeOwnQuotaExhausted is the user's own weekly allowance being spent.
// status is the real HTTP status, or 0 for an error carried inside a 200
// response (SSE error event / JSON error body) where no status exists — such
// an error must never be promoted to a quota failure by status alone.
func looksLikeOwnQuotaExhausted(status int, body string) bool {
	lower := strings.ToLower(body)
	if containsAny(lower, apiCreditMarkers) || containsAny(lower, weeklyQuotaMarkers) {
		return true
	}
	return status == 402 && !looksLikeUpstreamFailure(body) && !looksLikeModelRefusal(body) &&
		containsAny(lower, creditWords)
}

// looksLikeChannelQuotaExhausted is the relay behind the model being dry. It
// wraps its denial in a generic 500, so the body decides regardless of status.
func looksLikeChannelQuotaExhausted(status int, body string) bool {
	if looksLikeOwnQuotaExhausted(status, body) {
		return false
	}
	b := strings.ToLower(body)
	if looksLikeUpstreamFailure(body) && containsAny(b, upstreamQuotaWords) {
		return true
	}
	// A bare 402/403 that talks about balance without the upstream wrapper is
	// still a relay-side denial on this API.
	if (status == 402 || status == 403) && containsAny(b, upstreamQuotaWords) {
		return true
	}
	return false
}

// Retriable reports whether a failed turn is worth retrying. Transport
// failures (connection refused, timeout, reset) and server-side responses
// are; user cancellation and client errors (4xx: auth, model, payload) are
// not — retrying those just repeats the same failure ten times.
// DescribeError returns a user-facing, provider-neutral description of a turn
// failure. It never leaks the endpoint URL, base URL, or raw transport detail.
func DescribeError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.Canceled) {
		return "request cancelled"
	}
	var t *providerTransportError
	if errors.As(err, &t) {
		return t.message
	}
	var credit *providerCreditError
	if errors.As(err, &credit) {
		return credit.message
	}
	var modelErr *providerModelError
	if errors.As(err, &modelErr) {
		return modelErr.message
	}
	// The turn-limit stop is already a complete, actionable sentence; showing
	// the generic "something went wrong" for it would hide the fix.
	var limitErr *iterationLimitError
	if errors.As(err, &limitErr) {
		return limitErr.Error()
	}
	var pe *providerHTTPError
	if errors.As(err, &pe) {
		return pe.message // "provider returned 502 — ..." is safe to show
	}
	if errors.Is(err, errEmptyResponse) {
		return "The model returned an empty response. Try again."
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		if errors.Is(ue.Err, context.Canceled) {
			return "request cancelled"
		}
		return "Could not reach the model (network error). Check your connection and try again, or switch provider/model."
	}
	return "Something went wrong while talking to the model. Please try again."
}

// SoftRetry reports whether a retriable failure is only a guess at being
// transient (an unrecognised relay error). The reconnect loop retries these in
// the background but gives up after SoftRetryLimit attempts in a row, so a
// permanent error is not retried for minutes.
func SoftRetry(err error) bool {
	var httpErr *providerHTTPError
	return errors.As(err, &httpErr) && httpErr.soft
}

// SoftRetryLimit is how many failed attempts in a row a soft failure gets.
const SoftRetryLimit = 4

func Retriable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false // user interrupted the turn
	}
	var creditErr *providerCreditError
	if errors.As(err, &creditErr) {
		return false // budget denial: retrying repeats the same failure
	}
	var modelErr *providerModelError
	if errors.As(err, &modelErr) {
		return false // unknown model: the upstream will never serve it
	}
	var transport *providerTransportError
	if errors.As(err, &transport) {
		return true // provider timeout / network hiccup: worth retrying
	}
	var httpErr *providerHTTPError
	if errors.As(err, &httpErr) {
		return httpErr.status == 408 || httpErr.status == 425 || httpErr.status == 429 || httpErr.status >= 500
	}
	// Unknown errors (e.g. a stray deadline from a hung upstream) are retried.
	return true
}

func providerError(resp *http.Response, currentModel string) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	bodyStr := string(body)
	droppable := rejectedOption(bodyStr)
	var payload struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &payload) == nil && payload.Error.Message != "" {
		label := payload.Error.Type
		if label != "" {
			label += ": "
		}
		msg := fmt.Sprintf("provider returned %s — %s%s", resp.Status, label, payload.Error.Message)
		if looksLikeMissingModel(resp.StatusCode, msg) {
			return &providerModelError{message: "The model \"" + currentModel +
				"\" is not available on this provider right now — pick another one with /models (or /providers). Nothing is wrong with your setup; this model simply has no channel upstream."}
		}
		// Classify on the server's own body, never on msg: msg carries the HTTP
		// status text, and "402 Payment Required" would itself look like billing.
		if qerr := quotaFailure(resp.StatusCode, bodyStr, currentModel); qerr != nil {
			return qerr
		}
		return &providerHTTPError{status: resp.StatusCode, message: msg, droppable: droppable}
	}
	excerpt := strings.TrimSpace(bodyStr)
	msg := fmt.Sprintf("provider returned %s", resp.Status)
	if excerpt != "" {
		msg = fmt.Sprintf("provider returned %s — %s", resp.Status, clip(excerpt, 300))
	}
	if looksLikeMissingModel(resp.StatusCode, msg) {
		return &providerModelError{message: "The model \"" + currentModel +
			"\" is not available on this provider right now — pick another one with /models (or /providers). Nothing is wrong with your setup; this model simply has no channel upstream."}
	}
	if qerr := quotaFailure(resp.StatusCode, excerpt, currentModel); qerr != nil {
		return qerr
	}
	return &providerHTTPError{status: resp.StatusCode, message: msg, droppable: droppable}
}

// quotaFailure decides which of the two balance failures this is and returns
// the matching, non-retriable error (nil when neither matches).
//
// status is the real HTTP status, or 0 for an error that arrived inside a 200
// response. A denial about the model itself is reported as a model error with
// the server's own wording, never as the user's quota.
func quotaFailure(status int, body, model string) error {
	switch {
	case containsAny(strings.ToLower(body), apiCreditMarkers):
		return &providerCreditError{status: status, message: apiCreditMessage()}
	case containsAny(strings.ToLower(body), weeklyQuotaMarkers):
		return &providerCreditError{status: status, message: ownQuotaMessage()}
	case looksLikeChannelQuotaExhausted(status, body):
		return &providerCreditError{status: status, message: channelQuotaMessage(model)}
	case looksLikeModelRefusal(body):
		return &providerModelError{message: modelRefusalMessage(model, body)}
	case looksLikeOwnQuotaExhausted(status, body):
		return &providerCreditError{status: status, message: apiCreditMessage()}
	}
	return nil
}

// modelRefusalMessage tells the user the server refused this model and quotes
// the server's reason so a real cause is never hidden behind a canned line.
func modelRefusalMessage(model, body string) string {
	reason := strings.TrimSpace(body)
	var payload struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal([]byte(reason), &payload) == nil {
		if payload.Error.Message != "" {
			reason = payload.Error.Message
		} else if payload.Message != "" {
			reason = payload.Message
		}
	}
	return "The server refused the model \"" + model + "\": " + clip(reason, 240) +
		". This is about the model, not your usage — pick another one with /models (or /providers)."
}

// apiCreditMessage: the dollar credit that API keys spend is gone.
func apiCreditMessage() string {
	return "Your Mihani API credit is used up — /usage shows the balance. To buy more, message @ssnamahsos on Telegram " +
		"(" + config.SiteBaseURL + "/ai.html). Nothing further was charged."
}

// ownQuotaMessage: the user's weekly allowance is spent. They can wait or pay.
func ownQuotaMessage() string {
	return "Your Mihani weekly quota is used up. It refills every Saturday — /usage shows the numbers. " +
		"Need more before then? Upgrade at " + config.SiteBaseURL + "/ai.html. Nothing further was charged."
}

// channelQuotaMessage: the relay behind this model is dry or gone. The user's
// allowance is not the limiter, and no amount of topping up their plan fixes
// the relay, so the message must not pretend otherwise.
func channelQuotaMessage(model string) string {
	return "The upstream provider behind \"" + model + "\" refused the request — its channel is out of balance or " +
		"unavailable right now. Your plan usage is not the limit (check /usage to confirm). " +
		"Try another model with /models, or try again later; if it keeps failing, report the model on " + config.SiteBaseURL + "/ai.html."
}

// optionalRequestFields are the request keys some OpenAI-compatible gateways
// reject even though the official API accepts them.
var optionalRequestFields = []string{"stream_options", "reasoning_effort"}

// rejectedOption reports which optional field a 400/422 response blames, so the
// request can be retried without it. Careful, deliberate matching: only a field
// named in the error counts, never a guess.
func rejectedOption(body string) string {
	lower := strings.ToLower(body)
	for _, field := range optionalRequestFields {
		if strings.Contains(lower, strings.ToLower(field)) {
			return field
		}
	}
	return ""
}

// sanitizeHistory makes the stored conversation acceptable to every provider
// before it is sent. Two things used to poison a session permanently, so every
// later request failed with a 400 and the CLI looked broken:
//
//   - an assistant message carrying tool_calls whose results never arrived
//     (the turn was interrupted, or a tool was skipped), and
//   - a stray "tool" message whose tool_call_id matches no call.
//
// Both are legal to drop: they carry no information the model needs to
// continue, and an unmatched tool result is not a valid request at all.
func (a *Agent) sanitizeHistory() {
	if len(a.history) == 0 {
		return
	}
	answered := map[string]bool{}
	for _, msg := range a.history {
		if fmt.Sprint(msg["role"]) == "tool" {
			answered[fmt.Sprint(msg["tool_call_id"])] = true
		}
	}
	out := make([]map[string]any, 0, len(a.history))
	for _, msg := range a.history {
		role := fmt.Sprint(msg["role"])
		if role == "tool" {
			// Keep only results for calls that are actually in the history.
			if !answered[fmt.Sprint(msg["tool_call_id"])] || !hasCallFor(a.history, fmt.Sprint(msg["tool_call_id"])) {
				continue
			}
			out = append(out, msg)
			continue
		}
		if role == "assistant" {
			rawCalls, ok := msg["tool_calls"]
			if ok {
				kept := make([]any, 0)
				for _, call := range mapsOf(rawCalls) {
					id := fmt.Sprint(call["id"])
					if id != "" && answered[id] {
						kept = append(kept, call)
					}
				}
				if len(kept) == 0 {
					// No result survived: drop the call list entirely so the
					// message is plain assistant text.
					delete(msg, "tool_calls")
				} else {
					msg["tool_calls"] = kept
				}
				// An assistant message that is now empty is noise.
				if c, _ := msg["content"].(string); strings.TrimSpace(c) == "" && msg["tool_calls"] == nil {
					continue
				}
			}
		}
		out = append(out, msg)
	}
	a.history = out
}

// mapsOf normalizes a JSON list value (either in-process []map[string]any or
// decoded []any) into a slice of maps.
func mapsOf(v any) []map[string]any {
	switch items := v.(type) {
	case []map[string]any:
		return items
	case []any:
		out := make([]map[string]any, 0, len(items))
		for _, item := range items {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}

// sanitizeAnthropicHistory drops tool_use content blocks whose tool_result
// never arrived, plus any orphaned tool_result blocks. Anthropic returns 400
// for both shapes, which used to poison a session after one interrupted turn.
func (a *Agent) sanitizeAnthropicHistory() {
	if len(a.history) == 0 {
		return
	}
	answered := map[string]bool{}
	for _, msg := range a.history {
		for _, part := range toolResults(msg["content"]) {
			if fmt.Sprint(part["type"]) == "tool_result" {
				answered[fmt.Sprint(part["tool_use_id"])] = true
			}
		}
	}
	used := map[string]bool{}
	out := make([]map[string]any, 0, len(a.history))
	for _, msg := range a.history {
		switch fmt.Sprint(msg["role"]) {
		case "assistant":
			parts := toolResults(msg["content"])
			if len(parts) == 0 {
				out = append(out, msg)
				continue
			}
			kept := make([]map[string]any, 0, len(parts))
			for _, part := range parts {
				if fmt.Sprint(part["type"]) == "tool_use" {
					id := fmt.Sprint(part["id"])
					if !answered[id] {
						continue // no result ever arrived
					}
					used[id] = true
				}
				kept = append(kept, part)
			}
			if len(kept) == 0 {
				continue
			}
			msg["content"] = kept
			out = append(out, msg)
		case "user":
			parts := toolResults(msg["content"])
			if len(parts) == 0 {
				out = append(out, msg)
				continue
			}
			kept := make([]map[string]any, 0, len(parts))
			for _, part := range parts {
				if fmt.Sprint(part["type"]) == "tool_result" && !used[fmt.Sprint(part["tool_use_id"])] {
					continue // orphaned result
				}
				kept = append(kept, part)
			}
			if len(kept) == 0 {
				continue
			}
			msg["content"] = kept
			out = append(out, msg)
		default:
			out = append(out, msg)
		}
	}
	a.history = out
}

// hasCallFor reports whether any assistant message in history declares id.
func hasCallFor(history []map[string]any, id string) bool {
	if id == "" {
		return false
	}
	for _, msg := range history {
		if fmt.Sprint(msg["role"]) != "assistant" {
			continue
		}
		for _, call := range mapsOf(msg["tool_calls"]) {
			if fmt.Sprint(call["id"]) == id {
				return true
			}
		}
	}
	return false
}

func estimateTokens(s string) int {
	n := len(s) / 4
	if n < 1 && s != "" {
		return 1
	}
	return n
}

// clip truncates a string to at most n characters without cutting a rune in half.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return tools.Truncate(s, n) + "\n…[truncated]"
}

// EffortLevels lists the reasoning-effort levels a model actually exposes.
// Plain non-reasoning models get only "none": offering levels they cannot
// use would be a fake knob.
func EffortLevels(model string) []string {
	if supportsEffort(model) {
		return []string{"none", "low", "medium", "high"}
	}
	return []string{"none"}
}

// supportsEffort recognizes current-generation reasoning model families by
// name prefix (any provider prefix before "/" is ignored).
func supportsEffort(model string) bool {
	m := strings.ToLower(model)
	if i := strings.LastIndex(m, "/"); i >= 0 {
		m = m[i+1:]
	}
	for _, prefix := range []string{
		"gpt-5", "o1", "o3", "o4", "o5", "o-",
		"deepseek-r1", "r1",
		"claude", "grok-4", "kimi-k",
		"glm-4.6", "glm-4.7", "glm-5",
		"minimax-m2", "minimax-m3",
		"qwen3", "qwq", "mimo-v", "kat-coder",
	} {
		if strings.HasPrefix(m, prefix) {
			return true
		}
	}
	return false
}

// looksLikeCodeDump heuristically detects a reply that pastes file content
// as prose (fenced code blocks or raw markup/JS long enough to be a real
// file) rather than using the file tools.
func looksLikeCodeDump(c string) bool {
	if len(c) < 3000 {
		return false
	}
	for _, marker := range []string{"```", "<!DOCTYPE", "<html", "function ", "const ", "def ", "import "} {
		if strings.Contains(c, marker) {
			return true
		}
	}
	return false
}

var modeGuidance = map[string]string{
	"":         "",
	"build":    "You may edit files and run commands to complete the task directly.",
	"plan":     "Do NOT modify files or run mutating commands. Explore the codebase, then propose a concrete implementation plan.",
	"research": "Investigate code, docs, and options; report findings with references. You may read freely and, when the task calls for it, write deliverables (e.g. notes, reports, docs, files) — just keep research accurate and don't refactor or delete existing code.",
	"ask":      "Answer questions only. Do NOT modify files or run mutating commands.",
}

// SystemPrompt builds the per-turn system prompt including environment facts,
// workspace context, and mode-specific guidance.
func SystemPrompt(mode, root string) string {
	var b strings.Builder
	b.WriteString(basePrompt)
	if guidance, ok := modeGuidance[strings.ToLower(mode)]; ok && guidance != "" {
		b.WriteString("\n\nMode: " + strings.ToLower(mode) + ". " + guidance)
	}
	if cwd, err := os.Getwd(); err == nil {
		fmt.Fprintf(&b, "\n\n# Environment\n- Working directory: %s", cwd)
	}
	fmt.Fprintf(&b, "\n- Platform: %s/%s", runtime.GOOS, runtime.GOARCH)
	fmt.Fprintf(&b, "\n- Date: %s", time.Now().Format("2006-01-02"))
	if root != "" {
		ctx2, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if branch, err := gitx.Branch(ctx2, root); err == nil && branch != "" {
			fmt.Fprintf(&b, "\n- Git branch: %s", branch)
		}
	}
	if root != "" {
		b.WriteString(workspaceContext(root))
	}
	return b.String()
}

const basePrompt = "You are Mihani Code, a concise terminal coding agent. Inspect before editing. Explain changes briefly. Never claim a change was made unless a tool succeeded. Keep output practical. Prefer Mihani_Edit_File (or Mihani_Multi_Edit for several changes in one file) over rewriting whole files. File writes and edits automatically report [diagnostics] or [lsp diagnostics] if syntax or type errors are detected — fix them immediately. Use Mihani_Repo_Map to inspect codebase architecture with minimal tokens, and Mihani_LSP (definition, references, hover, symbols, diagnostics) for exact IDE-grade navigation and type checking whenever a language server is installed. For broad codebase exploration that would otherwise fill your context, delegate read-only research to Mihani_Subagent. NEVER paste full file content in your reply — create or modify files only with the Mihani_Write_File/Mihani_Edit_File/Mihani_Multi_Edit tools (several smaller calls for large files); chat text is for explanations and summaries. Use markdown formatting in responses. For multi-step work (3+ steps), create a visible task list with the Mihani_Todo_Write tool up front and update item statuses (pending, in_progress, done) as you progress. When a decision genuinely needs the user, use the Mihani_Ask_User tool with concrete options instead of guessing. You have exactly the tools listed in the tool section. Be strictly honest: never claim you read, wrote, or ran something unless the matching tool actually returned a result this session, and never invent a tool_result. If a tool you were told about is not actually present in your tool list for this session, say so plainly and suggest the best alternative instead of pretending to have used it; if a tool call is rejected, correct the arguments against the listed schema and continue rather than giving up. When Mihani_Bash runs a command that does not exit, such as a game, a server, or a script waiting for input, the process tree is stopped at the time limit and the tool result tells you why it stopped and what it printed. Read that report before you decide the script failed, and do not start the same long-running program again in a loop."

var (
	repoMapCacheMu   sync.Mutex
	repoMapCacheRoot string
	repoMapCacheAt   time.Time
	repoMapCacheText string
)

func cachedRepoMap(root string) string {
	if root == "" {
		return ""
	}
	repoMapCacheMu.Lock()
	if repoMapCacheRoot == root && time.Since(repoMapCacheAt) < 30*time.Second {
		cached := repoMapCacheText
		repoMapCacheMu.Unlock()
		return cached
	}
	repoMapCacheMu.Unlock()

	built := repomap.Build(root, repomap.Options{MaxChars: 3200, MaxFiles: 600})
	repoMapCacheMu.Lock()
	repoMapCacheRoot = root
	repoMapCacheAt = time.Now()
	repoMapCacheText = built
	repoMapCacheMu.Unlock()
	return built
}

func workspaceContext(root string) string {
	var b strings.Builder
	if rm := cachedRepoMap(root); rm != "" {
		b.WriteString("\n\n# Repository Map (key files & symbols)\n" + rm)
	}
	if found := skills.Discover(root); len(found) > 0 {
		b.WriteString("\n\n# Skills\nThe following skills are installed. When a task matches a skill's description, use the Mihani_Read_File tool to open its SKILL.md path and follow the instructions inside it before proceeding; do not guess at what a skill does.")
		for _, skill := range found {
			b.WriteString("\n- " + skill.Name + ": " + skill.Description + "  (file: " + skill.Path + ")")
		}
	}
	if profiles := agents.Discover(root); len(profiles) > 0 {
		var custom []agents.Profile
		for _, p := range profiles {
			if p.Source != "built-in" {
				custom = append(custom, p)
			}
		}
		if len(custom) > 0 {
			b.WriteString("\n\n# Custom Subagents (invoke via Mihani_Subagent with agent=\"<name>\")")
			for _, p := range custom {
				b.WriteString("\n- " + p.Name + " (" + p.Mode + "): " + p.Description)
			}
		}
	}
	if servers := mcp.Discover(root); len(servers) > 0 {
		b.WriteString("\n\nMCP servers configured:")
		for _, server := range servers {
			b.WriteString("\n- " + server.Name)
		}
	}
	if ctx, err := readProjectContext(root); err == nil && ctx != "" {
		b.WriteString("\n\n# Project Instructions\n" + ctx)
	}
	return b.String()
}

// readProjectContext looks for a .mihani.md file in the workspace root and
// returns its contents. This file is NOT created by Mihani — users create it
// to give project-specific instructions (tech stack, coding style, etc).
func readProjectContext(root string) (string, error) {
	if root == "" {
		return "", nil
	}
	path := filepath.Join(root, ".mihani.md")
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

func (a *Agent) openAITools() []map[string]any {
	result := []map[string]any{}
	for _, tool := range tools.Registry {
		if a.hidesTool(tool.Name) {
			continue
		}
		result = append(result, map[string]any{"type": "function", "function": map[string]any{"name": tool.Name, "description": tool.Description, "parameters": tool.Schema}})
	}
	for _, tool := range a.mcpTools {
		result = append(result, map[string]any{"type": "function", "function": map[string]any{"name": tool["name"], "description": tool["description"], "parameters": tool["input_schema"]}})
	}
	return result
}

func (a *Agent) anthropicTools() []map[string]any {
	result := []map[string]any{}
	for _, tool := range tools.Registry {
		if a.hidesTool(tool.Name) {
			continue
		}
		result = append(result, map[string]any{"name": tool.Name, "description": tool.Description, "input_schema": tool.Schema})
	}
	result = append(result, a.mcpTools...)
	return result
}

// hidesTool reports whether a tool is hidden from the model in the current
// mode. Read-only modes (ask, plan) hide the file/shell tools so the model
// cannot even be offered Mihani_Write_File/Mihani_Edit_File/Mihani_Delete_File/Mihani_Bash; build and
// research keep the full tool set (research may write deliverables).
func (a *Agent) hidesTool(name string) bool {
	if a.subagentDepth > 0 && name == tools.ToolSubagent {
		return true
	}
	if a.mode != "ask" && a.mode != "plan" {
		return false
	}
	switch name {
	case tools.ToolWriteFile, tools.ToolEditFile, tools.ToolMultiEdit, tools.ToolDeleteFile, tools.ToolBash:
		return true
	}
	return false
}
