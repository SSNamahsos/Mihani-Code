package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/SSNamahsos/Mihani-Code/internal/lsp"
	xhtml "golang.org/x/net/html"
)

type Tool struct {
	Name, Description string
	Dangerous         bool
	Schema            map[string]any
}

// Canonical tool names. Every tool the agent exposes is Mihani-branded:
// Mihani_Read_File, Mihani_Write_File, … Constants keep call sites honest.
const (
	ToolReadFile    = "Mihani_Read_File"
	ToolListDir     = "Mihani_List_Dir"
	ToolSearchFiles = "Mihani_Search_Files"
	ToolGrep        = "Mihani_Grep"
	ToolWriteFile   = "Mihani_Write_File"
	ToolEditFile    = "Mihani_Edit_File"
	ToolMultiEdit   = "Mihani_Multi_Edit"
	ToolDeleteFile  = "Mihani_Delete_File"
	ToolAskUser     = "Mihani_Ask_User"
	ToolTodoWrite   = "Mihani_Todo_Write"
	ToolBash        = "Mihani_Bash"
	ToolWebSearch   = "Mihani_Web_Search"
	ToolWebFetch    = "Mihani_Web_Fetch"
	ToolGlob        = "Mihani_Glob"
	ToolImageReader = "Mihani_Image_Reader"
	ToolSubagent    = "Mihani_Subagent"
	ToolLSP         = "Mihani_LSP"
	ToolRepoMap     = "Mihani_Repo_Map"
)

// legacyNames maps pre-v0.3.0 tool names (and any case variant of the new
// ones) to their canonical Mihani_* spelling, so restored sessions, older
// models, and stray inputs keep resolving to the right tool.
var legacyNames = map[string]string{
	"read_file":           ToolReadFile,
	"list_dir":            ToolListDir,
	"search_files":        ToolSearchFiles,
	"grep":                ToolGrep,
	"write_file":          ToolWriteFile,
	"edit_file":           ToolEditFile,
	"multi_edit":          ToolMultiEdit,
	"delete_file":         ToolDeleteFile,
	"ask_user":            ToolAskUser,
	"todo_write":          ToolTodoWrite,
	"bash":                ToolBash,
	"web_search":          ToolWebSearch,
	"web_fetch":           ToolWebFetch,
	"glob":                ToolGlob,
	"image_reader":        ToolImageReader,
	"subagent":            ToolSubagent,
	"task":                ToolSubagent,
	"lsp":                 ToolLSP,
	"repo_map":            ToolRepoMap,
	"repomap":             ToolRepoMap,
	"mihani_read_file":    ToolReadFile,
	"mihani_list_dir":     ToolListDir,
	"mihani_search_files": ToolSearchFiles,
	"mihani_grep":         ToolGrep,
	"mihani_write_file":   ToolWriteFile,
	"mihani_edit_file":    ToolEditFile,
	"mihani_multi_edit":   ToolMultiEdit,
	"mihani_delete_file":  ToolDeleteFile,
	"mihani_ask_user":     ToolAskUser,
	"mihani_todo_write":   ToolTodoWrite,
	"mihani_bash":         ToolBash,
	"mihani_web_search":   ToolWebSearch,
	"mihani_web_fetch":    ToolWebFetch,
	"mihani_glob":         ToolGlob,
	"mihani_image_reader": ToolImageReader,
	"mihani_subagent":     ToolSubagent,
	"mihani_lsp":          ToolLSP,
	"mihani_repo_map":     ToolRepoMap,
}

// LegacyNames exposes the pre-rename tool names so call-format detectors can
// also recognize older spellings a model might emit.
func LegacyNames() map[string]string { return legacyNames }

// Normalize resolves any spelling of a tool name — legacy pre-rename names,
// wrong case — to its canonical Mihani_* form. MCP names (mcp.server.tool)
// pass through untouched.
func Normalize(name string) string {
	if strings.HasPrefix(name, "mcp.") {
		return name
	}
	if canonical, ok := legacyNames[strings.ToLower(strings.TrimSpace(name))]; ok {
		return canonical
	}
	return name
}

