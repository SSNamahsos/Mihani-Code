package agent

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/SSNamahsos/Mihani-Code/internal/agents"
	"github.com/SSNamahsos/Mihani-Code/internal/gitx"
	"github.com/SSNamahsos/Mihani-Code/internal/secrets"
	"github.com/SSNamahsos/Mihani-Code/internal/tools"
)

const (
	subagentDefaultIterations = 15
	subagentMaxRetries        = 3
)

// runSubagent launches a focused child Agent with its own fresh context window,
// optional specialized persona (built-in or .mihani/agents/*.md), optional
// model override, optional isolated Git worktree for safe parallel edits,
// transient reconnect resilience, and live step streaming to the parent UI.
func (a *Agent) runSubagent(ctx context.Context, input map[string]any, id string, approve func(string, map[string]any) bool, emit func(Event)) (string, error) {
	if a.subagentDepth > 0 {
		res := "ERROR: nested subagents are not allowed; complete the task directly with your tools."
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

	agentName := strings.TrimSpace(fmt.Sprint(input["agent"]))
	if agentName == "<nil>" {
		agentName = ""
	}
	profile, ok := agents.Lookup(a.Root, agentName)
	if !ok {
		names := []string{}
		for _, p := range agents.Discover(a.Root) {
			names = append(names, p.Name)
		}
		res := fmt.Sprintf("ERROR: unknown subagent %q (available: %s)", agentName, strings.Join(names, ", "))
		emit(Event{Kind: "tool_done", Tool: tools.ToolSubagent, ToolResult: res, ToolCallID: id, Input: input})
		return res, nil
	}

	focus := strings.TrimSpace(fmt.Sprint(input["focus"]))
	if focus == "<nil>" {
		focus = ""
	}
	modelOverride := strings.TrimSpace(fmt.Sprint(input["model"]))
	if modelOverride == "<nil>" {
		modelOverride = ""
	}
	if modelOverride == "" {
		modelOverride = profile.Model
	}

	useWorktree := profile.Worktree
	if wtFlag, hasWT := input["worktree"].(bool); hasWT {
		useWorktree = wtFlag
	}
	if profile.Mode == "build" && !useWorktree {
		// Always isolate write-capable subagents in a Git worktree so parallel
		// workers never race on the user's working directory.
		useWorktree = true
	}

	childRoot := a.Root
	childMode := "plan"
	var (
		wt        gitx.Worktree
		hasWT     bool
		wtNote    string
		sharedLSP = true
	)
	if useWorktree {
		created, wtErr := gitx.CreateWorktree(ctx, a.Root, profile.Name)
		if wtErr != nil {
			wtNote = fmt.Sprintf("\n\nNote: could not create an isolated git worktree (%v), so you are running in read-only mode. Propose exact edits instead of modifying files.", wtErr)
			childMode = "plan"
		} else {
			wt = created
			hasWT = true
			childRoot = wt.Path
			childMode = "build"
			sharedLSP = false // isolated tree should not pollute parent LSP
		}
	}

	subPrompt := profile.Prompt + "\n\nTask:\n" + task
	if focus != "" {
		subPrompt += "\n\nStart looking in: " + focus
	}
	if wtNote != "" {
		subPrompt += wtNote
	}

	maxIter := profile.MaxIterations
	if maxIter <= 0 {
		maxIter = subagentDefaultIterations
	}

	childCfg := a.Cfg
	if modelOverride != "" {
		childCfg.CurrentModel = modelOverride
	}

	subCtx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()

	child := &Agent{
		Cfg:           childCfg,
		Root:          childRoot,
		Client:        a.Client,
		MaxIterations: maxIter,
		subagentDepth: a.subagentDepth + 1,
	}
	if sharedLSP {
		child.lspMgr = a.LSP()
		child.sharedLSP = true
	}
	defer child.Close()

	// Approval policy for the child agent:
	// - read-only subagents deny every mutating tool;
	// - isolated worktree subagents auto-approve file writes/edits inside their
	//   own worktree, while gating shell commands via the parent's policy.
	childApprove := func(name string, in map[string]any) bool {
		if childMode != "build" || !hasWT {
			return false
		}
		canon := tools.Normalize(name)
		switch canon {
		case tools.ToolWriteFile, tools.ToolEditFile, tools.ToolMultiEdit, tools.ToolDeleteFile:
			return true
		case tools.ToolBash:
			if approve != nil {
				return approve(name, in)
			}
			return false
		default:
			return false
		}
	}

	var (
		answer     strings.Builder
		progress   []string
		stepCount  int
		lastErr    error
		backoffs   = []time.Duration{2 * time.Second, 4 * time.Second}
		beforeHist = len(child.History())
	)

	pushProgress := func(line string) {
		progress = append(progress, line)
		if len(progress) > 8 {
			progress = progress[len(progress)-8:]
		}
		emit(Event{
			Kind:       "tool_output",
			Tool:       tools.ToolSubagent,
			ToolResult: strings.Join(progress, "\n"),
			ToolCallID: id,
			Input:      input,
		})
	}
	if hasWT {
		pushProgress(fmt.Sprintf("[%s] isolated worktree %s", profile.Name, wt.Branch))
	} else {
		pushProgress(fmt.Sprintf("[%s] starting (%s)", profile.Name, childMode))
	}

	childEmit := func(ev Event) {
		switch ev.Kind {
		case "text":
			answer.WriteString(ev.Text)
		case "tool_start":
			stepCount++
			detail := subagentToolHint(ev.Tool, ev.Input)
			label := fmt.Sprintf("[%s · %d/%d] %s", profile.Name, stepCount, maxIter, ev.Tool)
			if detail != "" {
				label += " " + detail
			}
			emit(Event{Kind: "activity", Text: label})
			pushProgress(label)
		}
	}

	for attempt := 1; attempt <= subagentMaxRetries; attempt++ {
		if attempt > 1 {
			delay := backoffs[min(attempt-2, len(backoffs)-1)]
			msg := fmt.Sprintf("[%s] reconnecting %d/%d…", profile.Name, attempt, subagentMaxRetries)
			emit(Event{Kind: "activity", Text: msg})
			pushProgress(msg)
			select {
			case <-time.After(delay):
			case <-subCtx.Done():
				lastErr = subCtx.Err()
				break
			}
			child.ForceFreshConnection()
		}
		if attempt > 1 && child.HasTurnProgress(beforeHist) {
			child.SanitizeForResume()
			lastErr = child.ResumeTurn(subCtx, childMode, childApprove, childEmit)
		} else {
			if attempt > 1 {
				child.TrimHistory(beforeHist)
				answer.Reset()
			}
			lastErr = child.Send(subCtx, subPrompt, childMode, childApprove, childEmit)
		}
		if lastErr == nil || subCtx.Err() != nil || !Retriable(lastErr) {
			break
		}
	}

	out := strings.TrimSpace(StripToolCalls(answer.String()))
	if lastErr != nil {
		if out != "" {
			out += "\n(subagent stopped early: " + DescribeError(lastErr) + ")"
		} else {
			out = "ERROR: subagent failed: " + DescribeError(lastErr)
		}
	}
	if out == "" {
		out = "(subagent returned no findings)"
	}

	if hasWT {
		changed, status, diff := gitx.WorktreeSummary(context.Background(), wt.Path)
		if !changed {
			_ = gitx.RemoveWorktree(context.Background(), a.Root, wt)
		} else {
			var wb strings.Builder
			fmt.Fprintf(&wb, "\n\n[worktree changes]\nbranch: %s\npath: %s\nstatus:\n%s", wt.Branch, wt.Path, status)
			if strings.TrimSpace(diff) != "" {
				fmt.Fprintf(&wb, "\ndiff:\n%s", clip(diff, 2200))
			}
			wb.WriteString("\n(Inspect or clean with /worktrees, or merge branch " + wt.Branch + ")")
			out += wb.String()
		}
	}

	out = secrets.Redact(clip(out, 6500))
	emit(Event{Kind: "tool_done", Tool: tools.ToolSubagent, ToolResult: out, ToolCallID: id, Input: input})
	return out, nil
}

func subagentToolHint(tool string, in map[string]any) string {
	for _, k := range []string{"path", "pattern", "query", "command", "action"} {
		if v, ok := in[k]; ok {
			s := strings.TrimSpace(fmt.Sprint(v))
			if s != "" && s != "<nil>" {
				if len(s) > 50 {
					s = s[:47] + "..."
				}
				return s
			}
		}
	}
	return ""
}
