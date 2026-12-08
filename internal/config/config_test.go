package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func isolatedHome(t *testing.T) {
	t.Helper()
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("HOME", t.TempDir())
}

// Hard requirement: no embedded credential is written to disk. Only the user's
// own key is persisted (as personal_key), and no api_key field may appear.
func TestSaveNeverPersistsEmbeddedAPIKeys(t *testing.T) {
	isolatedHome(t)
	cfg := defaults()
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path())
	if err != nil {
		t.Fatal(err)
	}
	content := string(raw)
	if strings.Contains(content, "api_key") {
		t.Fatal("api_key field present in config.json")
	}
	if strings.Contains(content, "sk-") {
		t.Fatal("a key leaked into config.json for a signed-out install")
	}
}

// There is exactly one shipped provider and it is the real Mihani API.
func TestSingleBuiltinIsMihaniAPI(t *testing.T) {
	cfg := defaults()
	p, ok := cfg.Providers[BuiltinPrimary]
	if !ok {
		t.Fatalf("missing built-in provider %s", BuiltinPrimary)
	}
	if p.Label != "Mihani API" {
		t.Fatalf("built-in label = %q, want Mihani API", p.Label)
	}
	if p.BaseURL != APIBaseURL {
		t.Fatalf("built-in base URL = %q, want %q", p.BaseURL, APIBaseURL)
	}
	if _, stale := cfg.Providers[BuiltinSecondary]; stale {
		t.Fatal("the removed mihani-pro provider must not be installed")
	}
	if len(cfg.Providers) != 1 {
		t.Fatalf("expected exactly one shipped provider, got %d", len(cfg.Providers))
	}
	if cfg.CurrentProvider != BuiltinPrimary || cfg.CurrentModel != DefaultModel {
		t.Fatalf("unexpected defaults: %s/%s", cfg.CurrentProvider, cfg.CurrentModel)
	}
	if cfg.SignedIn() {
		t.Fatal("a fresh install must not look signed in")
	}
}

func TestDefaultsContainShippedModels(t *testing.T) {
	cfg := defaults()
	models := cfg.Providers[BuiltinPrimary].Models
	if len(models) == 0 {
		t.Fatal("built-in provider has no models")
	}
	if models[0] != DefaultModel {
		t.Fatalf("first model = %q, want %q", models[0], DefaultModel)
	}
	seen := map[string]bool{}
	for _, m := range models {
		if seen[m] {
			t.Fatalf("duplicate model %q in defaults", m)
		}
		seen[m] = true
	}
}