var Registry = []Tool{
	{Name: ToolReadFile, Description: "Read a text file one page at a time. Paths can be relative to the workspace or absolute paths anywhere on the system. Pass offset (1-based start line) and limit (max lines, default 400) to read any range; every result reports the file's total line count so you can read the whole file by paging (e.g. offset 1..”N/2“ repeatedly), and a half by starting at total/2. Read large files as several windows instead of relying on a single read.", Schema: objectSchema(map[string]any{
		"path":   stringProperty("Path to the file (relative to workspace or absolute)"),
		"offset": map[string]any{"type": "integer", "description": "1-based line number to start reading from (optional)"},
		"limit":  map[string]any{"type": "integer", "description": "Maximum number of lines to read (optional, default 400)"},
	}, "path")},
	{Name: ToolListDir, Description: "List files in a directory (relative to workspace or absolute)", Schema: objectSchema(map[string]any{"path": stringProperty("Directory path (optional, default workspace root)")}, "")},
	{Name: ToolSearchFiles, Description: "Search text in project files or any directory", Schema: objectSchema(map[string]any{"pattern": stringProperty("Text to search"), "path": stringProperty("Directory path (optional, default workspace root)")}, "pattern")},
	{Name: ToolGrep, Description: "Search files with a regular expression and get the actual matches back as path:line: text — the fast way to find where something lives before reading the file. Skips vendored/build directories and binary files.", Schema: objectSchema(map[string]any{
		"pattern":     stringProperty("Regular expression (Go syntax), e.g. func \\w+\\("),
		"path":        stringProperty("Directory or file to search in (optional, default workspace root)"),
		"ignore_case": map[string]any{"type": "boolean", "description": "Case-insensitive match (optional, default false)"},
	}, "pattern")},
	{Name: ToolWriteFile, Description: "Create or overwrite a file (relative to workspace or absolute path)", Dangerous: true, Schema: objectSchema(map[string]any{"path": stringProperty("Path to the file (relative to workspace or absolute)"), "content": stringProperty("Complete file content")}, "path", "content")},
	{Name: ToolEditFile, Description: "Replace one exact block in a file (supports CRLF and indentation-tolerant matching)", Dangerous: true, Schema: objectSchema(map[string]any{"path": stringProperty("Path to the file (relative to workspace or absolute)"), "old_str": stringProperty("Unique text to replace"), "new_str": stringProperty("Replacement text")}, "path", "old_str", "new_str")},
	{Name: ToolMultiEdit, Description: "Apply multiple ordered edits to a single file atomically in one call. All edits are validated in memory before writing; if any edit fails, the file is unchanged. Prefer this over repeated Mihani_Edit_File calls on the same file.", Dangerous: true, Schema: objectSchema(map[string]any{
		"path": stringProperty("Path to the file (relative to workspace or absolute)"),
		"edits": map[string]any{
			"type":        "array",
			"description": "Ordered list of {old_str, new_str} replacements to apply sequentially",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"old_str": stringProperty("Unique text to replace"),
					"new_str": stringProperty("Replacement text"),
				},
				"required": []any{"old_str", "new_str"},
			},
		},
	}, "path", "edits")},
	{Name: ToolDeleteFile, Description: "Delete a file, or an entire directory including everything inside it (recursive). Always prefer this over bash rm/del/rmdir for deletions. Requires user approval.", Dangerous: true, Schema: objectSchema(map[string]any{"path": stringProperty("Path of the file or directory to delete (relative to workspace or absolute)")}, "path")},
	{Name: ToolSubagent, Description: "Spawn a focused subagent with its own fresh context window. Built-in profiles: explore (default, read-only researcher), reviewer (read-only code/bug audit), architect (read-only design plan), coder (isolated Git worktree worker that can edit & test safely). Also supports custom agents defined in .mihani/agents/*.md. Multiple subagents can run in parallel.", Schema: objectSchema(map[string]any{
		"prompt":   stringProperty("Clear task description and what exact findings/paths/changes the subagent should return"),
		"agent":    stringProperty("Optional subagent profile name: explore (default), reviewer, architect, coder, or a custom .mihani/agents/<name>.md"),
		"focus":    stringProperty("Optional directory or file area to start inspecting (relative to workspace)"),
		"model":    stringProperty("Optional model override for this subagent (default inherits active model)"),
		"worktree": map[string]any{"type": "boolean", "description": "Optional: isolate the subagent in a dedicated Git worktree so it can safely edit files without touching the main working tree"},
	}, "prompt")},
	{Name: ToolAskUser, Description: "Ask the user a question mid-task and wait for their answer. The question is shown in the terminal as a menu: pick one of your options or type a custom answer. Use it whenever you genuinely need a user decision — ambiguous requirements, preferences, or a choice between approaches. You may ask several questions in a row; each answer is returned to you.", Schema: objectSchema(map[string]any{
		"question": stringProperty("The question to ask the user"),
		"options":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Short answer choices to show as menu items (0-6). Omit for a free-text question."},
	}, "question")},
	{Name: ToolTodoWrite, Description: "Create or update the task list the user watches in the terminal. Send the FULL current list every call (statuses: pending, in_progress, done). Use it for multi-step work so the user sees what is done, running, and next; update statuses as you progress and mark items done the moment they are verified.", Schema: objectSchema(map[string]any{
		"todos": map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{
			"content": stringProperty("Task description"),
			"status":  map[string]any{"type": "string", "enum": []any{"pending", "in_progress", "done"}, "description": "pending | in_progress | done"},
		}, "required": []any{"content"}}, "description": "The complete todo list, in order."},
	}, "todos")},
	{Name: ToolBash, Description: "Run a shell command in the workspace. On Windows the command executes with cmd.exe (batch syntax: &&, for %var in (...) do, dir); on Unix it runs in sh/bash. Commands time out after 60 seconds by default; pass timeout (seconds, max 300) for long work such as builds. If the command is still running at the limit, the whole process tree is killed and the result reports why it stopped plus the output captured so far. Use that report to see what a game, server, or other non-exiting script did.", Dangerous: true, Schema: objectSchema(map[string]any{"command": stringProperty("Command to execute"), "timeout": map[string]any{"type": "integer", "description": "Timeout in seconds (optional, default 60, max 300)"}}, "command")},
	{Name: ToolWebSearch, Description: "Search the web and get top results (title, url, snippet). Use it to find sources, article pages, image URLs, or current information, then open a specific result with Mihani_Web_Fetch.", Schema: objectSchema(map[string]any{"query": stringProperty("Search query")}, "query")},
	{Name: ToolWebFetch, Description: "Fetch a URL and return its content as text (HTML is stripped to readable text, capped at 40KB). Pass save_to (relative to workspace or absolute path) to download the raw bytes to a file instead — use that for images, e.g. save_to \"img/coffee.jpg\" from a direct image URL.", Schema: objectSchema(map[string]any{"url": stringProperty("URL to fetch (http/https)"), "save_to": map[string]any{"type": "string", "description": "Optional path to save the raw response to (relative to workspace or absolute)"}}, "url")},
	{Name: ToolGlob, Description: "Find files by glob pattern, e.g. \"**/*.go\", \"src/**/*.ts\", \"*.png\". Returns matching relative paths (directories listed too, suffixed /).", Schema: objectSchema(map[string]any{"pattern": stringProperty("Glob pattern, e.g. **/*.go"), "path": stringProperty("Directory to search in (optional, default workspace root)")}, "pattern")},
	{Name: ToolImageReader, Description: "Inspect an image file without opening it in a viewer: returns the format (png/jpeg/gif), pixel dimensions, and byte size. Use it to check screenshots and image assets before referencing or resizing them.", Schema: objectSchema(map[string]any{"path": stringProperty("Path to the image file (relative to workspace or absolute)")}, "path")},
	{Name: ToolRepoMap, Description: "Build a compact AST/symbol map of the codebase (or a subdirectory) showing files ranked by cross-file importance with their types, classes, functions, and line numbers. Use this first on unfamiliar or large repositories to understand architecture with minimal tokens.", Schema: objectSchema(map[string]any{
		"path":          stringProperty("Optional subdirectory to zoom into (default workspace root)"),
		"query":         stringProperty("Optional keyword or symbol name to prioritize related files"),
		"max_tokens":    map[string]any{"type": "integer", "description": "Approximate token budget (optional, default 2500, max 8000)"},
		"include_tests": map[string]any{"type": "boolean", "description": "Include test files (optional, default false)"},
	}, "")},
	{Name: ToolLSP, Description: "Query a live Language Server (gopls, typescript-language-server, pyright, rust-analyzer, clangd, dart, etc.) for IDE-grade code intelligence: go-to-definition, find-references, hover type info, document/workspace symbols, or live type diagnostics.", Schema: objectSchema(map[string]any{
		"action": map[string]any{"type": "string", "enum": []any{"definition", "references", "hover", "symbols", "workspace_symbols", "diagnostics", "status"}, "description": "LSP operation to perform"},
		"path":   stringProperty("File path (required for definition, references, hover, symbols, diagnostics)"),
		"line":   map[string]any{"type": "integer", "description": "1-based line number (for definition, references, hover)"},
		"column": map[string]any{"type": "integer", "description": "1-based column number (for definition, references, hover; default 1)"},
		"query":  stringProperty("Symbol query string (for workspace_symbols)"),
	}, "action")},
}

