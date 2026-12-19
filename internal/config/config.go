package config

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/SSNamahsos/Mihani-Code/internal/pricing"
	"github.com/SSNamahsos/Mihani-Code/internal/secrets"
)

type Provider struct {
	Label   string   `json:"label"`
	Type    string   `json:"type"`
	BaseURL string   `json:"base_url"`
	EnvKey  string   `json:"env_key,omitempty"`
	APIKey  string   `json:"-"` // runtime only: never marshaled, never persisted
	Models  []string `json:"models"`
	// NativeTools marks whether the endpoint supports OpenAI function calling.
	// nil/true = native; false = Mihani drives tools via a prompt protocol
	// (for gateways that strip the tools parameter, e.g. some proxies).
	NativeTools *bool `json:"native_tools,omitempty"`
	// PersonalKey is the user's own API key for this endpoint. For the built-in
	// Mihani provider it is the key created by the site login (`/login`), and
	// it is the only credential used — there is no shared embedded key.
	// Stored locally in config.json by explicit user action.
	PersonalKey string `json:"personal_key,omitempty"`
	// Account is the signed-in Mihani site account (email + plan) for the
	// built-in provider. Present only after a successful /login.
	Account *Account `json:"account,omitempty"`
	// Efforts maps model name -> reasoning-effort level (low/medium/high)
	// set via /effort. Empty/absent = provider default.
	Efforts map[string]string `json:"efforts,omitempty"`
}

// Account records who is signed in to the Mihani site and which plan they
// hold. Plan drives access: the Mihani API is available to Plus and above.
type Account struct {
	Email    string    `json:"email,omitempty"`
	Plan     string    `json:"plan,omitempty"` // free | plus | pro | ultra
	UserID   string    `json:"user_id,omitempty"`
	KeyID    string    `json:"key_id,omitempty"`
	SignedIn time.Time `json:"signed_in,omitempty"`
	// Session is the site session cookie captured at sign-in. It is used only
	// to read the weekly usage meter (/api/ai/credits), which is account-scoped
	// rather than key-scoped. It is a credential: stored locally, never shown,
	// and redacted from tool output like any key.
	Session string `json:"session,omitempty"`
}

// Plans that may use the Mihani API provider. The site refuses API-key
// creation for free accounts, so free users are told to upgrade instead of
// being sent into a dead end.
var paidPlans = map[string]bool{"plus": true, "pro": true, "ultra": true}

// PlanAllowsAPI reports whether a plan may use the Mihani API.
func PlanAllowsAPI(plan string) bool {
	return paidPlans[strings.ToLower(strings.TrimSpace(plan))]
}

// MaskedKey renders a short non-revealing fingerprint of a secret.
func MaskedKey(key string) string {
	if key == "" {
		return "not set"
	}
	tail := key
	if len(tail) > 4 {
		tail = tail[len(tail)-4:]
	}
	return "configured ••••" + tail
}

// UseNativeTools reports whether tool calls should use the API's function
// calling rather than the text-based fallback protocol.
func (p Provider) UseNativeTools() bool {
	return p.NativeTools == nil || *p.NativeTools
}

// DefaultDailyBudgetUSD is the historical default for the removed local USD
// cap. It is kept only so older config files and Budget() keep working; no turn
// is gated by it any more (see BudgetEnforced).
const DefaultDailyBudgetUSD = 10.0

// defaultMaxTokens is the per-response output budget. Large enough that a
// single write_file of a whole stylesheet/HTML page is not cut off mid
// tool-call (8192 caused truncated tool calls on long writes).
const defaultMaxTokens = 16384

