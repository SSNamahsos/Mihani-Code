package commands

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// CustomCommand is a user-defined prompt template discovered from
// .mihani/commands/<name>.md (or .agents/commands/<name>.md).
type CustomCommand struct {
	Name        string // without leading slash, e.g. "review"
	Description string
	Template    string
	Path        string
}

// Discover loads custom markdown slash commands from project and user
// directories (project takes precedence over user home, deduped by name).
func Discover(root string) []CustomCommand {
	dirs := []string{}
	if root != "" {
		dirs = append(dirs,
			filepath.Join(root, ".mihani", "commands"),
			filepath.Join(root, ".agents", "commands"),
		)
	}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs,
			filepath.Join(home, ".mihani", "commands"),
			filepath.Join(home, ".agents", "commands"),
		)
	}
	seen := map[string]bool{}
	var out []CustomCommand
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
				continue
			}
			base := strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))
			name := strings.ToLower(strings.TrimSpace(base))
			if name == "" || seen[name] {
				continue
			}
			full := filepath.Join(dir, e.Name())
			raw, err := os.ReadFile(full)
			if err != nil {
				continue
			}
			desc, body := parseTemplate(string(raw))
			if strings.TrimSpace(body) == "" {
				continue
			}
			if desc == "" {
				desc = "Custom command (" + e.Name() + ")"
			}
			seen[name] = true
			out = append(out, CustomCommand{
				Name:        name,
				Description: desc,
				Template:    strings.TrimSpace(body),
				Path:        full,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Expand renders the command template with user arguments. It replaces
// $ARGUMENTS and positional $1..$9 placeholders; if none appear in the
// template and args is non-empty, args is appended cleanly.
func (c CustomCommand) Expand(args string) string {
	args = strings.TrimSpace(args)
	tpl := c.Template
	used := false
	if strings.Contains(tpl, "$ARGUMENTS") {
		tpl = strings.ReplaceAll(tpl, "$ARGUMENTS", args)
		used = true
	}
	fields := strings.Fields(args)
	for i := 1; i <= 9; i++ {
		tok := "$" + string(rune('0'+i))
		if strings.Contains(tpl, tok) {
			val := ""
			if i-1 < len(fields) {
				val = fields[i-1]
			}
			tpl = strings.ReplaceAll(tpl, tok, val)
			used = true
		}
	}
	if !used && args != "" {
		tpl = tpl + "\n\n" + args
	}
	return strings.TrimSpace(tpl)
}

// parseTemplate extracts an optional YAML frontmatter description and the body.
func parseTemplate(raw string) (desc, body string) {
	norm := strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	i := 0
	for i < len(lines) && strings.TrimSpace(lines[i]) == "" {
		i++
	}
	if i < len(lines) && strings.TrimSpace(lines[i]) == "---" {
		end := -1
		for j := i + 1; j < len(lines); j++ {
			t := strings.TrimSpace(lines[j])
			if t == "---" {
				end = j
				break
			}
			if strings.HasPrefix(strings.ToLower(t), "description:") {
				v := strings.TrimSpace(t[len("description:"):])
				v = strings.Trim(v, `"'`)
				desc = v
			}
		}
		if end >= 0 {
			body = strings.Join(lines[end+1:], "\n")
			return desc, body
		}
	}
	body = norm
	for _, line := range lines {
		t := strings.TrimSpace(strings.TrimLeft(line, "#"))
		if t != "" {
			if len(t) > 72 {
				t = t[:69] + "..."
			}
			desc = t
			break
		}
	}
	return desc, body
}