func stringProperty(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}
func objectSchema(properties map[string]any, required ...string) map[string]any {
	schema := map[string]any{"type": "object", "properties": properties}
	if len(required) > 0 && required[0] != "" {
		schema["required"] = required
	}
	return schema
}
func Lookup(name string) Tool {
	name = Normalize(name)
	for _, tool := range Registry {
		if tool.Name == name {
			return tool
		}
	}
	return Tool{Name: name, Description: "Unknown tool"}
}

type Runner struct {
	Root     string
	OnOutput func(string)
	LSP      *lsp.Manager
}

func (r Runner) path(name string) (string, error) {
	p := strings.TrimSpace(name)
	if p == "" || p == "<nil>" {
		return "", fmt.Errorf("missing path")
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(r.Root, p)
	}
	return filepath.Abs(p)
}
func (r Runner) Run(ctx context.Context, rawName string, in map[string]any) string {
	name := Normalize(rawName)
	switch name {
	case ToolReadFile:
		p, e := r.path(fmt.Sprint(in["path"]))
		if e != nil {
			return "ERROR: " + e.Error()
		}
		b, e := os.ReadFile(p)
		if e != nil {
			return "ERROR: " + e.Error()
		}
		lines := strings.Split(strings.TrimRight(normalizeNewlines(string(b)), "\n"), "\n")
		total := len(lines)

		offset := intInput(in, "offset")
		limit := intInput(in, "limit")
		if limit <= 0 {
			limit = 400
		}
		if offset <= 0 {
			offset = 1
		}
		if total == 1 && lines[0] == "" {
			total = 0
		}
		if offset > total {
			return fmt.Sprintf("(file has %d lines; offset %d is past the end)", total, offset)
		}
		end := offset - 1 + limit
		if end > total {
			end = total
		}
		numWidth := len(fmt.Sprint(end))
		if numWidth < 4 {
			numWidth = 4
		}
		var pageBuf strings.Builder
		for i := offset - 1; i < end; i++ {
			if i > offset-1 {
				pageBuf.WriteByte('\n')
			}
			fmt.Fprintf(&pageBuf, "%*d| %s", numWidth, i+1, lines[i])
		}
		footer := fmt.Sprintf("\n[lines %d-%d of %d]", offset, end, total)
		if end < total {
			footer += fmt.Sprintf(" — next page: {\"offset\": %d, \"limit\": %d}", end+1, limit)
		}
		if offset == 1 && end < total {
			footer += fmt.Sprintf(" (half point: offset %d)", total/2)
		}
		return pageBuf.String() + footer
	case ToolListDir:
		p := fmt.Sprint(in["path"])
		if p == "<nil>" || p == "" {
			p = "."
		}
		a, e := r.path(p)
		if e != nil {
			return "ERROR: " + e.Error()
		}
		es, e := os.ReadDir(a)
		if e != nil {
			return "ERROR: " + e.Error()
		}
		var out []string
		for _, x := range es {
			n := x.Name()
			if x.IsDir() {
				n += "/"
			}
			out = append(out, n)
		}
		return strings.Join(out, "\n")
	case ToolSearchFiles:
		root := fmt.Sprint(in["path"])
		if root == "<nil>" || root == "" {
			root = "."
		}
		a, e := r.path(root)
		if e != nil {
			return "ERROR: " + e.Error()
		}
		pat := fmt.Sprint(in["pattern"])
		if pat == "<nil>" {
			return "ERROR: missing search pattern"
		}
		var out []string
		filepath.Walk(a, func(p string, i os.FileInfo, e error) error {
			if e != nil || i == nil {
				return nil
			}
			if i.IsDir() {
				if skipDirs[i.Name()] {
					return filepath.SkipDir
				}
				return nil
			}
			if i.Size() > maxSearchFileSize {
				return nil
			}
			b, er := os.ReadFile(p)
			if er != nil || isBinary(b) || !strings.Contains(string(b), pat) {
				return nil
			}
			display := p
			if rel, err := filepath.Rel(r.Root, p); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				display = rel
			}
			out = append(out, display)
			if len(out) >= 500 {
				return filepath.SkipAll
			}
			return nil
		})
		if len(out) == 0 {
			return "No matches found."
		}
		return limit(strings.Join(out, "\n"), 8000)
	case ToolWriteFile:
		p, e := r.path(fmt.Sprint(in["path"]))
		if e != nil {
			return "ERROR: " + e.Error()
		}
		if e = snapshot(r.Root, p); e != nil {
			return "ERROR: snapshot failed: " + e.Error()
		}
		if e = os.MkdirAll(filepath.Dir(p), 0755); e != nil {
			return "ERROR: " + e.Error()
		}
		if e = os.WriteFile(p, []byte(fmt.Sprint(in["content"])), 0644); e != nil {
			return "ERROR: " + e.Error()
		}
		return "OK: wrote " + p + r.postEditDiagnostics(ctx, p)
	case ToolEditFile:
		p, e := r.path(fmt.Sprint(in["path"]))
		if e != nil {
			return "ERROR: " + e.Error()
		}
		b, e := os.ReadFile(p)
		if e != nil {
			return "ERROR: " + e.Error()
		}
		old, newv := fmt.Sprint(in["old_str"]), fmt.Sprint(in["new_str"])
		content := string(b)
		updated, count, err := applyReplacement(content, old, newv)
		if err != nil {
			return "ERROR: " + err.Error()
		}
		if e = snapshot(r.Root, p); e != nil {
			return "ERROR: snapshot failed: " + e.Error()
		}
		res := writeEdit(p, updated, count)
		if strings.HasPrefix(res, "OK:") {
			res += r.postEditDiagnostics(ctx, p)
		}
		return res
	case ToolMultiEdit:
		p, e := r.path(fmt.Sprint(in["path"]))
		if e != nil {
			return "ERROR: " + e.Error()
		}
		edits, err := parseEditList(in["edits"])
		if err != nil {
			return "ERROR: " + err.Error()
		}
		b, e := os.ReadFile(p)
		if e != nil {
			return "ERROR: " + e.Error()
		}
		updated, err := applyMultipleReplacements(string(b), edits)
		if err != nil {
			return "ERROR: " + err.Error()
		}
		if e = snapshot(r.Root, p); e != nil {
			return "ERROR: snapshot failed: " + e.Error()
		}
		res := writeEdit(p, updated, len(edits))
		if strings.HasPrefix(res, "OK:") {
			res += r.postEditDiagnostics(ctx, p)
		}
		return res
	case ToolDeleteFile:
		p, e := r.path(fmt.Sprint(in["path"]))
		if e != nil {
			return "ERROR: " + e.Error()
		}
		if p == r.Root {
			return "ERROR: refusing to delete the workspace root"
		}
		vol := filepath.VolumeName(p)
		if p == "/" || p == vol || p == filepath.Clean(vol+string(filepath.Separator)) {
			return "ERROR: refusing to delete root directory"
		}
		if e = snapshot(r.Root, p); e != nil {
			return "ERROR: snapshot failed: " + e.Error()
		}
		info, e := os.Stat(p)
		if e != nil {
			return "ERROR: " + e.Error()
		}
		if info.IsDir() {
			if e = os.RemoveAll(p); e != nil {
				return "ERROR: " + e.Error()
			}
			return "OK: deleted directory " + p
		}
		if e = os.Remove(p); e != nil {
			return "ERROR: " + e.Error()
		}
		return "OK: deleted " + p
	case ToolTodoWrite:
		list, e := ParseTodoList(in["todos"])
		if e != nil {
			return "ERROR: " + e.Error()
		}
		return "OK: " + FormatTodoList(list)
	case ToolBash:
		timeoutSec := 60
		if t := intInput(in, "timeout"); t > 0 {
			if t > 300 {
				t = 300
			}
			timeoutSec = t
		}
		return r.runBash(ctx, fmt.Sprint(in["command"]), timeoutSec)
	case ToolGlob:
		return runGlob(r.Root, in)
	case ToolGrep:
		return runGrep(r.Root, in)
	case ToolImageReader:
		return runImageRead(r, in)
	case ToolWebSearch:
		return runWebSearch(ctx, in)
	case ToolWebFetch:
		return runWebFetch(ctx, r, in)
	case ToolRepoMap:
		return runRepoMap(r, in)
	case ToolLSP:
		return runLSP(ctx, r, in)
	default:
		return "ERROR: unknown tool " + name
	}
}
func writeEdit(p, s string, replacements int) string {
	if e := os.WriteFile(p, []byte(s), 0644); e != nil {
		return "ERROR: " + e.Error()
	}
	word := "replacement"
	if replacements != 1 {
		word = "replacements"
	}
	return fmt.Sprintf("OK: edited %s (%d %s)", p, replacements, word)
}