type Config struct {
	Version         int               `json:"version"`
	CurrentProvider string            `json:"current_provider"`
	CurrentModel    string            `json:"current_model"`
	SelectedModels  map[string]string `json:"selected_models,omitempty"` // per-provider remembered model (provider id -> model)
	MaxTokens       int               `json:"max_tokens"`
	ContextWindow   int               `json:"context_window,omitempty"`
	// BudgetUSD is the retired local spend cap. Preserved in the file format
	// so existing configs round-trip; it no longer gates anything.
	BudgetUSD   float64                  `json:"budget_usd,omitempty"`
	Pricing     map[string]pricing.Entry `json:"pricing,omitempty"`
	AutoConfirm bool                     `json:"auto_confirm"`
	// MihaniMode is the no-interruptions toggle (Shift+Tab / /mihani): when
	// on, dangerous tools run without the permission prompt while a mode
	// allows them. Persisted so the choice survives restarts.
	MihaniMode bool `json:"mihani_mode,omitempty"`
	// MihaniRegion selects which Mihani endpoint is used: "iran" (default,
	// iran.mihani-circle.ir) or "global" (mihani-circle.ir, outside Iran / VPN).
	MihaniRegion string `json:"mihani_region,omitempty"`
	// RTLDisplay selects how Persian/Arabic text is prepared for terminals
	// without full native bidi: "off" (terminal does everything), "bidi"
	// (reorder runs, terminal shapes the base letters — default, matches
	// Windows Terminal), "shaped" (presentation forms + reorder for dumb
	// terminals). /rtl cycles the modes.
	RTLDisplay    string              `json:"rtl_display,omitempty"`
	UseMouse      *bool               `json:"use_mouse,omitempty"`
	PlainUI       bool                `json:"plain_ui,omitempty"` // true = ASCII borders + spinner (for terminals whose font lacks box-drawing/braille glyphs)
	MaxIterations int                 `json:"max_iterations,omitempty"`
	Workspace     string              `json:"workspace,omitempty"`
	Providers     map[string]Provider `json:"providers"`
	Permissions   map[string]string   `json:"permissions,omitempty"`
	// AllowPatterns stores granular auto-approve rules such as
	// "Mihani_Edit_File" or "Mihani_Bash:go test".
	AllowPatterns []string `json:"allow_patterns,omitempty"`
}

// BuiltinPrimary is the one shipped provider: the real Mihani API. Users sign
// in to the Mihani site from inside the CLI and the app creates/uses their own
// API key, so there is no shared embedded credential and no gateway.
const BuiltinPrimary = "mihani"

// BuiltinSecondary is the id the removed "Mihani Pro" provider used. It is
// kept only so migration code and older configs can name it; no provider with
// this id is ever installed.
const BuiltinSecondary = "mihani-pro"

// Supported Mihani server regions.
const (
	RegionIran   = "iran"
	RegionGlobal = "global"

	APIBaseURLIran      = "https://iran.mihani-circle.ir/api/v1"
	SiteBaseURLIran     = "https://iran.mihani-circle.ir"
	AISiteBaseURLIran   = "https://iran.ai.mihani-circle.ir"
	APIBaseURLGlobal    = "https://mihani-circle.ir/api/v1"
	SiteBaseURLGlobal   = "https://mihani-circle.ir"
	AISiteBaseURLGlobal = "https://ai.mihani-circle.ir"
)

// APIBaseURL is the default Mihani API endpoint (OpenAI-compatible, Iran mirror).
const APIBaseURL = APIBaseURLIran

// SiteBaseURL is the default Mihani Circle site hosting API keys, credits, and /ai.html.
const SiteBaseURL = SiteBaseURLIran

// AISiteBaseURL is the default Mihani AI web app for browser sign-in.
const AISiteBaseURL = AISiteBaseURLIran

// legacyBuiltinIDs maps provider ids from earlier releases to their
// replacement so old config files migrate cleanly. Keeping the exact old
// strings is REQUIRED — real configs out there still use them.
var legacyBuiltinIDs = map[string]string{
	"hcnsec":                      BuiltinPrimary,
	"seekai":                      BuiltinPrimary,
	"mihani-pro":                  BuiltinPrimary,
	"mihani-cloud":                BuiltinPrimary,
	"mihani-website-cloudflare":   BuiltinPrimary,
	"mihani-circle-site-api":      BuiltinPrimary,
	"mihani-site":                 BuiltinPrimary,
	"mihani-circle-site-api-iran": BuiltinPrimary,
}

// legacyRemovedIDs are provider ids shipped in earlier releases that no
// longer exist. They are dropped on load so old configs and overlays never
// show dead endpoints again.
var legacyRemovedIDs = []string{"openai", "openrouter", "anthropic"}

