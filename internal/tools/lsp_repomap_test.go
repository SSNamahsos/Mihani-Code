package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRepoMapAndLSPTools(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "calc.go"), []byte("package calc\n\nfunc Add(a, b int) int { return a + b }\n"), 0644); err != nil {
		t.Fatal(err)
	}

	r := Runner{Root: root}

	// Normalization resolves short aliases.
	if Normalize("lsp") != ToolLSP || Normalize("repomap") != ToolRepoMap || Normalize("repo_map") != ToolRepoMap {
		t.Fatalf("Normalize aliases broken: %q / %q", Normalize("lsp"), Normalize("repomap"))
	}

	// Mihani_Repo_Map returns AST signature + line number.
	rm := r.Run(context.Background(), ToolRepoMap, map[string]any{})
	if !strings.Contains(rm, "calc.go") || !strings.Contains(rm, "func Add(a, b int) int") {
		t.Fatalf("unexpected Mihani_Repo_Map output:\n%s", rm)
	}

	// Mihani_LSP status reports detected Go language without crashing.
	st := r.Run(context.Background(), ToolLSP, map[string]any{"action": "status"})
	if !strings.Contains(st, "go") || !strings.Contains(st, "gopls") {
		t.Fatalf("unexpected Mihani_LSP status:\n%s", st)
	}

	// Invalid action returns clear error.
	bad := r.Run(context.Background(), ToolLSP, map[string]any{"action": "bogus"})
	if !strings.HasPrefix(bad, "ERROR:") {
		t.Fatalf("expected error for unknown action, got %q", bad)
	}
}
