package repomap

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Options tunes Repo Map generation.
type Options struct {
	SubPath      string // optional subdirectory relative to root
	Query        string // optional keyword/symbol to boost matching files
	MaxChars     int    // output budget in characters (default 10_000 ≈ 2,500 tokens)
	IncludeTests bool   // include *_test.go / *.test.ts / *.spec.ts / test_*.py
	MaxFiles     int    // safety cap on walked source files (default 1500)
}

// FileEntry holds the extracted symbols for one source file.
type FileEntry struct {
	RelPath  string
	Language string
	Symbols  []SymbolLine
	Exports  []string // identifier names for cross-file reference scoring
	Score    int
}

// SymbolLine is one concise signature line inside a file's repo-map block.
type SymbolLine struct {
	Line      int
	Signature string
	Indent    int
}

var skipDirs = map[string]bool{
	".git": true, "node_modules": true, "vendor": true,
	"dist": true, "build": true, ".mihani": true,
	"target": true, "__pycache__": true, ".venv": true, "venv": true,
	".next": true, ".nuxt": true, ".idea": true, ".vscode": true,
	"bin": true, "obj": true, "coverage": true,
}

const maxSourceFileBytes = 256 * 1024

// Build scans root (or opts.SubPath inside root), extracts AST/signature
// symbols across supported languages, ranks files by cross-file importance and
// query relevance, and formats a compact Repo Map within opts.MaxChars.
func Build(root string, opts Options) string {
	if opts.MaxChars <= 0 {
		opts.MaxChars = 10_000
	}
	if opts.MaxChars < 800 {
		opts.MaxChars = 800
	}
	if opts.MaxFiles <= 0 {
		opts.MaxFiles = 1500
	}

	scanRoot := root
	if sub := strings.TrimSpace(opts.SubPath); sub != "" {
		if filepath.IsAbs(sub) {
			scanRoot = filepath.Clean(sub)
		} else {
			scanRoot = filepath.Join(root, sub)
		}
	}

	var entries []*FileEntry
	fileContents := map[string]string{}

	_ = filepath.Walk(scanRoot, func(p string, info os.FileInfo, err error) error {
		if err != nil || info == nil {
			return nil
		}
		if info.IsDir() {
			if p != scanRoot && skipDirs[info.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if info.Size() == 0 || info.Size() > maxSourceFileBytes {
			return nil
		}
		lang := languageForExt(filepath.Ext(p))
		if lang == "" {
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			rel = p
		}
		rel = filepath.ToSlash(rel)
		if !opts.IncludeTests && isTestFile(rel) {
			return nil
		}
		data, rerr := os.ReadFile(p)
		if rerr != nil {
			return nil
		}
		entry := extractFile(rel, lang, data)
		if len(entry.Symbols) == 0 {
			return nil
		}
		entries = append(entries, entry)
		// Keep a capped body slice for fast cross-file reference scoring.
		if len(entries) <= 400 {
			fileContents[rel] = string(data)
		}
		if len(entries) >= opts.MaxFiles {
			return filepath.SkipAll
		}
		return nil
	})

	if len(entries) == 0 {
		return ""
	}

	rankEntries(entries, fileContents, opts.Query)

	var b strings.Builder
	shownFiles := 0
	totalFiles := len(entries)

	for _, e := range entries {
		block := renderEntry(e)
		if block == "" {
			continue
		}
		if b.Len()+len(block) > opts.MaxChars-160 {
			if shownFiles == 0 {
				// Always emit at least the top file truncated to budget.
				b.WriteString(block[:minInt(len(block), opts.MaxChars-160)])
				b.WriteString("\n")
				shownFiles++
			}
			break
		}
		b.WriteString(block)
		shownFiles++
	}

	estTokens := b.Len() / 4
	if estTokens < 1 && b.Len() > 0 {
		estTokens = 1
	}
	if shownFiles < totalFiles {
		fmt.Fprintf(&b, "\n[repo map: %d/%d files shown (~%d tokens) — pass path=\"<dir>\" or query=\"<symbol>\" to zoom in]",
			shownFiles, totalFiles, estTokens)
	} else {
		fmt.Fprintf(&b, "\n[repo map: %d files indexed (~%d tokens)]", totalFiles, estTokens)
	}
	return strings.TrimSpace(b.String())
}

func renderEntry(e *FileEntry) string {
	var b strings.Builder
	b.WriteString(e.RelPath)
	b.WriteByte('\n')
	limit := len(e.Symbols)
	if limit > 30 {
		limit = 30
	}
	for i := 0; i < limit; i++ {
		s := e.Symbols[i]
		pad := strings.Repeat("  ", s.Indent+1)
		fmt.Fprintf(&b, "%sL%d: %s\n", pad, s.Line, s.Signature)
	}
	if len(e.Symbols) > limit {
		fmt.Fprintf(&b, "  … +%d more symbols\n", len(e.Symbols)-limit)
	}
	return b.String()
}

func rankEntries(entries []*FileEntry, contents map[string]string, query string) {
	// Build global identifier frequency across files to measure architectural centrality.
	refCounts := map[string]int{}
	if len(contents) > 1 {
		wordRe := regexp.MustCompile(`\b[A-Za-z_][A-Za-z0-9_]{3,}\b`)
		for _, body := range contents {
			seen := map[string]bool{}
			for _, w := range wordRe.FindAllString(body, -1) {
				if !seen[w] {
					seen[w] = true
					refCounts[w]++
				}
			}
		}
	}

	qTokens := strings.Fields(strings.ToLower(strings.TrimSpace(query)))

	for _, e := range entries {
		score := 0
		base := strings.ToLower(filepath.Base(e.RelPath))
		depth := strings.Count(e.RelPath, "/")

		// Shallow architectural files & entrypoints rank higher.
		if depth == 0 {
			score += 25
		} else if depth == 1 {
			score += 15
		} else if depth == 2 {
			score += 8
		}
		switch base {
		case "main.go", "index.ts", "index.js", "app.ts", "app.tsx", "app.py", "main.py", "lib.rs", "main.rs", "main.dart":
			score += 40
		}

		// Cross-file reference centrality: exported symbols used in many files.
		for _, name := range e.Exports {
			if c := refCounts[name]; c > 1 {
				boost := (c - 1) * 4
				if boost > 24 {
					boost = 24
				}
				score += boost
			}
		}

		// Mild boost for symbol density (capped so giant generated files don't dominate).
		symBonus := len(e.Symbols)
		if symBonus > 15 {
			symBonus = 15
		}
		score += symBonus

		// Explicit query/keyword boost.
		if len(qTokens) > 0 {
			lowerPath := strings.ToLower(e.RelPath)
			var lowerSyms strings.Builder
			for _, s := range e.Symbols {
				lowerSyms.WriteString(strings.ToLower(s.Signature))
				lowerSyms.WriteByte(' ')
			}
			symText := lowerSyms.String()
			for _, qt := range qTokens {
				if strings.Contains(lowerPath, qt) {
					score += 120
				}
				if strings.Contains(symText, qt) {
					score += 80
				}
			}
		}
		e.Score = score
	}

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Score != entries[j].Score {
			return entries[i].Score > entries[j].Score
		}
		return entries[i].RelPath < entries[j].RelPath
	})
}

