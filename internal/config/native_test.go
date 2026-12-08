package config

import (
	"os"
	"path/filepath"
	"testing"
)

// The Mihani API answers OpenAI-style function calls, so the shipped provider
// must use native tools.
func TestMihaniUsesNativeToolsByDefault(t *testing.T) {
	p := defaults().Providers[BuiltinPrimary]
	if !p.UseNativeTools() {
		t.Fatal("the Mihani provider must use native function calling")
	}
	// Unknown endpoints default to native (nil).
	if NativeToolsDefault("https://unknown-provider.invalid/v1") != nil {
		t.Fatal("unknown endpoint should default to native tools")
	}
}

// Stored configs from older releases carry the old 8192 output budget. Load
// must upgrade it so long file writes stop being truncated mid tool-call.
func TestLoadUpgradesStaleTokenBudget(t *testing.T) {
	isolatedHome(t)
	stale := `{
	  "version": 2,
	  "current_provider": "mihani",
	  "current_model": "DeepSeek-V4-Pro",
	  "max_tokens": 8192,
	  "providers": {
	    "seekai-custom": {"label": "SeekAI", "type": "openai", "base_url": "https://seekai.cc/v1", "models": ["claude-opus-5"]}
	  }
	}`
	if err := os.MkdirAll(filepath.Dir(path()), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path(), []byte(stale), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxTokens != defaultMaxTokens {
		t.Fatalf("stale 8192 max_tokens should upgrade to %d, got %d", defaultMaxTokens, cfg.MaxTokens)
	}
	// The user's own seekai-hosted provider is preserved untouched.
	if _, ok := cfg.Providers["seekai-custom"]; !ok {
		t.Fatal("a user-added provider was dropped")
	}
}