func defaults() Config {
	return Config{
		Version:         3,
		CurrentProvider: BuiltinPrimary,
		CurrentModel:    DefaultModel,
		MaxTokens:       defaultMaxTokens,
		ContextWindow:   200_000,
		Permissions:     map[string]string{"read": "allow", "write": "ask", "shell": "ask", "network": "ask"},
		Providers: map[string]Provider{
			BuiltinPrimary: {
				Label:   "Mihani API",
				Type:    "openai",
				BaseURL: APIBaseURL,
				// No key ships in the binary: the key is created for the
				// signed-in user by the site login (/login) and lives in
				// PersonalKey.
				// The site's own recommended models. /refresh re-discovers the
				// live list from /api/v1/models.
				Models: []string{DefaultModel, "Mihani/gpt 6.1 sol", "Mihani/claude sonnet 5.5", "Mihani/deepseek v4 flash", "Mihani/glm 5.3 flash"},
			},
		},
	}
}

// DefaultModel is the model a fresh install starts on: the site's own
// auto-router. It adapts per request, is billed at the base multiplier, and
// does not depend on one specific upstream relay staying funded.
const DefaultModel = "Mihani/Mihani auto"

func path() string { h, _ := os.UserHomeDir(); return filepath.Join(h, ".mihani", "config.json") }

func Load() (Config, error) {
	c := defaults()
	b, e := os.ReadFile(path())
	if os.IsNotExist(e) {
		return c, nil
	}
	if e != nil {
		return c, e
	}
	// Tolerate a UTF-8 BOM. Windows editors are notorious for prepending one
	// (Notepad "UTF-8 with BOM", PowerShell Set-Content -Encoding UTF8), and
	// json.Unmarshal rejects it with "invalid character 'ï'" — which used to
	// dead-end the entire app at startup until the file was hand-repaired.
	b = bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF})
	if e = json.Unmarshal(b, &c); e != nil {
		// A corrupt config used to be fatal: the CLI exited before it could
		// even show a prompt, and the user was left hand-editing JSON. Keep a
		// copy of the damaged file for recovery and continue on defaults.
		_ = os.WriteFile(path()+".broken", b, 0600)
		c = defaults()
	}
	if c.Providers == nil {
		c.Providers = defaults().Providers
	}
	migrateBuiltins(&c)
	if c.MaxTokens == 0 {
		c.MaxTokens = defaultMaxTokens
	}
	// 8192 was the shipped default; upgrade configs that never changed it so
	// long file writes stop getting truncated mid tool-call.
	if c.MaxTokens == 8192 {
		c.MaxTokens = defaultMaxTokens
	}
	if c.ContextWindow <= 0 {
		c.ContextWindow = 200_000
	}
	applyGatewayOverride(&c)
	return c, nil
}

// applyGatewayOverride is kept as a no-op for source compatibility: the shipped
// provider is now the real Mihani API, authenticated with the user's own key
// from /login, so there is no key-protecting gateway to route through.
// MIHANI_API_BASE overrides the API endpoint for staging/self-hosting.
func applyGatewayOverride(c *Config) {
	if base := strings.TrimSpace(os.Getenv("MIHANI_API_BASE")); base != "" {
		if p, ok := c.Providers[BuiltinPrimary]; ok {
			p.BaseURL = strings.TrimRight(base, "/")
			c.Providers[BuiltinPrimary] = p
		}
	}
}