type editSpec struct {
	OldStr string
	NewStr string
}

func parseEditList(v any) ([]editSpec, error) {
	var items []map[string]any
	switch raw := v.(type) {
	case []map[string]any:
		items = raw
	case []any:
		for _, item := range raw {
			if mm, ok := item.(map[string]any); ok {
				items = append(items, mm)
			}
		}
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("edits must be a non-empty array of {old_str, new_str}")
	}
	out := make([]editSpec, 0, len(items))
	for i, item := range items {
		oldRaw, hasOld := item["old_str"]
		newRaw, hasNew := item["new_str"]
		if !hasOld || !hasNew {
			return nil, fmt.Errorf("edit #%d must include both old_str and new_str", i+1)
		}
		oldStr := fmt.Sprint(oldRaw)
		if oldStr == "" {
			return nil, fmt.Errorf("edit #%d has empty old_str", i+1)
		}
		out = append(out, editSpec{OldStr: oldStr, NewStr: fmt.Sprint(newRaw)})
	}
	return out, nil
}

func applyMultipleReplacements(content string, edits []editSpec) (string, error) {
	cur := content
	for i, ed := range edits {
		next, _, err := applyReplacement(cur, ed.OldStr, ed.NewStr)
		if err != nil {
			return content, fmt.Errorf("edit #%d failed: %w", i+1, err)
		}
		cur = next
	}
	return cur, nil
}

// applyReplacement replaces old with new exactly once. It runs three
// increasingly tolerant passes:
//  1. Exact substring match.
//  2. Newline-normalized match (\n vs \r\n), preserving the file's original
//     line endings.
//  3. Line-trimmed match (tolerating leading/trailing whitespace drift while
//     still requiring an unambiguous single match).
func applyReplacement(content, old, newv string) (string, int, error) {
	if old == "" {
		return content, 0, fmt.Errorf("old_str must not be empty")
	}
	if n := strings.Count(content, old); n == 1 {
		return strings.Replace(content, old, newv, 1), 1, nil
	} else if n > 1 {
		return content, 0, fmt.Errorf("old_str must match exactly once (found %d matches)", n)
	}

	hasCRLF := strings.Contains(content, "\r\n")
	normContent := normalizeNewlines(content)
	normOld := normalizeNewlines(old)
	normNew := normalizeNewlines(newv)

	if n := strings.Count(normContent, normOld); n == 1 {
		updated := strings.Replace(normContent, normOld, normNew, 1)
		if hasCRLF {
			updated = strings.ReplaceAll(updated, "\n", "\r\n")
		}
		return updated, 1, nil
	} else if n > 1 {
		return content, 0, fmt.Errorf("old_str must match exactly once (found %d matches after newline normalization)", n)
	}

	// Pass 3: whitespace-trimmed line-block match.
	if updated, ok, count := applyTrimmedLineMatch(normContent, normOld, normNew); ok {
		if hasCRLF {
			updated = strings.ReplaceAll(updated, "\n", "\r\n")
		}
		return updated, 1, nil
	} else if count > 1 {
		return content, 0, fmt.Errorf("old_str must match exactly once (found %d matches after whitespace normalization)", count)
	}

	return content, 0, fmt.Errorf("old_str not found in file")
}

