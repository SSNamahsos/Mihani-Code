package config

import "testing"

func TestPatternForCallAndAllowsTool(t *testing.T) {
	if got := PatternForCall("Mihani_Bash", map[string]any{"command": "go test ./..."}); got != "Mihani_Bash:go test" {
		t.Fatalf("PatternForCall = %q, want Mihani_Bash:go test", got)
	}
	if got := PatternForCall("Mihani_Edit_File", map[string]any{"path": "a.go"}); got != "Mihani_Edit_File" {
		t.Fatalf("PatternForCall = %q, want Mihani_Edit_File", got)
	}

	var cfg Config
	cfg.AddAllowPattern("Mihani_Bash:go test")
	cfg.AddAllowPattern("Mihani_Edit_File")
	cfg.AddAllowPattern("Mihani_Edit_File") // dedupe
	if len(cfg.AllowPatterns) != 2 {
		t.Fatalf("expected 2 unique patterns, got %v", cfg.AllowPatterns)
	}

	if !cfg.AllowsTool("Mihani_Bash", map[string]any{"command": "go test ./internal/ui"}) {
		t.Fatal("expected matching go test command to be allowed")
	}
	if cfg.AllowsTool("Mihani_Bash", map[string]any{"command": "go build ./..."}) {
		t.Fatal("unrelated go build command must not be allowed")
	}
	if cfg.AllowsTool("Mihani_Bash", map[string]any{"command": "go test ./... && whoami"}) {
		t.Fatal("chained shell command must not be auto-allowed by prefix rule")
	}
	if !cfg.AllowsTool("Mihani_Edit_File", nil) {
		t.Fatal("exact tool rule should allow Mihani_Edit_File")
	}
	if cfg.AllowsTool("Mihani_Delete_File", nil) {
		t.Fatal("unmatched tool must not be allowed")
	}
}