// migrateBuiltins refreshes the shipped provider, removes ids from earlier
// releases (so dead endpoints never linger in config or overlays), and
// repoints the active selection when its provider disappeared. The signed-in
// account and its API key survive the refresh, so upgrading does not sign the
// user out.
func migrateBuiltins(c *Config) {
	// Collect the account + key to carry over: from the built-in id itself,
	// from any legacy alias, and from any provider pointing at the old
	// gateway or at the Mihani site API directly (earlier builds encouraged
	// users to /connect those by hand, so there may be several ids).
	//
	// The choice must be DETERMINISTIC: map iteration order is random, and
	// picking "the first key found" picked a different (possibly stale) key on
	// each launch, which showed up as sporadic 401s. Prefer the provider that
	// was actually selected, then the canonical id, then the rest in a stable
	// order.
	var (
		carryKey     string
		carryAccount *Account
		mergedIDs    []string
	)
	candidates := make([]string, 0, len(c.Providers))
	for name, p := range c.Providers {
		if name == BuiltinPrimary || isLegacyID(name) || isMihaniEndpoint(p.BaseURL) {
			candidates = append(candidates, name)
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		rank := func(id string) int {
			switch {
			case id == c.CurrentProvider:
				return 0
			case id == BuiltinPrimary:
				return 1
			}
			return 2
		}
		if ri, rj := rank(candidates[i]), rank(candidates[j]); ri != rj {
			return ri < rj
		}
		return candidates[i] < candidates[j]
	})
	for _, name := range candidates {
		p := c.Providers[name]
		if name != BuiltinPrimary {
			mergedIDs = append(mergedIDs, name)
		}
		if carryKey == "" && p.PersonalKey != "" {
			carryKey = p.PersonalKey
		}
		if carryAccount == nil && p.Account != nil {
			carryAccount = p.Account
		}
	}
	builtin := defaults().Providers[BuiltinPrimary]
	builtin.BaseURL = c.MihaniAPIBaseURL()
	if carryKey != "" {
		builtin.PersonalKey = carryKey
	}
	if carryAccount != nil {
		builtin.Account = carryAccount
	}
	c.Providers[BuiltinPrimary] = builtin

	for legacy := range legacyBuiltinIDs {
		delete(c.Providers, legacy)
	}
	for _, id := range legacyRemovedIDs {
		delete(c.Providers, id)
	}
	// Drop the hand-added duplicates of the same endpoint, but only when the
	// canonical provider actually exists (it always does after the line above).
	for _, id := range mergedIDs {
		delete(c.Providers, id)
	}
	// Repoint a selection that named a removed/merged provider.
	if replacement, ok := legacyBuiltinIDs[c.CurrentProvider]; ok {
		c.CurrentProvider = replacement
	}
	if _, ok := c.Providers[c.CurrentProvider]; !ok {
		c.CurrentProvider = BuiltinPrimary
	}
	// A shipped model list may shrink between releases. If the stored active
	// model is no longer offered by its provider, reset it to that provider's
	// first model so we never point at a model that was removed.
	if p, ok := c.Providers[c.CurrentProvider]; ok && len(p.Models) > 0 && !containsModel(p.Models, c.CurrentModel) &&
		c.CurrentProvider == BuiltinPrimary {
		c.CurrentModel = p.Models[0]
	}
}

func containsModel(models []string, model string) bool {
	for _, m := range models {
		if m == model {
			return true
		}
	}
	return false
}

// isMihaniEndpoint reports whether a base URL points at the Mihani API itself
// (or at one of the retired key-protecting gateways that fronted it). Only
// hosts that ARE the built-in provider count: a user's own provider on someone
// else's API must never be swallowed by migration.
func isMihaniEndpoint(baseURL string) bool {
	u := strings.ToLower(strings.TrimSpace(baseURL))
	if u == "" {
		return false
	}
	for _, marker := range []string{
		"mihani-circle.ir", // the site and its API
		"mihani-gw.",       // the retired shipped gateway
	} {
		if strings.Contains(u, marker) {
			return true
		}
	}
	return false
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func boolPtr(v bool) *bool { return &v }

// NativeToolsDefault decides whether a newly connected endpoint should use
// native function calling. Gateways known to strip the tools parameter (so
// files become unreadable) are steered to the prompt-based protocol.
func NativeToolsDefault(baseURL string) *bool {
	return nil // unknown → native
}

// LegacyProviderID resolves an id from an earlier release to its current
// built-in replacement. ok is false for unknown or non-legacy ids.
func LegacyProviderID(id string) (replacement string, ok bool) {
	replacement, ok = legacyBuiltinIDs[id]
	return replacement, ok
}

// Label returns the display name for the active provider. Built-ins always
// present as Mihani branding; unknown selections fall back to the product name.
func (c Config) ProviderLabel() string {
	if p, ok := c.Providers[c.CurrentProvider]; ok && p.Label != "" {
		return p.Label
	}
	return "Mihani Code"
}

// ModelFor returns the last-selected model for a provider, falling back to its
// first model when none is stored or the stored one is no longer listed.
func (c Config) ModelFor(providerID string) string {
	p, ok := c.Providers[providerID]
	if !ok || len(p.Models) == 0 {
		return ""
	}
	if m, ok := c.SelectedModels[providerID]; ok && containsModel(p.Models, m) {
		return m
	}
	return p.Models[0]
}

// SetSelectedModel remembers a model choice per provider and, when that
// provider is the active one, makes it the current model as well.
func (c *Config) SetSelectedModel(providerID, model string) {
	if c.SelectedModels == nil {
		c.SelectedModels = map[string]string{}
	}
	c.SelectedModels[providerID] = model
	if providerID == c.CurrentProvider {
		c.CurrentModel = model
	}
}

// UseModel switches the active provider and model to a remembered pair (a
// folder's last model, or a resumed conversation's). It changes nothing and
// returns false when the pair no longer makes sense: the provider was removed,
// or the model is gone from that provider's list.
func (c *Config) UseModel(providerID, model string) bool {
	if strings.TrimSpace(model) == "" {
		return false
	}
	if replacement, ok := legacyBuiltinIDs[providerID]; ok {
		providerID = replacement
	}
	p, ok := c.Providers[providerID]
	if !ok {
		return false
	}
	if len(p.Models) > 0 && !containsModel(p.Models, model) {
		return false
	}
	c.CurrentProvider = providerID
	c.CurrentModel = model
	return true
}

func (c Config) Save() error {
	c.mergeDiskProviders()
	p := path()
	if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
		return e
	}
	b, e := json.MarshalIndent(c, "", "  ")
	if e != nil {
		return e
	}
	return os.WriteFile(p, b, 0600)
}