// applyTrimmedLineMatch locates a unique block of consecutive lines matching
// oldLines after TrimSpace and replaces them while preserving the target block's
// leading indentation delta when applicable.
func applyTrimmedLineMatch(content, old, newv string) (string, bool, int) {
	fileLines := strings.Split(content, "\n")
	oldLines := strings.Split(old, "\n")
	// Avoid matching degenerate empty-only blocks.
	hasNonEmpty := false
	for _, l := range oldLines {
		if strings.TrimSpace(l) != "" {
			hasNonEmpty = true
			break
		}
	}
	if !hasNonEmpty || len(oldLines) > len(fileLines) {
		return content, false, 0
	}

	var matches []int
	for i := 0; i <= len(fileLines)-len(oldLines); i++ {
		matched := true
		for j := 0; j < len(oldLines); j++ {
			if strings.TrimSpace(fileLines[i+j]) != strings.TrimSpace(oldLines[j]) {
				matched = false
				break
			}
		}
		if matched {
			matches = append(matches, i)
		}
	}
	if len(matches) != 1 {
		return content, false, len(matches)
	}

	start := matches[0]
	// Compute indentation difference from the first non-empty line in the match.
	oldIndent := ""
	fileIndent := ""
	for j := 0; j < len(oldLines); j++ {
		if strings.TrimSpace(oldLines[j]) != "" {
			oldIndent = leadingWhitespace(oldLines[j])
			fileIndent = leadingWhitespace(fileLines[start+j])
			break
		}
	}
	newLines := strings.Split(newv, "\n")
	adjusted := make([]string, len(newLines))
	for j, line := range newLines {
		if strings.TrimSpace(line) == "" {
			adjusted[j] = line
			continue
		}
		if oldIndent != fileIndent {
			if strings.HasPrefix(line, oldIndent) {
				adjusted[j] = fileIndent + strings.TrimPrefix(line, oldIndent)
				continue
			}
		}
		adjusted[j] = line
	}

	out := make([]string, 0, len(fileLines)-len(oldLines)+len(adjusted))
	out = append(out, fileLines[:start]...)
	out = append(out, adjusted...)
	out = append(out, fileLines[start+len(oldLines):]...)
	return strings.Join(out, "\n"), true, 1
}

func leadingWhitespace(s string) string {
	i := 0
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	return s[:i]
}

func normalizeNewlines(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

// intInput extracts a positive integer argument, tolerating float encodings.
func intInput(in map[string]any, key string) int {
	v, ok := in[key]
	if !ok || v == nil {
		return 0
	}
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		if n < 0 {
			return 0
		}
		return n
	case string:
		var parsed int
		if _, err := fmt.Sscanf(strings.TrimSpace(n), "%d", &parsed); err == nil && parsed > 0 {
			return parsed
		}
	}
	return 0
}

// Truncate cuts s to at most n bytes without splitting a UTF-8 rune.
func Truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := s[:n]
	for len(cut) > 0 {
		if r, size := utf8.DecodeLastRuneInString(cut); r != utf8.RuneError || size != 1 {
			break
		}
		cut = cut[:len(cut)-1]
	}
	return cut
}

func limit(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return Truncate(s, n) + "\n...(truncated)"
}

const maxSearchFileSize = 512 * 1024

// Todo list support (Mihani_Todo_Write tool): one self-contained task entry.
type Todo struct {
	Content string
	Status  string // pending | in_progress | done
}

var todoStatuses = map[string]bool{"pending": true, "in_progress": true, "done": true}

var todoGlyphs = map[string]string{
	"done":        "\u2713",
	"in_progress": "\u25d0",
	"pending":     "\u25cb",
}

// ParseTodoList normalizes the todos argument (JSON []any of maps).
func ParseTodoList(v any) ([]Todo, error) {
	var items []map[string]any
	switch raw := v.(type) {
	case []map[string]any:
		items = raw
	case []any:
		for _, item := range raw {
			if mm, ok := item.(map[string]any); ok {
				items = append(items, mm)
			}
		}
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("todos must be a non-empty array")
	}
	out := make([]Todo, 0, len(items))
	for i, item := range items {
		content := strings.TrimSpace(fmt.Sprint(item["content"]))
		if content == "" || content == "<nil>" {
			return nil, fmt.Errorf("todo %d is missing content", i+1)
		}
		status := strings.ToLower(strings.TrimSpace(fmt.Sprint(item["status"])))
		if !todoStatuses[status] {
			status = "pending"
		}
		out = append(out, Todo{Content: content, Status: status})
	}
	return out, nil
}

// FormatTodoList renders "done/total" plus one glyph line per task. Used as
// the tool result (model + session replay) and the UI card body.
func FormatTodoList(list []Todo) string {
	done := 0
	var b strings.Builder
	for _, item := range list {
		if item.Status == "done" {
			done++
		}
		glyph, ok := todoGlyphs[item.Status]
		if !ok {
			glyph = todoGlyphs["pending"]
		}
		fmt.Fprintf(&b, "%s %s\n", glyph, item.Content)
	}
	return fmt.Sprintf("%d/%d done\n%s", done, len(list), strings.TrimRight(b.String(), "\n"))
}

// TodoSummary is a one-line description for card headers and tool details.
func TodoSummary(list []Todo) string {
	done := 0
	for _, item := range list {
		if item.Status == "done" {
			done++
		}
	}
	return fmt.Sprintf("%d/%d done", done, len(list))
}

