package secrets

import (
	"strings"
	"testing"
)

// No credential ships in the binary any more: the Mihani provider runs on the
// key the user's own account creates. The redaction machinery still has to
// scrub whatever the user registers.
func TestNoEmbeddedCredentialsShip(t *testing.T) {
	if Primary() != "" || Secondary() != "" {
		t.Fatal("a released build must embed no provider credential")
	}
}

func TestRegisterAddsAndDeduplicates(t *testing.T) {
	Register("TESTSECRET-1234567890")
	Register("TESTSECRET-1234567890") // duplicate is a no-op
	got := Redact("value=TESTSECRET-1234567890")
	if strings.Contains(got, "TESTSECRET") {
		t.Fatalf("registered secret leaked: %q", got)
	}
}

func TestShortValuesAreIgnored(t *testing.T) {
	before := len([]rune(Redact("abc")))
	Register("abc")
	if after := len([]rune(Redact("abc"))); after != before {
		t.Fatal("short values must not be registered")
	}
}

func TestPlainTextPassesThrough(t *testing.T) {
	in := "ordinary output with no secrets at all"
	if out := Redact(in); out != in {
		t.Fatalf("clean text was modified: %q", out)
	}
}

// A user's API key and site session must be scrubbed from tool output too.
func TestUserCredentialsAreRedacted(t *testing.T) {
	key := "mc-user-api-key-abcdef123456"
	session := "session-cookie-value-0987654321"
	Register(key)
	Register(session)
	in := "curl -H 'Authorization: Bearer " + key + "' -b 'mc_session=" + session + "'"
	out := Redact(in)
	for _, secret := range []string{key, session} {
		if strings.Contains(out, secret) {
			t.Fatalf("secret leaked: %q", out)
		}
	}
}
