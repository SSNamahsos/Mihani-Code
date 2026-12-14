package agent

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/SSNamahsos/Mihani-Code/internal/secrets"
	"github.com/SSNamahsos/Mihani-Code/internal/tools"
)

const subagentMaxIterations = 15

// runSubagent launches a focused, read-only child Agent with a fresh context
// window to investigate a subsystem or broad codebase question without
// crowding the parent session's context.
func (a *Agent) runSubagent(ctx context.Context, input map[string]any, id string, emit func(Event)) (string, error) {
	if a.subagentDepth > 0 {
		res := "ERROR: nested subagents are not allowed; complete the research directly with your read tools."
		emit(Event{Kind: "tool_done", Tool: tools.ToolSubagent, ToolResult: res, ToolCallID: id, Input: input})
		return res, nil
	}
	task := strings.TrimSpace(fmt.Sprint(input["prompt"]))
	if task == "" || task == "<nil>" {
		task = strings.TrimSpace(fmt.Sprint(input["task"]))
	}
	if task == "" || task == "<nil>" {
		res := "ERROR: Mihani_Subagent requires a non-empty prompt"
		emit(Event{Kind: "tool_done", Tool: tools.ToolSubagent, ToolResult: res, ToolCallID: id, Input: input})
		return res, nil
	}
	focus := strings.TrimSpace(fmt.Sprint(input["focus"]))
	if focus == "<nil>" {
		focus = ""
	}

	subPrompt := "You are a focused read-only research subagent. Investigate the codebase using read/search tools and return a concise, high-signal report with exact file paths, symbol names, and line numbers.\n\nTask:\n" + task
	if focus != "" {
		subPrompt += "\n\nStart looking in: " + focus
	}

	subCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()

	child := &Agent{
		Cfg:           a.Cfg,
		Root:          a.Root,
		Client:        a.Client,
		MaxIterations: subagentMaxIterations,
		subagentDepth: a.subagentDepth + 1,
		lspMgr:        a.LSP(),
		sharedLSP:     true,
	}
	defer child.Close()

	var answer strings.Builder
	stepCount := 0
	err := child.Send(subCtx, subPrompt, "plan",
		func(string, map[string]any) bool { return false }, // strictly read-only
		func(ev Event) {
			switch ev.Kind {
			case "text":
				answer.WriteString(ev.Text)
			case "tool_start":
				stepCount++
				emit(Event{Kind: "activity", Text: fmt.Sprintf("subagent (%d): %s", stepCount, ev.Tool)})
			}
		})

	out := strings.TrimSpace(StripToolCalls(answer.String()))
	if err != nil {
		if out != "" {
			out += "\n(subagent stopped early: " + DescribeError(err) + ")"
		} else {
			out = "ERROR: subagent failed: " + DescribeError(err)
		}
	}
	if out == "" {
		out = "(subagent returned no findings)"
	}
	out = secrets.Redact(clip(out, 5500))
	emit(Event{Kind: "tool_done", Tool: tools.ToolSubagent, ToolResult: out, ToolCallID: id, Input: input})
	return out, nil
}
