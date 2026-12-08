package config

import "testing"

func TestModelForAndSetSelectedModel(t *testing.T) {
	c := defaults()
	models := c.Providers[BuiltinPrimary].Models
	if len(models) == 0 {
		t.Fatal("built-in provider has no models")
	}

	// No stored selection -> first model.
	if got := c.ModelFor(BuiltinPrimary); got != models[0] {
		t.Fatalf("ModelFor default = %q, want %q", got, models[0])
	}

	// Remember a choice, then it round-trips.
	if len(models) > 1 {
		want := models[1]
		c.SetSelectedModel(BuiltinPrimary, want)
		if got := c.ModelFor(BuiltinPrimary); got != want {
			t.Fatalf("ModelFor after set = %q, want %q", got, want)
		}
	}

	// A stored model that is no longer listed falls back to the first.
	c.SelectedModels[BuiltinPrimary] = "a-model-that-was-removed"
	if got := c.ModelFor(BuiltinPrimary); got != models[0] {
		t.Fatalf("ModelFor removed-model fallback = %q, want %q", got, models[0])
	}

	// SetSelectedModel on the active provider also updates CurrentModel.
	active := c.CurrentProvider
	c.SetSelectedModel(active, c.ModelFor(active))
	if c.CurrentModel != c.ModelFor(active) {
		t.Fatal("SetSelectedModel should track CurrentModel for the active provider")
	}

	// Unknown provider -> "".
	if c.ModelFor("nope") != "" {
		t.Fatal("ModelFor(unknown) should be empty")
	}
}
