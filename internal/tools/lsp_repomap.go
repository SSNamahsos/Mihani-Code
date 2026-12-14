package tools

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/SSNamahsos/Mihani-Code/internal/lsp"
	"github.com/SSNamahsos/Mihani-Code/internal/repomap"
)

// postEditDiagnostics combines instant built-in syntax checks with live LSP
// type/compiler diagnostics when a language server is available.
func (r Runner) postEditDiagnostics(ctx context.Context, path string) string {
	syntax := strings.TrimSpace(CheckDiagnostics(ctx, path))
	if syntax != "" {
		return formatDiagnostics(syntax)
	}
	if r.LSP == nil {
		return ""
	}
	lspDiag := strings.TrimSpace(r.LSP.DiagnosticsForFile(ctx, path, 1200*time.Millisecond))
	if lspDiag == "" {
		return ""
	}
	return "\n[lsp diagnostics]\n" + lspDiag
}

func runRepoMap(r Runner, in map[string]any) string {
	sub := strings.TrimSpace(fmt.Sprint(in["path"]))
	if sub == "<nil>" {
		sub = ""
	}
	query := strings.TrimSpace(fmt.Sprint(in["query"]))
	if query == "<nil>" {
		query = ""
	}
	maxTokens := intInput(in, "max_tokens")
	if maxTokens <= 0 {
		maxTokens = 2500
	}
	if maxTokens > 8000 {
		maxTokens = 8000
	}
	includeTests := false
	if v, ok := in["include_tests"].(bool); ok {
		includeTests = v
	}
	out := repomap.Build(r.Root, repomap.Options{
		SubPath:      sub,
		Query:        query,
		MaxChars:     maxTokens * 4,
		IncludeTests: includeTests,
	})
	if out == "" {
		return "No supported source files found to map."
	}
	return out
}

func runLSP(ctx context.Context, r Runner, in map[string]any) string {
	action := strings.ToLower(strings.TrimSpace(fmt.Sprint(in["action"])))
	if action == "" || action == "<nil>" {
		return "ERROR: Mihani_LSP requires action (definition | references | hover | symbols | workspace_symbols | diagnostics | status)"
	}

	mgr := r.LSP
	var owned *lsp.Manager
	if mgr == nil {
		owned = lsp.NewManager(r.Root)
		mgr = owned
		defer owned.Close()
	}

	if action == "status" {
		statuses := mgr.Status()
		if len(statuses) == 0 {
			return "No supported LSP source languages detected in this workspace."
		}
		var b strings.Builder
		for _, st := range statuses {
			state := "not installed"
			if st.Running {
				state = "running"
			} else if st.Installed {
				state = "installed (ready)"
			}
			fmt.Fprintf(&b, "%-12s %-28s %-18s (%d files)\n", st.Language, st.Server, state, st.Files)
		}
		return strings.TrimRight(b.String(), "\n")
	}

	lctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	if action == "workspace_symbols" {
		query := strings.TrimSpace(fmt.Sprint(in["query"]))
		if query == "<nil>" {
			query = ""
		}
		syms, err := mgr.WorkspaceSymbols(lctx, query)
		if err != nil {
			return "ERROR: lsp workspace_symbols: " + err.Error()
		}
		if len(syms) == 0 {
			return "No workspace symbols found for query " + fmt.Sprintf("%q", query) + "."
		}
		return lsp.FormatSymbols(syms, r.Root, 60)
	}

	rawPath := strings.TrimSpace(fmt.Sprint(in["path"]))
	if rawPath == "" || rawPath == "<nil>" {
		return fmt.Sprintf("ERROR: Mihani_LSP action %q requires path", action)
	}
	filePath, err := r.path(rawPath)
	if err != nil {
		return "ERROR: " + err.Error()
	}

	cl, serverName, err := mgr.ClientForFile(lctx, filePath)
	if err != nil {
		return fmt.Sprintf("ERROR: failed to start LSP server %s: %v", serverName, err)
	}
	if cl == nil {
		lang := lsp.ServerKeyForFile(filePath)
		if lang == "" {
			return "No language server is configured for " + rawPath
		}
		return fmt.Sprintf("No LSP server installed on PATH for %s (install %s to enable live type & symbol navigation).", lang, serverName)
	}

	line := intInput(in, "line")
	col := intInput(in, "column")
	if col <= 0 {
		col = intInput(in, "col")
	}
	if col <= 0 {
		col = 1
	}

	switch action {
	case "definition":
		if line <= 0 {
			return "ERROR: Mihani_LSP definition requires 1-based line (and optional column)"
		}
		locs, err := cl.Definition(lctx, filePath, line, col)
		if err != nil {
			return "ERROR: lsp definition: " + err.Error()
		}
		return lsp.FormatLocations(locs, r.Root, 30)

	case "references":
		if line <= 0 {
			return "ERROR: Mihani_LSP references requires 1-based line (and optional column)"
		}
		locs, err := cl.References(lctx, filePath, line, col)
		if err != nil {
			return "ERROR: lsp references: " + err.Error()
		}
		return lsp.FormatLocations(locs, r.Root, 50)

	case "hover":
		if line <= 0 {
			return "ERROR: Mihani_LSP hover requires 1-based line (and optional column)"
		}
		text, err := cl.Hover(lctx, filePath, line, col)
		if err != nil {
			return "ERROR: lsp hover: " + err.Error()
		}
		if text == "" {
			return "No hover information at that position."
		}
		return limit(text, 4000)

	case "symbols":
		syms, err := cl.DocumentSymbols(lctx, filePath)
		if err != nil {
			return "ERROR: lsp symbols: " + err.Error()
		}
		return lsp.FormatSymbols(syms, r.Root, 80)

	case "diagnostics":
		diags, err := cl.Diagnostics(lctx, filePath, 2*time.Second)
		if err != nil {
			return "ERROR: lsp diagnostics: " + err.Error()
		}
		formatted := lsp.FormatDiagnostics(diags, r.Root, 30)
		if formatted == "" {
			return "No errors or warnings reported by " + serverName + "."
		}
		return formatted

	default:
		return fmt.Sprintf("ERROR: unknown Mihani_LSP action %q (expected definition | references | hover | symbols | workspace_symbols | diagnostics | status)", action)
	}
}
