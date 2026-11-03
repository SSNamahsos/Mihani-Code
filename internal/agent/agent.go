package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/SSNamahsos/Mihani-Code/internal/config"
	"github.com/SSNamahsos/Mihani-Code/internal/gitx"
	"github.com/SSNamahsos/Mihani-Code/internal/mcp"
	"github.com/SSNamahsos/Mihani-Code/internal/pricing"
	"github.com/SSNamahsos/Mihani-Code/internal/providers"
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
	InputTok   int     // input tokens billed for the latest request
	OutputTok  int     // output tokens billed for the latest request
	CostUSD    float64 // USD billed for the latest request (delta, not cumulative)
	ToolCallID string
	ToolResult string
	Iteration  int
	Done       bool
	Approval   chan bool
	Answer     chan string // Mihani_Ask_User: UI delivers the user's answer over this channel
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
}

func (a *Agent) Reset()                           { a.history = nil; a.tokens = 0 }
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

// Send runs one full agent turn. mode is one of build, plan, research, ask.
func (a *Agent) Send(ctx context.Context, prompt, mode string, approve func(string, map[string]any) bool, emit func(Event)) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	pricing.SetOverrides(a.Cfg.Pricing)
	a.mode = strings.ToLower(mode)
	a.lengthNudges = 0  // continuation budget is per turn
	a.proseNudges = 0   // prose-dump nudge budget is per turn
	a.botchedNudges = 0 // botched-tool-call nudge budget is per turn
	if err := a.ensureMCP(ctx, emit); err != nil {
		emit(Event{Kind: "activity", Text: "MCP unavailable: " + err.Error()})
	}
	p := a.Cfg.Providers[a.Cfg.CurrentProvider]
	if !p.UseNativeTools() {
		return a.sendPromptBased(ctx, p, prompt, mode, approve, emit)
	}
	if p.Type == "anthropic" {
		return a.sendAnthropic(ctx, p, prompt, mode, approve, emit)
	}
	return a.sendOpenAI(ctx, p, prompt, mode, approve, emit)
}

func (a *Agent) sendOpenAI(ctx context.Context, p config.Provider, prompt, mode string, approve func(string, map[string]any) bool, emit func(Event)) error {
	system := map[string]any{"role": "system", "content": SystemPrompt(mode, a.Root)}
	if len(a.history) == 0 || a.history[0]["role"] != "system" {
		a.history = append([]map[string]any{system}, a.history...)
	} else {
		a.history[0] = system
	}
	a.history = append(a.history, map[string]any{"role": "user", "content": prompt})
	for iteration := 1; iteration <= a.iterations(); iteration++ {
		emit(Event{Kind: "activity", Text: "thinking", Iteration: iteration})
		a.compactHistory()
		assistant, calls, apiIn, apiOut, responseChars, err := a.openAIRequest(ctx, p, true, emit)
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
		for _, call := range calls {
			result, err := a.runTool(ctx, call.Name, call.Input, call.ID, approve, emit)
			if err != nil {
				return err
			}
			a.history = append(a.history, map[string]any{"role": "tool", "tool_call_id": call.ID, "content": clip(result, historyToolLimit)})
		}
	}
	return fmt.Errorf("agent stopped after %d tool iterations", a.iterations())
}

type toolCall struct {
	ID, Name string
	Input    map[string]any
}