func languageForExt(ext string) string {
	switch strings.ToLower(ext) {
	case ".go":
		return "go"
	case ".ts", ".tsx", ".mts", ".cts":
		return "ts"
	case ".js", ".jsx", ".mjs", ".cjs":
		return "js"
	case ".py":
		return "py"
	case ".rs":
		return "rs"
	case ".dart":
		return "dart"
	case ".java", ".kt", ".cs":
		return "jvm"
	case ".c", ".h", ".cpp", ".hpp", ".cc", ".cxx":
		return "cpp"
	case ".php":
		return "php"
	case ".rb":
		return "rb"
	default:
		return ""
	}
}

func isTestFile(rel string) bool {
	lower := strings.ToLower(rel)
	base := filepath.Base(lower)
	if strings.HasSuffix(base, "_test.go") ||
		strings.HasSuffix(base, "_test.py") ||
		strings.HasPrefix(base, "test_") ||
		strings.HasSuffix(base, "_test.dart") ||
		strings.Contains(base, ".test.") ||
		strings.Contains(base, ".spec.") {
		return true
	}
	return strings.Contains("/"+lower+"/", "/__tests__/") || strings.Contains("/"+lower+"/", "/testdata/")
}

func extractFile(rel, lang string, data []byte) *FileEntry {
	switch lang {
	case "go":
		return extractGoAST(rel, data)
	case "py":
		return extractPython(rel, data)
	case "ts", "js":
		return extractTSJS(rel, data)
	case "rs":
		return extractRust(rel, data)
	default:
		return extractGeneric(rel, lang, data)
	}
}

