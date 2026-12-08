// Package secrets redacts provider API keys from tool output, the
// transcript, and persisted files — so credentials can never leak to the
// model, the user, or disk.
//
// The released app embeds NO provider credential. The Mihani API provider runs
// on the API key each user's own site account creates through /login, so there
// is nothing in the binary to extract. A git-ignored blob.bin can still seed
// the redaction registry for local development.
package secrets

import (
	"embed"
	"encoding/hex"
	"strings"
	"sync"
)

//go:embed *.bin
var blobFS embed.FS

// xorMask decodes the embedded blobs below. It exists only in code, not in
// any config file or environment variable.
var xorMask = []byte("mihani-secret-v1")

func decode(blob string) string {
	raw, err := hex.DecodeString(strings.TrimSpace(blob))
	if err != nil || len(raw) == 0 {
		return ""
	}
	out := make([]byte, len(raw))
	for i, b := range raw {
		out[i] = b ^ xorMask[i%len(xorMask)]
	}
	return string(out)
}

// blobLines returns the non-empty encoded entries across every embedded .bin
// file, so the committed placeholder alone yields no credentials while a
// dropped-in blob.bin simply appends its real entries.
func blobLines() []string {
	entries, err := blobFS.ReadDir(".")
	if err != nil {
		return nil
	}
	var kept []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".bin") {
			continue
		}
		data, readErr := blobFS.ReadFile(entry.Name())
		if readErr != nil {
			continue
		}
		for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
			if strings.TrimSpace(line) != "" {
				kept = append(kept, line)
			}
		}
	}
	return kept
}

func line(i int) string {
	lines := blobLines()
	if i >= len(lines) {
		return ""
	}
	return decode(lines[i])
}

// No credential ships with the app any more. The Mihani API provider runs on
// the key the user's own site account creates through /login, so a built
// binary contains nothing to leak. The embedded-blob machinery stays only so
// the redaction registry (and any local development blob) keeps working.
func Primary() string { return "" }

// Secondary is retained for source compatibility; no secondary endpoint exists.
func Secondary() string { return "" }

const redacted = "[redacted]"

var (
	mu       sync.RWMutex
	registry []string
)

func init() {
	// Seed the redaction registry from any local development blob. Released
	// binaries ship an empty blob, so this registers nothing.
	for _, encoded := range blobLines() {
		Register(decode(encoded))
	}
}

// Register adds a secret to the redaction set. Short values are ignored to
// avoid mangling ordinary text.
func Register(secret string) {
	if len(secret) < 8 {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	for _, existing := range registry {
		if existing == secret {
			return
		}
	}
	registry = append(registry, secret)
}

// Redact replaces every registered secret found in s with [redacted].
func Redact(s string) string {
	mu.RLock()
	defer mu.RUnlock()
	for _, secret := range registry {
		if strings.Contains(s, secret) {
			s = strings.ReplaceAll(s, secret, redacted)
		}
	}
	return s
}