var skipDirs = map[string]bool{
	".git": true, "node_modules": true, "vendor": true,
	"dist": true, "build": true, ".mihani": true,
	"target": true, "__pycache__": true, ".venv": true, "venv": true,
}

// isBinary reports whether a byte slice looks like binary content.
func isBinary(b []byte) bool {
	if bytes.IndexByte(b[:min(8000, len(b))], 0) >= 0 {
		return true
	}
	return false
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// FileChange summarizes a file mutation for sidebar stats and /diff tracking.
type FileChange struct {
	Path    string
	Added   int
	Removed int
	Created bool
	Deleted bool
	Diff    string
}

// ComputeFileChange previews the before/after line counts and unified diff for
// a mutating file tool call. Call this BEFORE executing the tool.
func ComputeFileChange(rawName string, in map[string]any, root string) (FileChange, bool) {
	name := Normalize(rawName)
	if name != ToolWriteFile && name != ToolEditFile && name != ToolMultiEdit && name != ToolDeleteFile {
		return FileChange{}, false
	}
	rawPath := strings.TrimSpace(fmt.Sprint(in["path"]))
	if rawPath == "" || rawPath == "<nil>" {
		return FileChange{}, false
	}
	path := rawPath
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return FileChange{}, false
	}
	display := abs
	if rel, err := filepath.Rel(root, abs); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		display = filepath.ToSlash(rel)
	}
	oldBytes, readErr := os.ReadFile(abs)
	existed := readErr == nil
	before := string(oldBytes)
	after := before
	switch name {
	case ToolWriteFile:
		after = fmt.Sprint(in["content"])
	case ToolEditFile:
		oldStr, newStr := fmt.Sprint(in["old_str"]), fmt.Sprint(in["new_str"])
		if updated, count, err := applyReplacement(before, oldStr, newStr); err == nil && count == 1 {
			after = updated
		} else {
			return FileChange{}, false
		}
	case ToolMultiEdit:
		edits, err := parseEditList(in["edits"])
		if err != nil {
			return FileChange{}, false
		}
		updated, err := applyMultipleReplacements(before, edits)
		if err != nil {
			return FileChange{}, false
		}
		after = updated
	case ToolDeleteFile:
		after = ""
	}
	added, removed := DiffCounts(before, after)
	return FileChange{
		Path:    display,
		Added:   added,
		Removed: removed,
		Created: !existed && name == ToolWriteFile,
		Deleted: existed && name == ToolDeleteFile,
		Diff:    UnifiedDiff(display, before, after, 3, 0),
	}, true
}

func Preview(rawName string, in map[string]any, root string) string {
	name := Normalize(rawName)
	if name != ToolWriteFile && name != ToolEditFile && name != ToolMultiEdit && name != ToolDeleteFile {
		return ""
	}
	path := fmt.Sprint(in["path"])
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	old, _ := os.ReadFile(path)
	before := string(old)
	after := before
	switch name {
	case ToolWriteFile:
		after = fmt.Sprint(in["content"])
	case ToolEditFile:
		oldStr, newStr := fmt.Sprint(in["old_str"]), fmt.Sprint(in["new_str"])
		if updated, count, err := applyReplacement(before, oldStr, newStr); err == nil && count == 1 {
			after = updated
		}
	case ToolMultiEdit:
		if edits, err := parseEditList(in["edits"]); err == nil {
			if updated, err := applyMultipleReplacements(before, edits); err == nil {
				after = updated
			}
		}
	case ToolDeleteFile:
		after = ""
	}
	if before == after {
		return "no changes detected for " + path
	}
	return unifiedPreview(path, before, after)
}

// unifiedPreview renders a genuine unified diff with hunks and context lines.
func unifiedPreview(path, before, after string) string {
	return UnifiedDiff(path, before, after, 3, 60)
}

// runGlob lists files matching a glob pattern (with ** support) relative to
// the workspace root, skipping vendored/noise directories. Directories are
// listed too (suffixed "/") so the model can drill down.
func globMatch(pattern, path string) bool {
	return globMatchSegs(strings.Split(filepath.ToSlash(pattern), "/"), strings.Split(filepath.ToSlash(path), "/"))
}

func globMatchSegs(p, s []string) bool {
	if len(p) == 0 {
		return len(s) == 0
	}
	if p[0] == "**" {
		if globMatchSegs(p[1:], s) {
			return true
		}
		if len(s) > 0 {
			return globMatchSegs(p, s[1:])
		}
		return false
	}
	if len(s) == 0 {
		return false
	}
	if !segMatch(p[0], s[0]) {
		return false
	}
	return globMatchSegs(p[1:], s[1:])
}