// mergeDiskProviders preserves user-added providers that exist on disk but
// not in this copy of the config. Every Save writes the whole file, so a
// stale in-memory copy (a second running instance, or a session that started
// before /connect) would otherwise silently delete providers and their keys.
// There is no provider-deletion UI, so merging can never resurrect anything
// the user intentionally removed; ids dropped by migration still stay gone.
func (c *Config) mergeDiskProviders() {
	if c.Providers == nil {
		return
	}
	existing, e := Load()
	if e != nil || existing.Providers == nil {
		return
	}
	merged := make(map[string]Provider, len(c.Providers))
	for name, p := range c.Providers {
		merged[name] = p
	}
	for name, p := range existing.Providers {
		if _, ok := merged[name]; ok {
			continue
		}
		if isLegacyID(name) {
			continue
		}
		// A Mihani alias folded into the built-in provider by migration must
		// stay folded. Resurrecting it here put the dead duplicate (and its
		// stale key) back into the file on every save.
		if isMihaniEndpoint(p.BaseURL) && name != BuiltinPrimary {
			continue
		}
		merged[name] = p
	}
	c.Providers = merged
}

func isLegacyID(name string) bool {
	if _, ok := legacyBuiltinIDs[name]; ok {
		return true
	}
	for _, id := range legacyRemovedIDs {
		if name == id {
			return true
		}
	}
	return false
}

// CurrentEffort returns the reasoning-effort level set for the active model
// ("" = provider default).
func (c Config) CurrentEffort() string {
	p, ok := c.Providers[c.CurrentProvider]
	if !ok || p.Efforts == nil {
		return ""
	}
	return p.Efforts[c.CurrentModel]
}

func (c Config) Key(name string) string {
	p := c.Providers[name]
	if p.APIKey != "" {
		return p.APIKey
	}
	if p.EnvKey != "" {
		if key := os.Getenv(p.EnvKey); key != "" {
			return key
		}
	}
	// User-added providers keep their /connect key in PersonalKey (the only
	// key field that survives a save); it is their primary credential.
	return p.PersonalKey
}

// IsBuiltinProvider reports whether a provider id is the shipped Mihani API.
// Plan gating and the usage meter apply only to it — user-added providers run
// on their own credentials and are never gated here.
func (c Config) IsBuiltinProvider(name string) bool {
	return name == BuiltinPrimary
}

// BuiltinAccount returns the signed-in site account, or nil when the user has
// not logged in yet.
func (c Config) BuiltinAccount() *Account {
	if p, ok := c.Providers[BuiltinPrimary]; ok {
		return p.Account
	}
	return nil
}

