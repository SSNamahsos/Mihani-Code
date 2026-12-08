package providers

import "testing"

func TestNormalizeProviderTrimsURL(t *testing.T) {
	p := NormalizeProvider("local", "http://localhost:8000/v1/", "key", []string{"coder"})
	if p.BaseURL != "http://localhost:8000/v1" || p.APIKey != "key" || len(p.Models) != 1 {
		t.Fatalf("unexpected provider: %#v", p)
	}
}

func TestNormalizeBaseURL(t *testing.T) {
	cases := map[string]string{
		"https://seekai.cc":           "https://seekai.cc/v1",
		"https://seekai.cc/":          "https://seekai.cc/v1",
		"https://seekai.cc/v1":        "https://seekai.cc/v1",
		"http://localhost:11434/v1":   "http://localhost:11434/v1",
		"https://x.example/api/v1":    "https://x.example/api/v1",
		"https://x.example/custom/v1": "https://x.example/custom/v1",
		"":                            "",
	}
	for in, want := range cases {
		if got := NormalizeBaseURL(in); got != want {
			t.Fatalf("NormalizeBaseURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNormalizeProviderAddsV1ForBareDomain(t *testing.T) {
	p := NormalizeProvider("seekai-like", "https://seekai.cc", "", []string{"m"})
	if p.BaseURL != "https://seekai.cc/v1" {
		t.Fatalf("bare domain must be normalized to the /v1 API path, got %s", p.BaseURL)
	}
}

func TestCleanModelListDeduplicatesMihaniAliases(t *testing.T) {
	raw := []string{
		"Mihani/grok 4.7", "grok-4.7-free",
		"Mihani/hy4", "hy4",
		"Mihani/hy4",
	}
	got := CleanModelList("https://iran.mihani-circle.ir/api/v1", raw)
	if len(got) != 2 || got[0] != "Mihani/grok 4.7" || got[1] != "Mihani/hy4" {
		t.Fatalf("CleanModelList(mihani) = %v, want [Mihani/grok 4.7 Mihani/hy4]", got)
	}
	// Non-Mihani endpoints keep all distinct model names untouched.
	other := CleanModelList("https://api.openai.com/v1", []string{"gpt-4o", "gpt-4o", "o3-mini"})
	if len(other) != 2 || other[0] != "gpt-4o" || other[1] != "o3-mini" {
		t.Fatalf("CleanModelList(openai) = %v", other)
	}
}