func (a *Agent) openAIRequest(ctx context.Context, p config.Provider, useTools bool, emit func(Event)) (map[string]any, []toolCall, int, int, int, error) {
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
	if useTools {
		body["tools"] = a.openAITools()
	}
	b, err := json.Marshal(body)
	if err != nil {
		return nil, nil, 0, 0, 0, err
	}
	base := providers.NormalizeBaseURL(p.BaseURL)
	if base == "" {
		base = "https://api.openai.com/v1"
	}
	watch, streamCtx := newIdleWatch(ctx)
	defer watch.stop()
	req, err := http.NewRequestWithContext(streamCtx, http.MethodPost, base+"/chat/completions", bytes.NewReader(b))
	if err != nil {
		return nil, nil, 0, 0, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if key := a.Cfg.Key(a.Cfg.CurrentProvider); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := a.client().Do(req)
	if err != nil {
		return nil, nil, 0, 0, 0, classifyStream(watch, ctx, err)
	}
	watch.beat()
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, nil, 0, 0, 0, providerError(resp, a.Cfg.CurrentModel)
	}
	// Gateways whose base URL is missing the API prefix answer chat requests
	// with their web app (200 + HTML) instead of a JSON stream. Failing loudly
	// beats a silent empty reply that looks like a cancelled turn.
	if ct := resp.Header.Get("Content-Type"); strings.Contains(ct, "text/html") {
		return nil, nil, 0, 0, 0, fmt.Errorf("provider answered with a web page instead of a model stream — check the base URL for %s (it should point at the API, usually ending in /v1)", a.Cfg.CurrentProvider)
	}
	var content strings.Builder
	calls := map[int]*toolCallState{}
	promptTokens, completionTokens, totalTokens := 0, 0, 0
	responseChars, argsChars := 0, 0
	meter := a.newStreamMeter()
	scanner := bufio.NewScanner(beatingReader{reader: resp.Body, watch: watch})
	scanner.Buffer(make([]byte, 4096), 16*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		data := strings.TrimPrefix(line, "data: ")
		if data == "[DONE]" {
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
				PromptTokens     int `json:"prompt_tokens"`
				CompletionTokens int `json:"completion_tokens"`
				TotalTokens      int `json:"total_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal([]byte(data), &chunk) != nil {
			continue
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
		if len(chunk.Choices) == 0 {
			continue
		}
		delta := chunk.Choices[0].Delta
		if chunk.Choices[0].FinishReason != "" {
			a.lastFinish = chunk.Choices[0].FinishReason
		}
		if delta.ReasoningContent != "" || delta.Reasoning != "" {
			part := delta.ReasoningContent + delta.Reasoning
			responseChars += len(part)
			emit(Event{Kind: "reasoning", Text: part})
		}
		if delta.Content != "" {
			content.WriteString(delta.Content)
			responseChars += len(delta.Content)
			emit(Event{Kind: "text", Text: delta.Content})
		}
		for _, deltaCall := range delta.ToolCalls {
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
		return nil, nil, 0, 0, 0, classifyStream(watch, ctx, err)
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
	for _, index := range indexes {
		state := calls[index]
		input := map[string]any{}
		if err := json.Unmarshal([]byte(state.Arguments), &input); err != nil {
			// The stream ended mid tool call: partial JSON arguments are not
			// a valid payload for any tool. A sentinel error lets the caller
			// decide: "length" finish gets an in-turn continuation nudge,
			// anything else retries via the reconnect loop.
			return nil, nil, 0, 0, 0, fmt.Errorf("%w: %s", errTruncated, state.Name)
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
	return assistant, result, promptTokens, completionTokens, responseChars + argsChars, nil
}

type toolCallState struct{ ID, Name, Arguments string }

func (a *Agent) sendAnthropic(ctx context.Context, p config.Provider, prompt, mode string, approve func(string, map[string]any) bool, emit func(Event)) error {
	if len(a.history) == 0 {
		a.history = []map[string]any{}
	}
	a.history = append(a.history, map[string]any{"role": "user", "content": prompt})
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
		results := make([]map[string]any, 0, len(calls))
		for _, call := range calls {
			result, runErr := a.runTool(ctx, call.Name, call.Input, call.ID, approve, emit)
			if runErr != nil {
				return runErr
			}
			results = append(results, map[string]any{"type": "tool_result", "tool_use_id": call.ID, "content": clip(result, historyToolLimit)})
		}
		a.history = append(a.history, map[string]any{"role": "user", "content": results})
	}
	return fmt.Errorf("agent stopped after %d tool iterations", a.iterations())
}

func (a *Agent) anthropicRequest(ctx context.Context, p config.Provider, mode string, emit func(Event)) (map[string]any, []toolCall, int, int, int, error) {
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
	req.Header.Set("x-api-key", a.Cfg.Key(a.Cfg.CurrentProvider))
	req.Header.Set("anthropic-version", "2023-06-01")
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
	inputTokens, outputTokens := 0, 0
	meter := a.newStreamMeter()
	scanner := bufio.NewScanner(beatingReader{reader: resp.Body, watch: watch})
	scanner.Buffer(make([]byte, 4096), 16*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		data := strings.TrimPrefix(line, "data: ")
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
	return message, calls, inputTokens, outputTokens, responseChars, nil
}

const historyToolLimit = 6000

func (a *Agent) runTool(ctx context.Context, rawName string, input map[string]any, id string, approve func(string, map[string]any) bool, emit func(Event)) (string, error) {
	// Normalize legacy/case-variant names first so events, previews, and the
	// approval modal all show (and gate on) the canonical Mihani_* name.
	name := tools.Normalize(rawName)
	emit(Event{Kind: "tool_start", Tool: name, Input: input, ToolCallID: id})
	if name == tools.ToolAskUser {
		return a.askUser(ctx, input, emit)
	}
	definition := tools.Lookup(name)
	if preview := tools.Preview(name, input, a.Root); preview != "" {
		emit(Event{Kind: "tool_preview", Tool: name, ToolResult: secrets.Redact(preview), ToolCallID: id})
	}
	if definition.Dangerous && !approve(name, input) {
		result := "User declined to run this tool."
		emit(Event{Kind: "tool_done", Tool: name, ToolResult: result, ToolCallID: id, Input: input})
		return result, nil
	}
	var result string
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
		runner := tools.Runner{Root: a.Root}
		if name == tools.ToolBash {
			runner.OnOutput = func(text string) {
				emit(Event{Kind: "tool_output", Tool: name, ToolResult: text, ToolCallID: id})
			}
		}
		result = runner.Run(ctx, name, input)
	}
	// Never let a secret reach the transcript, the model history, or logs.
	result = secrets.Redact(result)
	emit(Event{Kind: "tool_done", Tool: name, ToolResult: result, ToolCallID: id, Input: input})
	return result, nil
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

// compactBudget is how many bytes of stored history are allowed before the
// oldest tool outputs are trimmed. It is capped to the configured context window
// so a small model is not overrun — an oversized request fails, and the user
// watches the app reconnect ten times over — while the default 200k window keeps
// the shipped 240k-char ceiling.
func (a *Agent) compactBudget() int {
	const ceiling = 240_000
	if room := a.contextWindow() * 3; room < ceiling {
		return room
	}
	return ceiling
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
// grows past budget; budget 0 forces the trim.
func (a *Agent) compactHistoryAt(budget int) {
	total := 0
	for _, m := range a.history {
		total += contentSize(m["content"])
	}
	if total <= budget {
		return
	}
	target := budget / 2
	for i := 0; i < len(a.history) && total > target; i++ {
		m := a.history[i]
		role, _ := m["role"].(string)
		if role == "tool" {
			if c, ok := m["content"].(string); ok && len(c) > 400 {
				total -= len(c) - 400
				m["content"] = clip(c, 400) + "\n[older tool output truncated to save context]"
			}
			continue
		}
		if role == "user" {
			for _, r := range toolResults(m["content"]) {
				if fmt.Sprint(r["type"]) != "tool_result" {
					continue
				}
				if c, ok := r["content"].(string); ok && len(c) > 400 {
					total -= len(c) - 400
					r["content"] = clip(c, 400) + "\n[older tool output truncated to save context]"
				}
			}
		}
	}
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
			n += contentSize(item["content"])
		}
		return n
	case []any:
		n := 0
		for _, item := range c {
			if m, ok := item.(map[string]any); ok {
				n += contentSize(m["content"])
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
		n += estimateTokens(serialized(m))
	}
	n += a.schemaTokens()
	return n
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
	size := a.historyTokens() + responseChars/4
	if billed := apiIn + apiOut; billed > size {
		size = billed
	}
	a.tokens = size
	cost := pricing.Cost(a.Cfg.CurrentModel, apiIn, apiOut)
	emit(Event{Kind: "usage", Tokens: a.tokens, MaxTokens: a.contextWindow(), InputTok: apiIn, OutputTok: apiOut, CostUSD: cost})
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
// is a gap between data, not a cap on the reply: a deadline on the whole
// request cut healthy long thinking runs off mid-answer and the user saw an
// unexplained "reconnecting" every few minutes. Overridable in tests.
var streamIdleTimeout = 3 * time.Minute

// firstByteTimeout bounds only the wait for the provider to answer the
// request line, before any streaming has started.
const firstByteTimeout = 3 * time.Minute

// streamingClient is the shared client for provider calls. It deliberately has
// no overall Timeout — the request context still cancels instantly on user
// interrupt, and the idle watchdog below handles a stream that hangs.
var streamingClient = func() *http.Client {
	transport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return &http.Client{}
	}
	clone := transport.Clone()
	clone.ResponseHeaderTimeout = firstByteTimeout
	return &http.Client{Transport: clone}
}()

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
}

// providerHTTPError wraps a non-2xx provider response so the UI can tell a
// retriable server failure (5xx/429/408) from an instant one (bad key, bad
// request) without parsing error strings.
type providerHTTPError struct {
	status  int
	message string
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

var missingModelWords = []string{"model_not_found", "no available channel for model", "does not exist", "unknown model"}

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
)

var creditWords = []string{"credit", "balance", "quota", "insufficient", "billing", "payment", "subscription", "arrear"}

func looksLikeCreditExhausted(status int, body string) bool {
	if status == 402 {
		return true
	}
	if status != 400 && status != 403 {
		return false
	}
	b := strings.ToLower(body)
	for _, w := range creditWords {
		if strings.Contains(b, w) {
			return true
		}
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
		return httpErr.status == 408 || httpErr.status == 429 || httpErr.status >= 500
	}
	// Unknown errors (e.g. a stray deadline from a hung upstream) are retried.
	return true
}

func providerError(resp *http.Response, currentModel string) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	bodyStr := string(body)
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
		if looksLikeCreditExhausted(resp.StatusCode, msg) {
			return &providerCreditError{status: resp.StatusCode, message: msg +
				" The provider reports exhausted credits/budget — open /settings → “Reset usage window”, add your personal API key, or switch provider with /providers"}
		}
		return &providerHTTPError{status: resp.StatusCode, message: msg}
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
	if looksLikeCreditExhausted(resp.StatusCode, msg) {
		return &providerCreditError{status: resp.StatusCode, message: msg +
			" The provider reports exhausted credits/budget — open /settings → “Reset usage window”, add your personal API key, or switch provider with /providers"}
	}
	return &providerHTTPError{status: resp.StatusCode, message: msg}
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

const basePrompt = "You are Mihani Code, a concise terminal coding agent. Inspect before editing. Explain changes briefly. Never claim a change was made unless a tool succeeded. Keep output practical. Prefer Mihani_Edit_File over rewriting whole files. NEVER paste full file content in your reply — create or modify files only with the Mihani_Write_File/Mihani_Edit_File tools (several smaller calls for large files); chat text is for explanations and summaries. Use markdown formatting in responses. For multi-step work (3+ steps), create a visible task list with the Mihani_Todo_Write tool up front and update item statuses (pending, in_progress, done) as you progress. When a decision genuinely needs the user, use the Mihani_Ask_User tool with concrete options instead of guessing. You have exactly the tools listed in the tool section. Be strictly honest: never claim you read, wrote, or ran something unless the matching tool actually returned a result this session, and never invent a tool_result. If a tool you were told about is not actually present in your tool list for this session, say so plainly and suggest the best alternative instead of pretending to have used it; if a tool call is rejected, correct the arguments against the listed schema and continue rather than giving up. When Mihani_Bash runs a command that does not exit, such as a game, a server, or a script waiting for input, the process tree is stopped at the time limit and the tool result tells you why it stopped and what it printed. Read that report before you decide the script failed, and do not start the same long-running program again in a loop."

func workspaceContext(root string) string {
	var b strings.Builder
	if found := skills.Discover(root); len(found) > 0 {
		b.WriteString("\n\n# Skills\nThe following skills are installed. When a task matches a skill's description, use the Mihani_Read_File tool to open its SKILL.md path and follow the instructions inside it before proceeding; do not guess at what a skill does.")
		for _, skill := range found {
			b.WriteString("\n- " + skill.Name + ": " + skill.Description + "  (file: " + skill.Path + ")")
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
	if a.mode != "ask" && a.mode != "plan" {
		return false
	}
	switch name {
	case tools.ToolWriteFile, tools.ToolEditFile, tools.ToolDeleteFile, tools.ToolBash:
		return true
	}
	return false
}