// APIKey returns the key the signed-in user's API provider should use.
func (c Config) APIKey() string {
	return c.Key(BuiltinPrimary)
}

// SignedIn reports whether the Mihani provider has a usable API key.
func (c Config) SignedIn() bool {
	return strings.TrimSpace(c.APIKey()) != ""
}

// PlanName returns the account's plan for display. An empty result means the
// plan is unknown — a key carried over from an older release has no account
// attached, and labeling it "free" would be wrong.
func (c Config) PlanName() string {
	if a := c.BuiltinAccount(); a != nil && a.Plan != "" {
		return strings.ToLower(a.Plan)
	}
	return ""
}

// PlanAllowsAPI reports whether the signed-in account's plan may use the API.
// An unknown plan (a key carried over from an older release, with no account
// attached) is allowed through: the API is the authority, and blocking on a
// guess would lock out users whose key still works.
func (c Config) PlanAllowsAPI() bool {
	a := c.BuiltinAccount()
	if a == nil || strings.TrimSpace(a.Plan) == "" {
		return true // unknown plan: let the API decide
	}
	return PlanAllowsAPI(a.Plan)
}

// SignIn stores the account and its API key on the built-in provider and
// persists them. The key is redaction-registered so it can never reach a tool
// result or the transcript.
func (c *Config) SignIn(account Account, apiKey string) error {
	p, ok := c.Providers[BuiltinPrimary]
	if !ok {
		p = defaults().Providers[BuiltinPrimary]
	}
	p.PersonalKey = apiKey
	p.Account = &account
	if account.SignedIn.IsZero() {
		account.SignedIn = time.Now()
		p.Account = &account
	}
	c.Providers[BuiltinPrimary] = p
	secrets.Register(apiKey)
	if account.Session != "" {
		secrets.Register(account.Session)
	}
	if c.CurrentProvider == "" {
		c.CurrentProvider = BuiltinPrimary
	}
	return c.Save()
}

// SignOut clears the stored key and account for the built-in provider. The
// provider's model list is left intact so the user can see what is on offer.
func (c *Config) SignOut() error {
	p, ok := c.Providers[BuiltinPrimary]
	if !ok {
		return nil
	}
	p.PersonalKey = ""
	p.Account = nil
	c.Providers[BuiltinPrimary] = p
	return c.Save()
}

// Region returns the normalized Mihani server region ("iran" or "global").
func (c Config) Region() string {
	switch strings.ToLower(strings.TrimSpace(c.MihaniRegion)) {
	case RegionGlobal, "outside", "international", "intl", "direct":
		return RegionGlobal
	default:
		return RegionIran
	}
}

// MihaniAPIBaseURL returns the OpenAI-compatible API endpoint for the active
// Mihani region (respecting MIHANI_API_BASE when set).
func (c Config) MihaniAPIBaseURL() string {
	if base := strings.TrimSpace(os.Getenv("MIHANI_API_BASE")); base != "" {
		return strings.TrimRight(base, "/")
	}
	if c.Region() == RegionGlobal {
		return APIBaseURLGlobal
	}
	return APIBaseURLIran
}

// MihaniSiteBaseURL returns the Mihani Circle site URL for /api/ai/keys and
// /api/ai/credits for the active region (respecting MIHANI_SITE when set).
func (c Config) MihaniSiteBaseURL() string {
	if base := strings.TrimSpace(os.Getenv("MIHANI_SITE")); base != "" {
		return strings.TrimRight(base, "/")
	}
	if c.Region() == RegionGlobal {
		return SiteBaseURLGlobal
	}
	return SiteBaseURLIran
}

// MihaniAISiteBaseURL returns the Mihani AI web app URL for browser /login
// for the active region (respecting MIHANI_AI_SITE when set).
func (c Config) MihaniAISiteBaseURL() string {
	if base := strings.TrimSpace(os.Getenv("MIHANI_AI_SITE")); base != "" {
		return strings.TrimRight(base, "/")
	}
	if c.Region() == RegionGlobal {
		return AISiteBaseURLGlobal
	}
	return AISiteBaseURLIran
}