// extractGoAST uses Go's standard library parser for exact AST symbol extraction.
func extractGoAST(rel string, data []byte) *FileEntry {
	entry := &FileEntry{RelPath: rel, Language: "go"}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, rel, data, 0)
	if err != nil && file == nil {
		return entry
	}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			if d.Tok != token.TYPE {
				continue
			}
			for _, spec := range d.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok || ts.Name == nil {
					continue
				}
				line := fset.Position(ts.Pos()).Line
				sig := "type " + ts.Name.Name
				switch t := ts.Type.(type) {
				case *ast.StructType:
					sig += " struct"
					if t.Fields != nil && len(t.Fields.List) > 0 {
						sig += fmt.Sprintf(" { %d fields }", len(t.Fields.List))
					}
				case *ast.InterfaceType:
					sig += " interface"
					if t.Methods != nil && len(t.Methods.List) > 0 {
						sig += fmt.Sprintf(" { %d methods }", len(t.Methods.List))
					}
				default:
					sig += " " + renderGoExpr(fset, ts.Type)
				}
				entry.Symbols = append(entry.Symbols, SymbolLine{Line: line, Signature: clipSig(sig, 110)})
				if ts.Name.IsExported() {
					entry.Exports = append(entry.Exports, ts.Name.Name)
				}
			}
		case *ast.FuncDecl:
			if d.Name == nil {
				continue
			}
			line := fset.Position(d.Pos()).Line
			sig := formatGoFunc(fset, d)
			entry.Symbols = append(entry.Symbols, SymbolLine{Line: line, Signature: clipSig(sig, 110)})
			if d.Name.IsExported() {
				entry.Exports = append(entry.Exports, d.Name.Name)
			}
		}
	}
	return entry
}

func formatGoFunc(fset *token.FileSet, d *ast.FuncDecl) string {
	var b strings.Builder
	b.WriteString("func ")
	if d.Recv != nil && len(d.Recv.List) > 0 {
		b.WriteByte('(')
		b.WriteString(renderGoExpr(fset, d.Recv.List[0].Type))
		b.WriteString(") ")
	}
	b.WriteString(d.Name.Name)
	b.WriteString(renderGoFuncType(fset, d.Type))
	return b.String()
}

func renderGoFuncType(fset *token.FileSet, ft *ast.FuncType) string {
	if ft == nil {
		return "()"
	}
	var buf bytes.Buffer
	_ = printer.Fprint(&buf, fset, ft)
	s := strings.TrimPrefix(buf.String(), "func")
	return collapseSpaces(s)
}

func renderGoExpr(fset *token.FileSet, expr ast.Expr) string {
	if expr == nil {
		return ""
	}
	var buf bytes.Buffer
	_ = printer.Fprint(&buf, fset, expr)
	return collapseSpaces(buf.String())
}

var (
	pyClassRe = regexp.MustCompile(`^(\s*)class\s+([A-Za-z_]\w*[^:]*)`)
	pyDefRe   = regexp.MustCompile(`^(\s*)(async\s+def|def)\s+([A-Za-z_]\w*\s*\([^)]*\)(?:\s*->\s*[^:]+)?)`)
)

func extractPython(rel string, data []byte) *FileEntry {
	entry := &FileEntry{RelPath: rel, Language: "py"}
	for idx, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimRight(raw, "\r")
		if m := pyClassRe.FindStringSubmatch(line); len(m) > 2 {
			indent := len(m[1]) / 4
			sig := "class " + strings.TrimSpace(m[2])
			entry.Symbols = append(entry.Symbols, SymbolLine{Line: idx + 1, Signature: clipSig(sig, 110), Indent: minInt(indent, 2)})
			if name := leadingIdent(m[2]); name != "" && !strings.HasPrefix(name, "_") {
				entry.Exports = append(entry.Exports, name)
			}
			continue
		}
		if m := pyDefRe.FindStringSubmatch(line); len(m) > 3 {
			indent := len(m[1]) / 4
			sig := m[2] + " " + strings.TrimSpace(m[3])
			entry.Symbols = append(entry.Symbols, SymbolLine{Line: idx + 1, Signature: clipSig(sig, 110), Indent: minInt(indent, 2)})
			if name := leadingIdent(m[3]); name != "" && !strings.HasPrefix(name, "_") {
				entry.Exports = append(entry.Exports, name)
			}
		}
	}
	return entry
}

var (
	tsDeclRe  = regexp.MustCompile(`^\s*(export\s+(?:default\s+)?)?(?:abstract\s+)?(class|interface|type|enum|async\s+function|function)\s+([A-Za-z_$][\w$]*)([^\r\n{]*)`)
	tsArrowRe = regexp.MustCompile(`^\s*export\s+(const|let|var)\s+([A-Za-z_$][\w$]*)\s*(?::[^=]+)?=\s*(?:async\s*)?(?:\([^)]*\)|[A-Za-z_$][\w$]*)\s*=>`)
)

