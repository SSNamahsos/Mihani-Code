package main

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/SSNamahsos/Mihani-Code/internal/config"
	"github.com/SSNamahsos/Mihani-Code/internal/session"
)

func isolatedHome(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
}

func testConfig() config.Config {
	return config.Config{
		CurrentProvider: "main",
		CurrentModel:    "default-model",
		Providers: map[string]config.Provider{
			"main": {Models: []string{"default-model", "fast-model", "ultra-model"}},
		},
	}
}

// Opening a terminal in a folder must start on the model last used there.
func TestFolderStartsOnItsLastModel(t *testing.T) {
	isolatedHome(t)
	dir := filepath.Join(t.TempDir(), "System32")
	session.RememberModel(dir, "main", "ultra-model")

	cfg := testConfig()
	if !applyWorkspaceModel(&cfg, dir) {
		t.Fatal("expected the folder's model to be applied")
	}
	if cfg.CurrentModel != "ultra-model" {
		t.Fatalf("model = %q, want ultra-model", cfg.CurrentModel)
	}

	// Another folder keeps the global default.
	other := testConfig()
	if applyWorkspaceModel(&other, filepath.Join(t.TempDir(), "elsewhere")) {
		t.Fatal("an unseen folder must not change the model")
	}
	if other.CurrentModel != "default-model" {
		t.Fatalf("model = %q, want default-model", other.CurrentModel)
	}
}

// A folder used before the memory file existed still recalls its model from
// its newest saved conversation.
func TestFolderModelFallsBackToSavedSession(t *testing.T) {
	isolatedHome(t)
	dir := filepath.Join(t.TempDir(), "proj")
	err := session.Save(session.Record{
		ID: "old-1", Workspace: dir, Provider: "main", Model: "fast-model",
		History: []map[string]any{{"role": "user", "content": "hi"}, {"role": "assistant", "content": "yo"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	if !applyWorkspaceModel(&cfg, dir) || cfg.CurrentModel != "fast-model" {
		t.Fatalf("fallback failed: model = %q", cfg.CurrentModel)
	}
}

// A remembered model that the provider no longer offers is ignored.
func TestRemovedModelIsNotApplied(t *testing.T) {
	isolatedHome(t)
	dir := filepath.Join(t.TempDir(), "proj")
	session.RememberModel(dir, "main", "retired-model")
	cfg := testConfig()
	if applyWorkspaceModel(&cfg, dir) || cfg.CurrentModel != "default-model" {
		t.Fatalf("retired model applied: %q", cfg.CurrentModel)
	}
}

// The launch banner and the CLI version must track the newest changelog entry,
// so a release cannot ship still announcing the previous one.
func TestVersionMatchesChangelog(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "CHANGELOG.md"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^## (v\d+\.\d+\.\d+)`).FindSubmatch(data)
	if m == nil {
		t.Fatal("no release heading in CHANGELOG.md")
	}
	if got := string(m[1]); got != version {
		t.Fatalf("version = %s but CHANGELOG.md top entry is %s", version, got)
	}
	if !strings.HasPrefix(version, "v") {
		t.Fatalf("version %q should start with v", version)
	}
}

func TestInstallCrashLogCreatesFile(t *testing.T) {
	isolatedHome(t)
	f := installCrashLog()
	if f == nil {
		t.Fatal("crash log was not set up")
	}
	t.Cleanup(func() {
		debug.SetCrashOutput(nil, debug.CrashOptions{}) // release the runtime's own handle
		f.Close()
	})
	p, _ := crashLogPath()
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("crash log file missing: %v", err)
	}
}