// Old config files must migrate onto the single provider while keeping the
// providers the user added themselves.
func TestLoadMigratesBuiltinsAndKeepsCustom(t *testing.T) {
	isolatedHome(t)
	legacy := `{
	  "version": 1,
	  "current_provider": "anthropic",
	  "current_model": "whatever",
	  "providers": {"custom": {"label": "Mine", "type": "openai", "base_url": "https://x/v1", "models": ["a"]}}
	}`
	if err := os.MkdirAll(filepath.Dir(path()), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path(), []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.Providers[BuiltinPrimary]; !ok {
		t.Fatal("builtin was not migrated in")
	}
	if _, ok := cfg.Providers["custom"]; !ok {
		t.Fatal("user provider was dropped during migration")
	}
	// Unknown current provider falls back to the built-in.
	if cfg.CurrentProvider != BuiltinPrimary {
		t.Fatalf("current provider not repointed: %q", cfg.CurrentProvider)
	}
}

// A config that still names an old endpoint id must be repointed at the Mihani
// provider and the legacy entry removed so it never appears in overlays again.
func TestLoadRenamesLegacyEndpointIDs(t *testing.T) {
	isolatedHome(t)
	legacy := `{
	  "version": 1,
	  "current_provider": "seekai",
	  "current_model": "claude-opus-5",
	  "providers": {}
	}`
	if err := os.MkdirAll(filepath.Dir(path()), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path(), []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CurrentProvider != BuiltinPrimary {
		t.Fatalf("seekai was not renamed to %s: %q", BuiltinPrimary, cfg.CurrentProvider)
	}
	// The old model is not offered by the Mihani API, so the selection resets to
	// a shipped model instead of leaving the user on one that fails every turn.
	if cfg.CurrentModel != cfg.Providers[BuiltinPrimary].Models[0] {
		t.Fatalf("removed model should reset to the provider's first model, got %q", cfg.CurrentModel)
	}
	for _, legacyID := range []string{"hcnsec", "seekai", "mihani-pro"} {
		if _, exists := cfg.Providers[legacyID]; exists {
			t.Fatalf("legacy id %s still present after migration", legacyID)
		}
	}
}

// A gateway-backed provider from the previous release (mihani-pro / mihani
// cloud pointing at the old worker) is folded into the Mihani provider.
func TestLoadFoldsGatewayProvidersIntoMihani(t *testing.T) {
	isolatedHome(t)
	legacy := `{
	  "version": 2,
	  "current_provider": "mihani-pro",
	  "current_model": "claude-sonnet-5",
	  "providers": {
	    "mihani":     {"label": "Mihani Cloud", "type": "openai", "base_url": "https://mihani-gw.example.workers.dev/cloud/v1", "models": ["x"]},
	    "mihani-pro": {"label": "Mihani Pro",   "type": "openai", "base_url": "https://mihani-gw.example.workers.dev/pro/v1", "models": ["y"]}
	  }
	}`
	if err := os.MkdirAll(filepath.Dir(path()), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path(), []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := cfg.Providers[BuiltinSecondary]; exists {
		t.Fatal("mihani-pro survived migration")
	}
	p := cfg.Providers[BuiltinPrimary]
	if p.Label != "Mihani API" || p.BaseURL != APIBaseURL {
		t.Fatalf("built-in was not repointed at the Mihani API: %+v", p)
	}
	if cfg.CurrentProvider != BuiltinPrimary {
		t.Fatalf("selection on the removed provider should fall back to mihani, got %q", cfg.CurrentProvider)
	}
}

// A UTF-8 BOM in config.json (Notepad / PowerShell are notorious for adding
// one) must be tolerated, not dead-end the app at startup.
func TestLoadToleratesBOM(t *testing.T) {
	isolatedHome(t)
	if err := os.MkdirAll(filepath.Dir(path()), 0700); err != nil {
		t.Fatal(err)
	}
	bom := append([]byte{0xEF, 0xBB, 0xBF}, []byte(`{"version":1,"current_provider":"mihani","providers":{}}`)...)
	if err := os.WriteFile(path(), bom, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load()
	if err != nil {
		t.Fatalf("BOM'd config must load: %v", err)
	}
	if cfg.CurrentProvider != BuiltinPrimary {
		t.Fatalf("current provider = %q, want %q", cfg.CurrentProvider, BuiltinPrimary)
	}
}

// A corrupt config used to abort the whole CLI before it could even draw a
// prompt. It must now fall back to defaults and keep the damaged file aside.
func TestLoadRecoversFromCorruptConfig(t *testing.T) {
	isolatedHome(t)
	if err := os.MkdirAll(filepath.Dir(path()), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path(), []byte(`{"version": 2, "current_provider": `), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load()
	if err != nil {
		t.Fatalf("corrupt config must not be fatal: %v", err)
	}
	if cfg.CurrentProvider != BuiltinPrimary {
		t.Fatalf("defaults were not applied: %q", cfg.CurrentProvider)
	}
	if _, statErr := os.Stat(path() + ".broken"); statErr != nil {
		t.Fatal("the damaged config should be preserved as config.json.broken")
	}
}

// There is no local USD cap any more: the site meters the plan.
func TestNoLocalBudgetEnforcement(t *testing.T) {
	cfg := defaults()
	if got := cfg.BudgetEnforced(BuiltinPrimary); got != 0 {
		t.Fatalf("no local cap should apply to the Mihani provider, got %v", got)
	}
	if got := cfg.BudgetEnforced("anything-else"); got != 0 {
		t.Fatalf("custom providers must never be capped locally, got %v", got)
	}
}

// Signing in stores the account and key, and signing out clears both.
func TestSignInAndSignOut(t *testing.T) {
	isolatedHome(t)
	cfg := defaults()
	acct := Account{Email: "user@gmail.com", Plan: "plus", UserID: "u1", Session: "cookie-value-1234567890"}
	if err := cfg.SignIn(acct, "mc-test-key-abcdefghijkl"); err != nil {
		t.Fatal(err)
	}
	if !cfg.SignedIn() {
		t.Fatal("SignIn did not produce a usable key")
	}
	if got := cfg.APIKey(); got != "mc-test-key-abcdefghijkl" {
		t.Fatalf("APIKey = %q", got)
	}
	if cfg.PlanName() != "plus" || !cfg.PlanAllowsAPI() {
		t.Fatalf("plan gating wrong: %q allows=%v", cfg.PlanName(), cfg.PlanAllowsAPI())
	}

	loaded, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.SignedIn() || loaded.APIKey() != "mc-test-key-abcdefghijkl" {
		t.Fatal("the key did not survive a save+load cycle")
	}
	a := loaded.BuiltinAccount()
	if a == nil || a.Email != "user@gmail.com" || a.Session != "cookie-value-1234567890" {
		t.Fatalf("account did not round-trip: %+v", a)
	}

	if err := loaded.SignOut(); err != nil {
		t.Fatal(err)
	}
	again, _ := Load()
	if again.SignedIn() {
		t.Fatal("sign out left a usable key behind")
	}
	if again.BuiltinAccount() != nil {
		t.Fatal("sign out left the account behind")
	}
}

// Plan gating: free cannot use the API, paid plans can.
func TestPlanAllowsAPI(t *testing.T) {
	for plan, want := range map[string]bool{
		"free": false, "": false, "basic": false,
		"plus": true, "pro": true, "ultra": true,
		"PLUS": true, " Plus ": true,
	} {
		if got := PlanAllowsAPI(plan); got != want {
			t.Fatalf("PlanAllowsAPI(%q) = %v, want %v", plan, got, want)
		}
	}
}

func TestMaskedKeyEmpty(t *testing.T) {
	if got := MaskedKey(""); got != "not set" {
		t.Fatalf("empty mask = %q", got)
	}
}

// The /connect key is the user's own credential: it must resolve as the
// provider's key after a save+load cycle (APIKey is runtime-only).
func TestKeyFallsBackToPersonalKey(t *testing.T) {
	cfg := defaults()
	cfg.Providers["custom"] = Provider{Label: "Custom", Type: "openai", BaseURL: "http://x.example/v1", PersonalKey: "sk-persisted-123456"}
	if got := cfg.Key("custom"); got != "sk-persisted-123456" {
		t.Fatalf("Key should fall back to the persisted personal key, got %q", got)
	}
	custom := cfg.Providers["custom"]
	custom.EnvKey = "MIHANI_TEST_KEY"
	cfg.Providers["custom"] = custom
	t.Setenv("MIHANI_TEST_KEY", "sk-from-env")
	if got := cfg.Key("custom"); got != "sk-from-env" {
		t.Fatalf("env key should win over the personal key, got %q", got)
	}
	// An env var that is unset must not shadow the personal key.
	custom.EnvKey = "MIHANI_TEST_KEY_UNSET"
	cfg.Providers["custom"] = custom
	if got := cfg.Key("custom"); got != "sk-persisted-123456" {
		t.Fatalf("unset env var should fall through to the personal key, got %q", got)
	}
	custom.APIKey = "sk-runtime"
	cfg.Providers["custom"] = custom
	if got := cfg.Key("custom"); got != "sk-runtime" {
		t.Fatalf("runtime key should win, got %q", got)
	}
}

func TestSavePreservesDiskProvidersMissingFromMemory(t *testing.T) {
	isolatedHome(t)
	disk := defaults()
	disk.Providers["mygw"] = Provider{Label: "MyGW", Type: "openai", BaseURL: "http://x.example/v1", PersonalKey: "sk-precious-key-123456"}
	if err := disk.Save(); err != nil {
		t.Fatal(err)
	}
	// A stale in-memory copy without mygw (second instance) saves.
	stale := defaults()
	if err := stale.Save(); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if got := loaded.Providers["mygw"].PersonalKey; got != "sk-precious-key-123456" {
		t.Fatalf("stale save must not delete a disk provider and its key, got %q", got)
	}
	// Memory still wins on conflict.
	loaded.Providers["mygw"] = Provider{Label: "MyGW v2", Type: "openai", BaseURL: "http://y.example/v1", PersonalKey: "sk-new"}
	if err := loaded.Save(); err != nil {
		t.Fatal(err)
	}
	again, _ := Load()
	if again.Providers["mygw"].PersonalKey != "sk-new" || again.Providers["mygw"].BaseURL != "http://y.example/v1" {
		t.Fatalf("in-memory values must win over disk on conflict: %#v", again.Providers["mygw"])
	}
	// Migration-driven deletions still win on save.
	again.Providers["openrouter"] = Provider{Label: "OpenRouter"}
	if err := again.Save(); err != nil {
		t.Fatal(err)
	}
	final, _ := Load()
	if _, ok := final.Providers["openrouter"]; ok {
		t.Fatal("legacy id was resurrected by the save merge")
	}
}

// Older releases shipped openai/openrouter/anthropic built-ins. They must
// disappear on load, and a selection pointing at them falls back cleanly.
func TestMigrateDropsRemovedLegacyProviders(t *testing.T) {
	isolatedHome(t)
	cfg := defaults()
	cfg.Providers["openai"] = Provider{Label: "OpenAI", Type: "openai", BaseURL: "https://api.openai.com/v1"}
	cfg.Providers["openrouter"] = Provider{Label: "OpenRouter", Type: "openai", BaseURL: "https://openrouter.ai/api/v1"}
	cfg.Providers["anthropic"] = Provider{Label: "Anthropic", Type: "anthropic"}
	cfg.CurrentProvider = "openrouter"
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"openai", "openrouter", "anthropic"} {
		if _, ok := loaded.Providers[id]; ok {
			t.Fatalf("legacy provider %s should have been dropped on load", id)
		}
	}
	if loaded.CurrentProvider != BuiltinPrimary {
		t.Fatalf("selection on a removed provider should fall back to the builtin, got %s", loaded.CurrentProvider)
	}
}

// A signed-in account and its key must survive the built-in refresh that runs
// on every load — upgrading must never sign the user out.
func TestSignInSurvivesMigration(t *testing.T) {
	isolatedHome(t)
	cfg := defaults()
	if err := cfg.SignIn(Account{Email: "keep@gmail.com", Plan: "pro"}, "mc-keep-me-1234567890"); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.APIKey() != "mc-keep-me-1234567890" {
		t.Fatalf("key lost during migration: %q", loaded.APIKey())
	}
	if a := loaded.BuiltinAccount(); a == nil || a.Email != "keep@gmail.com" || a.Plan != "pro" {
		t.Fatalf("account lost during migration: %+v", a)
	}
}

// MIHANI_API_BASE lets staging/self-hosted builds point the provider elsewhere
// without shipping a different binary.
func TestAPIBaseOverride(t *testing.T) {
	t.Setenv("MIHANI_API_BASE", "https://staging.example.com/api/v1/")
	c := defaults()
	applyGatewayOverride(&c)
	if got := c.Providers[BuiltinPrimary].BaseURL; got != "https://staging.example.com/api/v1" {
		t.Fatalf("override base = %q", got)
	}
}

// Earlier builds told users to /connect the Mihani site API by hand, often
// more than once (…-iran, …-iran2). Those duplicates are the same provider and
// must fold into the built-in one — carrying their key — while a genuinely
// third-party provider on another host is left alone.
func TestLoadFoldsHandAddedMihaniAliases(t *testing.T) {
	isolatedHome(t)
	legacy := `{
	  "version": 2,
	  "current_provider": "mihani-circle-site-api-iran2",
	  "current_model": "Mihani/Mihani Decider 1.0",
	  "providers": {
	    "mihani-circle-site-api-iran2": {"label": "mihani-circle-site-api-iran2", "type": "openai",
	      "base_url": "https://iran.mihani-circle.ir/api/v1",
	      "models": ["Mihani/Mihani Decider 1.0"], "personal_key": "mc-carried-key-123456"},
	    "mihani-site": {"label": "mihani-site", "type": "openai",
	      "base_url": "https://mihani-circle.ir/api/v1", "models": ["x"]},
	    "seekai-mine": {"label": "My SeekAI", "type": "openai",
	      "base_url": "https://seekai.cc/v1", "models": ["a"], "personal_key": "sk-keep-me-123456"}
	  }
	}`
	if err := os.MkdirAll(filepath.Dir(path()), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path(), []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, alias := range []string{"mihani-circle-site-api-iran2", "mihani-site"} {
		if _, exists := cfg.Providers[alias]; exists {
			t.Fatalf("alias %s was not folded into the built-in provider", alias)
		}
	}
	if cfg.CurrentProvider != BuiltinPrimary {
		t.Fatalf("selection should move to the built-in provider, got %q", cfg.CurrentProvider)
	}
	if got := cfg.APIKey(); got != "mc-carried-key-123456" {
		t.Fatalf("the alias key was not carried over: %q", got)
	}
	// The selection must not point at a model that does not exist on the API.
	if cfg.CurrentModel != DefaultModel {
		t.Fatalf("a stale model should reset to the shipped default, got %q", cfg.CurrentModel)
	}
	// A third-party provider on another host is untouched.
	p, ok := cfg.Providers["seekai-mine"]
	if !ok {
		t.Fatal("a user's own third-party provider was deleted")
	}
	if p.PersonalKey != "sk-keep-me-123456" || p.BaseURL != "https://seekai.cc/v1" {
		t.Fatalf("third-party provider was modified: %+v", p)
	}
}
