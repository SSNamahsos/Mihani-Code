package agents

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Profile defines a reusable subagent persona — either built-in or loaded
// from .mihani/agents/<name>.md (or ~/.mihani/agents/<name>.md).
type Profile struct {
	Name          string // lowercase identifier e.g. "explore", "reviewer", "coder"
	Description   string // short purpose shown in /agents and system prompt
	Mode          string // "read-only" (plan) | "build"
	Model         string // optional model override (empty = inherit parent model)
	MaxIterations int    // per-subagent tool loop cap
	Worktree      bool   // run inside an isolated Git worktree (recommended for build mode)
	Prompt        string // role instructions prepended to the subagent task
	Source        string // "built-in" or file path
}

// Builtins returns the default specialized subagent profiles.
func Builtins() []Profile {
	return []Profile{
		{
			Name:          "explore",
			Description:   "Fast read-only codebase researcher (traces call chains, finds exact files & line numbers)",
			Mode:          "read-only",
			MaxIterations: 15,
			Worktree:      false,
			Source:        "built-in",
			Prompt:        "You are a focused read-only codebase researcher. Use Mihani_Repo_Map, Mihani_LSP, Mihani_Grep, Mihani_Glob, and Mihani_Read_File to investigate thoroughly and return a concise, high-signal report with exact file paths, symbol names, and line numbers.",
		},
		{
			Name:          "reviewer",
			Description:   "Strict read-only code & diff reviewer (bugs, race conditions, security, edge cases)",
			Mode:          "read-only",
			MaxIterations: 15,
			Worktree:      false,
			Source:        "built-in",
			Prompt:        "You are a strict senior code reviewer. Audit the requested files or changes for real bugs, race conditions, security flaws, broken error handling, and missing tests. Cite exact file:line locations and concrete fixes; skip style nitpicks.",
		},
		{
			Name:          "architect",
			Description:   "Read-only system architect (analyzes boundaries and proposes minimal implementation plans)",
			Mode:          "read-only",
			MaxIterations: 15,
			Worktree:      false,
			Source:        "built-in",
			Prompt:        "You are a pragmatic software architect. Inspect existing packages, types, and conventions first, then return a concrete, minimal design and step-by-step implementation plan referencing exact files and functions.",
		},
		{
			Name:          "coder",
			Description:   "Isolated implementation worker running in its own Git worktree (edits files & runs tests safely)",
			Mode:          "build",
			MaxIterations: 25,
			Worktree:      true,
			Source:        "built-in",
			Prompt:        "You are an autonomous implementation worker operating in an isolated Git worktree. Inspect the relevant files first, make clean minimal edits with Mihani_Edit_File / Mihani_Multi_Edit / Mihani_Write_File, verify your changes with diagnostics or tests when possible, and return a clear summary of every file changed.",
		},
	}
}

// Discover loads all built-in subagent profiles overlaid with user-global
// (~/.mihani/agents/*.md) and project-local (.mihani/agents/*.md) definitions.
// Project definitions override user definitions, which override built-ins.
func Discover(root string) []Profile {
	byName := map[string]Profile{}
	for _, p := range Builtins() {
		byName[p.Name] = p
	}
	var dirs []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		dirs = append(dirs, filepath.Join(home, ".mihani", "agents"))
	}
	if root != "" {
		dirs = append(dirs, filepath.Join(root, ".mihani", "agents"))
	}
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
				continue
			}
			full := filepath.Join(dir, e.Name())
			data, err := os.ReadFile(full)
			if err != nil {
				continue
			}
			p := parseProfile(e.Name(), full, string(data))
			if p.Name != "" {
				byName[p.Name] = p
			}
		}
	}
	out := make([]Profile, 0, len(byName))
	for _, p := range byName {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		// Keep built-in defaults in a clean familiar order first, then custom alphabetically.
		bi, bj := out[i].Source == "built-in", out[j].Source == "built-in"
		if bi != bj {
			return bi
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// Lookup finds a profile by name (case-insensitive). Returns the default
// "explore" profile when name is empty.
func Lookup(root, name string) (Profile, bool) {
	want := strings.ToLower(strings.TrimSpace(name))
	if want == "" {
		want = "explore"
	}
	for _, p := range Discover(root) {
		if strings.ToLower(p.Name) == want {
			return p, true
		}
	}
	return Profile{}, false
}

func parseProfile(filename, fullPath, raw string) Profile {
	base := strings.TrimSuffix(filename, filepath.Ext(filename))
	p := Profile{
		Name:          strings.ToLower(strings.TrimSpace(base)),
		Mode:          "read-only",
		MaxIterations: 15,
		Source:        fullPath,
	}
	body := strings.ReplaceAll(raw, "\r\n", "\n")
	if strings.HasPrefix(body, "---\n") {
		if end := strings.Index(body[4:], "\n---"); end >= 0 {
			fm := body[4 : 4+end]
			body = strings.TrimLeft(body[4+end+4:], "\n")
			for _, line := range strings.Split(fm, "\n") {
				idx := strings.IndexByte(line, ':')
				if idx <= 0 {
					continue
				}
				k := strings.ToLower(strings.TrimSpace(line[:idx]))
				v := strings.Trim(strings.TrimSpace(line[idx+1:]), `"'`)
				switch k {
				case "name":
					if v != "" {
						p.Name = strings.ToLower(v)
					}
				case "description":
					p.Description = v
				case "mode":
					switch strings.ToLower(v) {
					case "build", "write", "edit":
						p.Mode = "build"
					default:
						p.Mode = "read-only"
					}
				case "model":
					p.Model = v
				case "max_iterations":
					if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 100 {
						p.MaxIterations = n
					}
				case "worktree":
					p.Worktree = strings.EqualFold(v, "true") || v == "1" || strings.EqualFold(v, "yes")
				}
			}
		}
	}
	p.Prompt = strings.TrimSpace(body)
	if p.Description == "" {
		p.Description = firstSentence(p.Prompt)
	}
	if p.Prompt == "" {
		p.Prompt = "You are a specialized subagent. Complete the assigned task accurately and return a concise findings report."
	}
	return p
}

func firstSentence(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 90 {
		return s[:87] + "..."
	}
	return s
}