func extractTSJS(rel string, data []byte) *FileEntry {
	entry := &FileEntry{RelPath: rel, Language: "ts"}
	for idx, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimRight(raw, "\r")
		if m := tsDeclRe.FindStringSubmatch(line); len(m) > 4 {
			prefix := strings.TrimSpace(m[1])
			kind := collapseSpaces(m[2])
			name := m[3]
			tail := strings.TrimSpace(strings.TrimRight(m[4], "{=;"))
			sig := strings.TrimSpace(prefix + " " + kind + " " + name + tail)
			entry.Symbols = append(entry.Symbols, SymbolLine{Line: idx + 1, Signature: clipSig(sig, 110)})
			if prefix != "" {
				entry.Exports = append(entry.Exports, name)
			}
			continue
		}
		if m := tsArrowRe.FindStringSubmatch(line); len(m) > 2 {
			sig := "export " + m[1] + " " + m[2] + " = (...) =>"
			entry.Symbols = append(entry.Symbols, SymbolLine{Line: idx + 1, Signature: clipSig(sig, 110)})
			entry.Exports = append(entry.Exports, m[2])
		}
	}
	return entry
}

var (
	rsDeclRe = regexp.MustCompile(`^\s*(pub(?:\([^)]*\))?\s+)?(?:async\s+)?(fn|struct|enum|trait|type|mod)\s+([A-Za-z_]\w*)([^\r\n{;]*)`)
	rsImplRe = regexp.MustCompile(`^\s*impl(?:<[^>]+>)?\s+([A-Za-z_][\w:<>,\s]+?)\s*\{`)
)

func extractRust(rel string, data []byte) *FileEntry {
	entry := &FileEntry{RelPath: rel, Language: "rs"}
	for idx, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimRight(raw, "\r")
		if m := rsDeclRe.FindStringSubmatch(line); len(m) > 4 {
			vis := strings.TrimSpace(m[1])
			sig := strings.TrimSpace(vis + " " + m[2] + " " + m[3] + strings.TrimSpace(m[4]))
			indent := 0
			if strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "\t") {
				indent = 1
			}
			entry.Symbols = append(entry.Symbols, SymbolLine{Line: idx + 1, Signature: clipSig(sig, 110), Indent: indent})
			if vis != "" {
				entry.Exports = append(entry.Exports, m[3])
			}
			continue
		}
		if m := rsImplRe.FindStringSubmatch(line); len(m) > 1 {
			sig := "impl " + collapseSpaces(m[1])
			entry.Symbols = append(entry.Symbols, SymbolLine{Line: idx + 1, Signature: clipSig(sig, 110)})
		}
	}
	return entry
}

var (
	genericClassRe = regexp.MustCompile(`^\s*(?:(?:public|private|protected|internal|abstract|final|sealed|static|export)\s+)*(class|interface|struct|enum|mixin|extension|module|trait)\s+([A-Za-z_]\w*)`)
	genericFuncRe  = regexp.MustCompile(`^\s*(?:(?:public|private|protected|internal|static|async|virtual|override|inline|extern|def|function|func)\s+)+([A-Za-z_][\w<>?,\s]*\s+)?([A-Za-z_]\w*)\s*\([^)]*\)`)
)

func extractGeneric(rel, lang string, data []byte) *FileEntry {
	entry := &FileEntry{RelPath: rel, Language: lang}
	for idx, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimRight(raw, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "/*") {
			continue
		}
		if m := genericClassRe.FindStringSubmatch(line); len(m) > 2 {
			sig := strings.TrimRight(trimmed, "{")
			entry.Symbols = append(entry.Symbols, SymbolLine{Line: idx + 1, Signature: clipSig(sig, 110)})
			entry.Exports = append(entry.Exports, m[2])
			continue
		}
		if m := genericFuncRe.FindStringSubmatch(line); len(m) > 2 {
			name := m[2]
			switch name {
			case "if", "for", "while", "switch", "catch", "return", "sizeof":
				continue
			}
			indent := 0
			if strings.HasPrefix(line, "  ") || strings.HasPrefix(line, "\t") {
				indent = 1
			}
			sig := strings.TrimRight(trimmed, "{;")
			entry.Symbols = append(entry.Symbols, SymbolLine{Line: idx + 1, Signature: clipSig(sig, 110), Indent: indent})
			entry.Exports = append(entry.Exports, name)
		}
	}
	return entry
}

func leadingIdent(s string) string {
	s = strings.TrimSpace(s)
	end := 0
	for end < len(s) {
		c := s[end]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' {
			end++
		} else {
			break
		}
	}
	return s[:end]
}

func collapseSpaces(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func clipSig(s string, maxLen int) string {
	s = collapseSpaces(s)
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen-1] + "…"
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
