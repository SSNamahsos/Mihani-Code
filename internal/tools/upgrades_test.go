package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUnifiedDiffHasHunksAndDuplicateLines(t *testing.T) {
	before := "func a() {\n\treturn\n}\n\nfunc b() {\n\treturn\n}\n"
	after := "func a() {\n\treturn\n}\n\nfunc b() {\n\tprintln(\"hi\")\n\treturn\n}\n"
	diff := UnifiedDiff("demo.go", before, after, 2, 0)
	if !strings.Contains(diff, "@@ -") {
		t.Fatalf("expected unified hunk header, got:\n%s", diff)
	}
	if !strings.Contains(diff, "+ \tprintln(\"hi\")") {
		t.Fatalf("expected added line in diff, got:\n%s", diff)
	}
	added, removed := DiffCounts(before, after)
	if added != 1 || removed != 0 {
		t.Fatalf("expected +1/-0, got +%d/-%d", added, removed)
	}
}

func TestReadFileIncludesLineNumbers(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "sample.go"), []byte("package main\n\nfunc main() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	out := Runner{Root: root}.Run(context.Background(), ToolReadFile, map[string]any{"path": "sample.go"})
	if !strings.Contains(out, "   1| package main") || !strings.Contains(out, "   3| func main() {}") {
		t.Fatalf("expected line-numbered output, got:\n%s", out)
	}
}

func TestEditFileIndentationTolerantFallback(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "indent.go")
	src := "package main\n\nfunc greet() {\n\t\tmsg := \"hi\"\n\t\tprintln(msg)\n}\n"
	if err := os.WriteFile(path, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	// Model supplies spaces instead of two tabs, still unique in the file.
	got := Runner{Root: root}.Run(context.Background(), ToolEditFile, map[string]any{
		"path":    "indent.go",
		"old_str": "  msg := \"hi\"\n  println(msg)",
		"new_str": "  msg := \"hello\"\n  println(msg)",
	})
	if !strings.HasPrefix(got, "OK:") {
		t.Fatalf("expected whitespace-tolerant edit to succeed, got: %s", got)
	}
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), "\t\tmsg := \"hello\"") {
		t.Fatalf("expected target indentation to be preserved, got:\n%s", string(b))
	}
}

func TestMultiEditAtomicSuccessAndRollback(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "app.txt")
	if err := os.WriteFile(path, []byte("alpha\nbeta\ngamma\n"), 0644); err != nil {
		t.Fatal(err)
	}
	r := Runner{Root: root}

	// Failing second edit must leave the file completely untouched.
	res := r.Run(context.Background(), ToolMultiEdit, map[string]any{
		"path": "app.txt",
		"edits": []any{
			map[string]any{"old_str": "alpha", "new_str": "ALPHA"},
			map[string]any{"old_str": "missing", "new_str": "X"},
		},
	})
	if !strings.HasPrefix(res, "ERROR:") || !strings.Contains(res, "edit #2") {
		t.Fatalf("expected edit #2 failure, got: %s", res)
	}
	b, _ := os.ReadFile(path)
	if string(b) != "alpha\nbeta\ngamma\n" {
		t.Fatalf("file was mutated on failed multi-edit: %q", string(b))
	}

	// Valid multi-edit succeeds atomically.
	res = r.Run(context.Background(), ToolMultiEdit, map[string]any{
		"path": "app.txt",
		"edits": []any{
			map[string]any{"old_str": "alpha", "new_str": "ALPHA"},
			map[string]any{"old_str": "gamma", "new_str": "GAMMA"},
		},
	})
	if !strings.HasPrefix(res, "OK:") || !strings.Contains(res, "2 replacements") {
		t.Fatalf("expected multi-edit success, got: %s", res)
	}
	b, _ = os.ReadFile(path)
	if string(b) != "ALPHA\nbeta\nGAMMA\n" {
		t.Fatalf("unexpected content after multi-edit: %q", string(b))
	}
}

func TestMultiStepUndoRestoresAndRemovesCreatedFiles(t *testing.T) {
	root := t.TempDir()
	r := Runner{Root: root}

	// Step 1: create new file.
	if res := r.Run(context.Background(), ToolWriteFile, map[string]any{"path": "new.txt", "content": "v1"}); !strings.HasPrefix(res, "OK:") {
		t.Fatal(res)
	}
	// Step 2: edit file.
	if res := r.Run(context.Background(), ToolEditFile, map[string]any{"path": "new.txt", "old_str": "v1", "new_str": "v2"}); !strings.HasPrefix(res, "OK:") {
		t.Fatal(res)
	}

	// First undo restores v1.
	msg1, err := Undo(root)
	if err != nil || !strings.Contains(msg1, "restored") {
		t.Fatalf("first undo failed: %q %v", msg1, err)
	}
	b, _ := os.ReadFile(filepath.Join(root, "new.txt"))
	if string(b) != "v1" {
		t.Fatalf("expected v1 after first undo, got %q", string(b))
	}

	// Second undo removes the newly created file.
	msg2, err := Undo(root)
	if err != nil || !strings.Contains(msg2, "removed 1 created file") {
		t.Fatalf("second undo should remove created file: %q %v", msg2, err)
	}
	if _, err := os.Stat(filepath.Join(root, "new.txt")); !os.IsNotExist(err) {
		t.Fatal("created file still exists after second undo")
	}

	// Third undo reports empty.
	msg3, err := Undo(root)
	if err != nil || !strings.Contains(msg3, "no snapshots") {
		t.Fatalf("expected no snapshots, got %q %v", msg3, err)
	}
}

func TestDiagnosticsCatchesGoAndJSONSyntaxErrors(t *testing.T) {
	root := t.TempDir()
	r := Runner{Root: root}

	badGo := r.Run(context.Background(), ToolWriteFile, map[string]any{
		"path":    "broken.go",
		"content": "package main\nfunc broken( {\n",
	})
	if !strings.HasPrefix(badGo, "OK:") || !strings.Contains(badGo, "[diagnostics]") {
		t.Fatalf("expected Go syntax diagnostics, got: %s", badGo)
	}

	goodGo := r.Run(context.Background(), ToolWriteFile, map[string]any{
		"path":    "good.go",
		"content": "package main\nfunc ok() {}\n",
	})
	if strings.Contains(goodGo, "[diagnostics]") {
		t.Fatalf("clean Go file should have no diagnostics, got: %s", goodGo)
	}

	badJSON := r.Run(context.Background(), ToolWriteFile, map[string]any{
		"path":    "bad.json",
		"content": "{\"a\": 1,}",
	})
	if !strings.Contains(badJSON, "[diagnostics]") {
		t.Fatalf("expected JSON syntax diagnostics, got: %s", badJSON)
	}
}