// SetMihaniRegion switches between "iran" (iran.mihani-circle.ir) and
// "global" (mihani-circle.ir) and updates the built-in provider's BaseURL.
func (c *Config) SetMihaniRegion(region string) {
	if strings.EqualFold(strings.TrimSpace(region), RegionGlobal) {
		c.MihaniRegion = RegionGlobal
	} else {
		c.MihaniRegion = RegionIran
	}
	if c.Providers != nil {
		if p, ok := c.Providers[BuiltinPrimary]; ok {
			p.BaseURL = c.MihaniAPIBaseURL()
			c.Providers[BuiltinPrimary] = p
		}
	}
}

// RTLMode returns the configured RTL display mode, normalized to one of
// "off" | "bidi" | "shaped" (empty/unknown = "bidi").
func (c Config) RTLMode() string {
	switch strings.ToLower(strings.TrimSpace(c.RTLDisplay)) {
	case "off", "shaped":
		return strings.ToLower(strings.TrimSpace(c.RTLDisplay))
	default:
		return "bidi"
	}
}

func (c Config) MouseEnabled() bool {
	if c.UseMouse != nil {
		return *c.UseMouse
	}
	return true
}

// Budget returns the configured daily USD budget. It is retained for
// compatibility and reporting only — BudgetEnforced never applies it, because
// plan usage is metered by the Mihani site.
func (c Config) Budget() float64 {
	if c.BudgetUSD == 0 {
		return DefaultDailyBudgetUSD
	}
	return c.BudgetUSD
}

// BudgetEnforced always returns 0: plan usage on the Mihani API is tracked by
// the site, not by a local USD cap, so no turn is ever blocked locally.
func (c Config) BudgetEnforced(string) float64 { return 0 }

// PatternForCall produces a sensible granular allow-rule for a tool call.
// For shell commands it scopes to the leading command prefix (e.g.
// "Mihani_Bash:go test"); for file tools it scopes to the tool name.
func PatternForCall(canonicalTool string, input map[string]any) string {
	if canonicalTool == "Mihani_Bash" && input != nil {
		raw, _ := input["command"].(string)
		fields := strings.Fields(strings.TrimSpace(raw))
		if len(fields) >= 2 && !strings.HasPrefix(fields[1], "-") && !strings.ContainsAny(fields[1], "/\\;|&<>") {
			return "Mihani_Bash:" + strings.ToLower(fields[0]+" "+fields[1])
		}
		if len(fields) >= 1 {
			return "Mihani_Bash:" + strings.ToLower(fields[0])
		}
	}
	return canonicalTool
}

// AllowsTool reports whether the user has saved a granular AllowPatterns rule
// that authorizes this tool call without prompting.
func (c Config) AllowsTool(canonicalTool string, input map[string]any) bool {
	if len(c.AllowPatterns) == 0 {
		return false
	}
	cmd := ""
	if canonicalTool == "Mihani_Bash" && input != nil {
		if raw, ok := input["command"].(string); ok {
			cmd = strings.ToLower(strings.TrimSpace(raw))
		}
	}
	for _, rawPat := range c.AllowPatterns {
		pat := strings.TrimSpace(rawPat)
		if pat == "" {
			continue
		}
		if strings.EqualFold(pat, canonicalTool) {
			return true
		}
		if canonicalTool == "Mihani_Bash" && strings.HasPrefix(strings.ToLower(pat), "mihani_bash:") {
			prefix := strings.TrimSpace(strings.ToLower(pat[len("mihani_bash:"):]))
			if prefix == "" || cmd == "" {
				continue
			}
			// Never auto-allow chained shell commands unless the entire prefix matches
			// and there is no shell operator chaining another command.
			if strings.ContainsAny(cmd, ";&|") {
				continue
			}
			if cmd == prefix || strings.HasPrefix(cmd, prefix+" ") || strings.HasPrefix(cmd, prefix+"\t") {
				return true
			}
		}
	}
	return false
}

// AddAllowPattern appends a unique pattern to AllowPatterns.
func (c *Config) AddAllowPattern(pattern string) {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return
	}
	for _, existing := range c.AllowPatterns {
		if strings.EqualFold(existing, pattern) {
			return
		}
	}
	c.AllowPatterns = append(c.AllowPatterns, pattern)
}
