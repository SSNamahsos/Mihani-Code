package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiscoverAndExpandCustomCommands(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".mihani", "commands")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	content := "---\ndescription: Review staged changes\n---\nReview the diff carefully focusing on $ARGUMENTS.\n"
	if err := os.WriteFile(filepath.Join(dir, "review.md"), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "test-pkg.md"), []byte("# Run package tests\nRun go test for $1 with verbose $2"), 0644); err != nil {
		t.Fatal(err)
	}

	found := Discover(root)
	var review, testPkg *CustomCommand
	for i := range found {
		switch found[i].Name {
		case "review":
			review = &found[i]
		case "test-pkg":
			testPkg = &found[i]
		}
	}
	if review == nil || review.Description != "Review staged changes" {
		t.Fatalf("review command missing or wrong desc: %+v", review)
	}
	if got := review.Expand("security and races"); !strings.Contains(got, "focusing on security and races") {
		t.Fatalf("unexpected expansion: %q", got)
	}
	if testPkg == nil {
		t.Fatal("test-pkg command missing")
	}
	if got := testPkg.Expand("./internal/ui -v"); !strings.Contains(got, "for ./internal/ui with verbose -v") {
		t.Fatalf("unexpected positional expansion: %q", got)
	}
}
