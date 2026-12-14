package lsp

import (
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// ServerSpec describes an external Language Server Protocol binary.
type ServerSpec struct {
	Language   string   // canonical language id (e.g. "go", "typescript", "python")
	Name       string   // human label (e.g. "gopls")
	Command    string   // executable name to find on PATH
	Args       []string // command-line flags to speak LSP over stdio
	Extensions []string // lowercase file extensions including dot
}

// ServerStatus reports whether a language present in the workspace has a
// language server installed on PATH (and whether it is currently running).
type ServerStatus struct {
	Language  string
	Server    string
	Installed bool
	Running   bool
	Files     int
}

// builtinServers lists standard language servers in preference order per language.
var builtinServers = []ServerSpec{
	{
		Language:   "go",
		Name:       "gopls",
		Command:    "gopls",
		Args:       []string{"serve"},
		Extensions: []string{".go"},
	},
	{
		Language:   "typescript",
		Name:       "typescript-language-server",
		Command:    "typescript-language-server",
		Args:       []string{"--stdio"},
		Extensions: []string{".ts", ".tsx", ".js", ".jsx", ".mts", ".cts", ".mjs", ".cjs"},
	},
	{
		Language:   "typescript",
		Name:       "vtsls",
		Command:    "vtsls",
		Args:       []string{"--stdio"},
		Extensions: []string{".ts", ".tsx", ".js", ".jsx", ".mts", ".cts", ".mjs", ".cjs"},
	},
	{
		Language:   "python",
		Name:       "basedpyright-langserver",
		Command:    "basedpyright-langserver",
		Args:       []string{"--stdio"},
		Extensions: []string{".py", ".pyi"},
	},
	{
		Language:   "python",
		Name:       "pyright-langserver",
		Command:    "pyright-langserver",
		Args:       []string{"--stdio"},
		Extensions: []string{".py", ".pyi"},
	},
	{
		Language:   "python",
		Name:       "pylsp",
		Command:    "pylsp",
		Args:       nil,
		Extensions: []string{".py", ".pyi"},
	},
	{
		Language:   "rust",
		Name:       "rust-analyzer",
		Command:    "rust-analyzer",
		Args:       nil,
		Extensions: []string{".rs"},
	},
	{
		Language:   "c",
		Name:       "clangd",
		Command:    "clangd",
		Args:       []string{"--background-index=false"},
		Extensions: []string{".c", ".h", ".cc", ".cpp", ".cxx", ".hpp", ".hh"},
	},
	{
		Language:   "dart",
		Name:       "dart language-server",
		Command:    "dart",
		Args:       []string{"language-server", "--protocol=lsp"},
		Extensions: []string{".dart"},
	},
	{
		Language:   "csharp",
		Name:       "csharp-ls",
		Command:    "csharp-ls",
		Args:       nil,
		Extensions: []string{".cs"},
	},
	{
		Language:   "php",
		Name:       "intelephense",
		Command:    "intelephense",
		Args:       []string{"--stdio"},
		Extensions: []string{".php"},
	},
}

// LanguageForFile returns the LSP languageId for a source file path, or "".
func LanguageForFile(path string) string {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".go":
		return "go"
	case ".ts", ".mts", ".cts":
		return "typescript"
	case ".tsx":
		return "typescriptreact"
	case ".js", ".mjs", ".cjs":
		return "javascript"
	case ".jsx":
		return "javascriptreact"
	case ".py", ".pyi":
		return "python"
	case ".rs":
		return "rust"
	case ".c", ".h":
		return "c"
	case ".cc", ".cpp", ".cxx", ".hpp", ".hh":
		return "cpp"
	case ".dart":
		return "dart"
	case ".cs":
		return "csharp"
	case ".php":
		return "php"
	default:
		return ""
	}
}

// ServerKeyForFile returns the canonical server language bucket for a file path.
func ServerKeyForFile(path string) string {
	ext := strings.ToLower(filepath.Ext(path))
	for _, spec := range builtinServers {
		for _, e := range spec.Extensions {
			if e == ext {
				return spec.Language
			}
		}
	}
	return ""
}

// ResolveServer finds the first installed ServerSpec matching file path.
func ResolveServer(path string) (ServerSpec, string, bool) {
	lang := ServerKeyForFile(path)
	if lang == "" {
		return ServerSpec{}, "", false
	}
	return ResolveServerForLanguage(lang)
}

// ResolveServerForLanguage finds the first installed ServerSpec for lang.
func ResolveServerForLanguage(lang string) (ServerSpec, string, bool) {
	for _, spec := range builtinServers {
		if spec.Language != lang {
			continue
		}
		if bin, err := exec.LookPath(spec.Command); err == nil && bin != "" {
			return spec, bin, true
		}
	}
	return ServerSpec{}, "", false
}

// RecommendedServerName returns the primary server name for a language (for
// actionable install hints when none is found on PATH).
func RecommendedServerName(lang string) string {
	for _, spec := range builtinServers {
		if spec.Language == lang {
			return spec.Name
		}
	}
	return ""
}

var detectSkipDirs = map[string]bool{
	".git": true, "node_modules": true, "vendor": true,
	"dist": true, "build": true, ".mihani": true,
	"target": true, "__pycache__": true, ".venv": true, "venv": true,
}

// DetectWorkspace inspects root for known source languages and checks which
// language servers are installed on PATH.
func DetectWorkspace(root string, active map[string]bool) []ServerStatus {
	counts := map[string]int{}
	scanned := 0
	if root != "" {
		_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
			if err != nil || info == nil {
				return nil
			}
			if info.IsDir() {
				if p != root && detectSkipDirs[info.Name()] {
					return filepath.SkipDir
				}
				return nil
			}
			scanned++
			if scanned > 2500 {
				return filepath.SkipAll
			}
			if lang := ServerKeyForFile(p); lang != "" {
				counts[lang]++
			}
			return nil
		})
	}
	out := make([]ServerStatus, 0, len(counts))
	for lang, n := range counts {
		st := ServerStatus{
			Language: lang,
			Files:    n,
			Running:  active != nil && active[lang],
		}
		if spec, _, ok := ResolveServerForLanguage(lang); ok {
			st.Server = spec.Name
			st.Installed = true
		} else {
			st.Server = RecommendedServerName(lang)
		}
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Files != out[j].Files {
			return out[i].Files > out[j].Files
		}
		return out[i].Language < out[j].Language
	})
	return out
}