func segMatch(pat, seg string) bool {
	if !strings.ContainsAny(pat, "*?") {
		return pat == seg
	}
	var re strings.Builder
	re.WriteString("^")
	for _, r := range pat {
		switch r {
		case '*':
			re.WriteString(".*")
		case '?':
			re.WriteString(".")
		default:
			re.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	re.WriteString("$")
	ok, _ := regexp.MatchString(re.String(), seg)
	return ok
}

func runGlob(root string, in map[string]any) string {
	pat := fmt.Sprint(in["pattern"])
	if pat == "" || pat == "<nil>" {
		return "ERROR: missing glob pattern"
	}
	base := "."
	if v := fmt.Sprint(in["path"]); v != "" && v != "<nil>" {
		base = v
	}
	p := base
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	var out []string
	filepath.Walk(abs, func(p string, i os.FileInfo, werr error) error {
		if werr != nil || i == nil {
			return nil
		}
		rel, err := filepath.Rel(abs, p)
		if err != nil || rel == "." {
			return nil
		}
		if i.IsDir() {
			if skipDirs[i.Name()] {
				return filepath.SkipDir
			}
			if globMatch(pat, rel) {
				out = append(out, rel+string(filepath.Separator))
			}
			return nil
		}
		if len(out) >= 500 {
			return filepath.SkipAll
		}
		if globMatch(pat, rel) {
			out = append(out, rel)
		}
		return nil
	})
	if len(out) == 0 {
		return "No files match " + pat
	}
	return limit(strings.Join(out, "\n"), 8000)
}

// runGrep searches files with a regular expression and returns the matches as
// path:line: text so the model can jump straight to the right spot. Skips
// vendored/build directories and binary files; caps the result set.
func runGrep(root string, in map[string]any) string {
	pat := fmt.Sprint(in["pattern"])
	if pat == "" || pat == "<nil>" {
		return "ERROR: missing grep pattern"
	}
	if ignoreCase, ok := in["ignore_case"].(bool); ok && ignoreCase {
		pat = "(?i)" + pat
	}
	re, err := regexp.Compile(pat)
	if err != nil {
		return "ERROR: invalid regular expression: " + err.Error()
	}
	target := "."
	if v := fmt.Sprint(in["path"]); v != "" && v != "<nil>" {
		target = v
	}
	p := target
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	const maxMatches = 200
	var out []string
	found := 0
	searchErr := filepath.Walk(abs, func(p string, i os.FileInfo, werr error) error {
		if werr != nil || i == nil {
			return nil
		}
		if i.IsDir() {
			if skipDirs[i.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if i.Size() > maxSearchFileSize {
			return nil
		}
		b, er := os.ReadFile(p)
		if er != nil || isBinary(b) {
			return nil
		}
		display := p
		if rel, err := filepath.Rel(root, p); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			display = rel
		}
		for n, line := range strings.Split(normalizeNewlines(string(b)), "\n") {
			if re.MatchString(line) {
				out = append(out, fmt.Sprintf("%s:%d: %s", display, n+1, strings.TrimSpace(line)))
				found++
				if found >= maxMatches {
					return filepath.SkipAll
				}
			}
		}
		return nil
	})
	if searchErr != nil {
		return "ERROR: " + searchErr.Error()
	}
	if len(out) == 0 {
		return "No matches for " + pat
	}
	if found >= maxMatches {
		out = append(out, fmt.Sprintf("… stopped at %d matches — narrow the pattern", maxMatches))
	}
	return limit(strings.Join(out, "\n"), 12000)
}

// runImageRead reports an image file's format, pixel dimensions, and size by
// decoding its header — enough to sanity-check screenshots and assets (or to
// pick the right tool next) without any viewer.
func runImageRead(r Runner, in map[string]any) string {
	raw := fmt.Sprint(in["path"])
	p, err := r.path(raw)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	f, err := os.Open(p)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	defer f.Close()
	cfg, format, err := image.DecodeConfig(f)
	if err != nil {
		return "ERROR: not a readable image (png, jpeg, gif): " + err.Error()
	}
	info, err := os.Stat(p)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	megapixels := float64(cfg.Width) * float64(cfg.Height) / 1_000_000
	return fmt.Sprintf("%s: %s %dx%d (%.2f MP, %d bytes)", filepath.Base(p), format, cfg.Width, cfg.Height, megapixels, info.Size())
}

// webSearch results: DuckDuckGo's HTML endpoint (no API key needed).
var (
	ddgTitleRe   = regexp.MustCompile(`<a[^>]+class="[^"]*result__a[^"]*"[^>]*href="([^"]*)"[^>]*>(.*?)</a>`)
	ddgSnippetRe = regexp.MustCompile(`<a[^>]+class="[^"]*result__snippet[^"]*"[^>]*>(.*?)</a>`)
)

func runWebSearch(ctx context.Context, in map[string]any) string {
	q := strings.TrimSpace(fmt.Sprint(in["query"]))
	if q == "" || q == "<nil>" {
		return "ERROR: missing search query"
	}
	fetchCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	url := "https://html.duckduckgo.com/html/?q=" + url.QueryEscape(q)
	req, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, url, nil)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0 Safari/537.36")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "ERROR: web search failed: " + err.Error()
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Sprintf("ERROR: search endpoint returned %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "ERROR: " + err.Error()
	}
	html := string(body)
	titles := ddgTitleRe.FindAllStringSubmatch(html, -1)
	snippets := ddgSnippetRe.FindAllStringSubmatch(html, -1)
	if len(titles) == 0 {
		return "No results for: " + q
	}
	var b strings.Builder
	for i, t := range titles {
		if i >= 8 {
			break
		}
		link := resolveDDGLink(t[1])
		fmt.Fprintf(&b, "%d. %s\n   %s", i+1, htmlToText(t[2]), link)
		if i < len(snippets) {
			fmt.Fprintf(&b, "\n   %s", strings.TrimSpace(htmlToText(snippets[i][1])))
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// resolveDDGLink unwraps DuckDuckGo redirect URLs (/l/?uddg=<url>) to the
// real target so the model gets fetchable links.
func resolveDDGLink(href string) string {
	if u, err := url.Parse(href); err == nil {
		if u.Path == "/l/" || strings.HasPrefix(u.Path, "/l/") {
			if real := u.Query().Get("uddg"); real != "" {
				return real
			}
		}
		if href != "" && !strings.HasPrefix(href, "http") {
			return "https://duckduckgo.com" + href
		}
	}
	return href
}

func runWebFetch(ctx context.Context, r Runner, in map[string]any) string {
	raw := strings.TrimSpace(fmt.Sprint(in["url"]))
	if raw == "" || raw == "<nil>" {
		return "ERROR: missing url"
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "ERROR: url must be an absolute http(s) URL: " + raw
	}
	fetchCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0 Safari/537.36")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "ERROR: fetch failed: " + err.Error()
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Sprintf("ERROR: server returned %s for %s", resp.Status, u.String())
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 20<<20))
	if err != nil {
		return "ERROR: " + err.Error()
	}
	if dest := fmt.Sprint(in["save_to"]); dest != "" && dest != "<nil>" {
		p, err := r.path(dest)
		if err != nil {
			return "ERROR: " + err.Error()
		}
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			return "ERROR: " + err.Error()
		}
		if err := os.WriteFile(p, body, 0644); err != nil {
			return "ERROR: " + err.Error()
		}
		return fmt.Sprintf("OK: saved %d bytes to %s (HTTP %s)", len(body), p, resp.Status)
	}
	ct := resp.Header.Get("Content-Type")
	if strings.Contains(ct, "html") {
		text := htmlToText(string(body))
		return limit(text, 40000)
	}
	if isBinary(body) {
		return fmt.Sprintf("Binary content (%s, %d bytes) — use save_to to download it to a file", ct, len(body))
	}
	return limit(string(body), 40000)
}

// htmlToText strips scripts/styles/tags and decodes common entities so web
// content is cheap for the model to read. Order matters: kill script/style
// blocks first, their markup would otherwise leak into the text.
func htmlToText(html string) string {
	for _, kill := range []string{"script", "style", "noscript"} {
		re := regexp.MustCompile("(?is)<" + kill + `[^>]*>.*?</` + kill + `>`)
		html = re.ReplaceAllString(html, " ")
	}
	var b strings.Builder
	for _, line := range strings.Split(html, "\n") {
		l := strings.TrimSpace(line)
		if strings.HasPrefix(l, "<!") {
			continue
		}
		l = tagRe.ReplaceAllString(l, " ")
		l = htmlUnescape.ReplaceAllStringFunc(l, func(s string) string {
			return xhtml.UnescapeString(s)
		})
		l = strings.Join(strings.Fields(l), " ")
		if l != "" {
			b.WriteString(l)
			b.WriteString("\n")
		}
	}
	return b.String()
}

var (
	tagRe        = regexp.MustCompile(`<[^>]+>`)
	htmlUnescape = regexp.MustCompile(`&(amp|lt|gt|quot|#39|nbsp|mdash|ndash);`)
)

const createdManifestName = "_created.json"

var snapshotSeq atomic.Uint64

func nextSnapshotStamp() string {
	seq := snapshotSeq.Add(1)
	return fmt.Sprintf("%s-%04d", time.Now().UTC().Format("20060102-150405.000"), seq%10000)
}

func snapshot(root, path string) error {
	stamp := nextSnapshotStamp()
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			// Track newly created files so /undo can cleanly remove them.
			return recordCreatedFile(root, stamp, path)
		}
		return err
	}
	if info.IsDir() {
		return filepath.Walk(path, func(p string, i os.FileInfo, e error) error {
			if e != nil || i.IsDir() {
				return e
			}
			return snapshotFileAt(root, stamp, p)
		})
	}
	return snapshotFileAt(root, stamp, path)
}

