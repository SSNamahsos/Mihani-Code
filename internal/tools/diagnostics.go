package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"go/parser"
	"go/scanner"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// CheckDiagnostics runs fast, read-only syntax diagnostics on an edited file
// and returns a concise report only when errors are detected. It never mutates
// the workspace and never blocks longer than a short timeout.
func CheckDiagnostics(ctx context.Context, path string) string {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".go":
		return checkGoSyntax(path)
	case ".json":
		return checkJSONSyntax(path)
	case ".py":
		return checkPythonSyntax(ctx, path)
	case ".js", ".mjs", ".cjs":
		return checkNodeSyntax(ctx, path)
	default:
		return ""
	}
}

func checkGoSyntax(path string) string {
	fset := token.NewFileSet()
	_, err := parser.ParseFile(fset, path, nil, parser.AllErrors)
	if err == nil {
		return ""
	}
	if list, ok := err.(scanner.ErrorList); ok {
		var b strings.Builder
		limit := len(list)
		if limit > 8 {
			limit = 8
		}
		for i := 0; i < limit; i++ {
			e := list[i]
			fmt.Fprintf(&b, "%s:%d:%d: %s\n", filepath.Base(path), e.Pos.Line, e.Pos.Column, e.Msg)
		}
		if len(list) > limit {
			fmt.Fprintf(&b, "… and %d more syntax error(s)\n", len(list)-limit)
		}
		return strings.TrimRight(b.String(), "\n")
	}
	return err.Error()
}

func checkJSONSyntax(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	// Strip UTF-8 BOM if present.
	if len(data) >= 3 && data[0] == 0xEF && data[1] == 0xBB && data[2] == 0xBF {
		data = data[3:]
	}
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		if syn, ok := err.(*json.SyntaxError); ok {
			line, col := byteOffsetToLineCol(data, syn.Offset)
			return fmt.Sprintf("%s:%d:%d: %s", filepath.Base(path), line, col, syn.Error())
		}
		return fmt.Sprintf("%s: %s", filepath.Base(path), err.Error())
	}
	return ""
}

func byteOffsetToLineCol(data []byte, offset int64) (int, int) {
	line, col := 1, 1
	for i := int64(0); i < offset && int(i) < len(data); i++ {
		if data[i] == '\n' {
			line++
			col = 1
		} else {
			col++
		}
	}
	return line, col
}

func checkPythonSyntax(parent context.Context, path string) string {
	python, err := exec.LookPath("python3")
	if err != nil {
		python, err = exec.LookPath("python")
		if err != nil {
			return ""
		}
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, "-c",
		"import ast, sys; ast.parse(open(sys.argv[1], encoding='utf-8').read(), filename=sys.argv[1])",
		path)
	out, err := cmd.CombinedOutput()
	if err == nil || ctx.Err() != nil {
		return ""
	}
	return limit(strings.TrimSpace(string(out)), 1000)
}

func checkNodeSyntax(parent context.Context, path string) string {
	node, err := exec.LookPath("node")
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "--check", path)
	out, err := cmd.CombinedOutput()
	if err == nil || ctx.Err() != nil {
		return ""
	}
	return limit(strings.TrimSpace(string(out)), 1000)
}

func formatDiagnostics(diag string) string {
	if strings.TrimSpace(diag) == "" {
		return ""
	}
	return "\n[diagnostics]\n" + diag
}
