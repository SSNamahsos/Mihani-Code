package agents

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDiscoverBuiltinsAndCustomProjectOverride(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	root := t.TempDir()
	agentDir := filepath.Join(root, ".mihani", "agents")
	if err := os.MkdirAll(agentDir, 0755); err != nil {
		t.Fatal(err)
	}
	custom := `---
name: security
description: Dedicated AppSec auditor
mode: read-only
model: Mihani/Claude-4
max_iterations: 22
worktree: false
---
Audit authentication, injection vectors, and secrets handling.
`
	if err := os.WriteFile(filepath.Join(agentDir, "security.md"), []byte(custom), 0644); err != nil {
		t.Fatal(err)
	}

	all := Discover(root)
	if len(all) < 5 {
		t.Fatalf("expected 4 builtins + 1 custom, got %d", len(all))
	}
	p, ok := Lookup(root, "security")
	if !ok {
		t.Fatal("custom security profile not found")
	}
	if p.Model != "Mihani/Claude-4" || p.MaxIterations != 22 || p.Mode != "read-only" {
		t.Fatalf("unexpected custom profile: %+v", p)
	}

	coder, ok := Lookup(root, "coder")
	if !ok || !coder.Worktree || coder.Mode != "build" {
		t.Fatalf("built-in coder profile unexpected: %+v", coder)
	}
}