func recordCreatedFile(root, stamp, path string) error {
	dir := filepath.Join(root, ".mihani", "snapshots", stamp)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	data, err := json.Marshal([]string{path})
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, createdManifestName), data, 0600)
}

func snapshotFileAt(root, stamp, path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var dest string
	rel, relErr := filepath.Rel(root, path)
	if relErr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
		dest = filepath.Join(root, ".mihani", "snapshots", stamp, rel)
	} else {
		vol := filepath.VolumeName(path)
		if vol != "" {
			drive := strings.TrimSuffix(vol, ":")
			rest := strings.TrimPrefix(path[len(vol):], string(filepath.Separator))
			dest = filepath.Join(root, ".mihani", "snapshots", stamp, "_abs_drive", drive, rest)
		} else {
			rest := strings.TrimPrefix(filepath.ToSlash(path), "/")
			dest = filepath.Join(root, ".mihani", "snapshots", stamp, "_abs_root", filepath.FromSlash(rest))
		}
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
		return err
	}
	return os.WriteFile(dest, data, 0600)
}

// Undo restores files from the latest snapshot, removes files that were newly
// created in that snapshot, and pops the snapshot directory so repeated /undo
// calls walk cleanly backward through edit history.
func Undo(root string) (string, error) {
	base := filepath.Join(root, ".mihani", "snapshots")
	entries, err := os.ReadDir(base)
	if err != nil {
		if os.IsNotExist(err) {
			return "no snapshots found", nil
		}
		return "", err
	}
	if len(entries) == 0 {
		return "no snapshots found", nil
	}
	var latest os.DirEntry
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].IsDir() {
			latest = entries[i]
			break
		}
	}
	if latest == nil {
		return "no snapshots found", nil
	}
	var restored, removed int
	latestDir := filepath.Join(base, latest.Name())
	if manifestBytes, readErr := os.ReadFile(filepath.Join(latestDir, createdManifestName)); readErr == nil {
		var createdPaths []string
		if json.Unmarshal(manifestBytes, &createdPaths) == nil {
			for _, p := range createdPaths {
				if err := os.Remove(p); err == nil {
					removed++
				}
			}
		}
	}
	err = filepath.Walk(latestDir, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil || info.IsDir() {
			return walkErr
		}
		rel, relErr := filepath.Rel(latestDir, path)
		if relErr != nil {
			return relErr
		}
		if rel == createdManifestName {
			return nil
		}
		var dest string
		drivePrefix := "_abs_drive" + string(filepath.Separator)
		rootPrefix := "_abs_root" + string(filepath.Separator)
		if strings.HasPrefix(rel, drivePrefix) {
			trimmed := strings.TrimPrefix(rel, drivePrefix)
			parts := strings.SplitN(trimmed, string(filepath.Separator), 2)
			if len(parts) == 2 {
				dest = parts[0] + ":" + string(filepath.Separator) + parts[1]
			} else {
				dest = parts[0] + ":" + string(filepath.Separator)
			}
		} else if strings.HasPrefix(rel, rootPrefix) {
			trimmed := strings.TrimPrefix(rel, rootPrefix)
			dest = string(filepath.Separator) + filepath.FromSlash(trimmed)
		} else {
			dest = filepath.Join(root, rel)
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if writeErr := os.MkdirAll(filepath.Dir(dest), 0755); writeErr != nil {
			return writeErr
		}
		if writeErr := os.WriteFile(dest, data, 0644); writeErr != nil {
			return writeErr
		}
		restored++
		return nil
	})
	if err != nil {
		return "", err
	}
	_ = os.RemoveAll(latestDir)
	switch {
	case restored > 0 && removed > 0:
		return fmt.Sprintf("restored %d file(s) and removed %d created file(s) from %s", restored, removed, latest.Name()), nil
	case removed > 0:
		return fmt.Sprintf("removed %d created file(s) from %s", removed, latest.Name()), nil
	default:
		return fmt.Sprintf("restored %d file(s) from %s", restored, latest.Name()), nil
	}
}
