package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestPathURIRoundTrip(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "my folder", "main.go")
	uri := PathToURI(p)
	if !strings.HasPrefix(uri, "file://") {
		t.Fatalf("PathToURI(%q) = %q", p, uri)
	}
	back := URIToPath(uri)
	if !strings.EqualFold(filepath.Clean(back), filepath.Clean(p)) {
		t.Fatalf("URIToPath(%q) = %q, want %q", uri, back, p)
	}
}

// TestHelperLSPServer is spawned as a subprocess by TestClientFullLSPProtocol
// when MIHANI_TEST_LSP_HELPER=1 is set. It speaks real JSON-RPC 2.0 LSP over
// stdio so tests exercise the full framing, handshake, notifications, and
// queries on every OS without requiring an external server installed.
func TestHelperLSPServer(t *testing.T) {
	if os.Getenv("MIHANI_TEST_LSP_HELPER") != "1" {
		return
	}
	br := bufio.NewReader(os.Stdin)
	writeMsg := func(v any) {
		b, _ := json.Marshal(v)
		_, _ = fmt.Fprintf(os.Stdout, "Content-Length: %d\r\n\r\n%s", len(b), b)
	}
	for {
		contentLen := -1
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				os.Exit(0)
			}
			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				break
			}
			if idx := strings.IndexByte(line, ':'); idx > 0 && strings.EqualFold(strings.TrimSpace(line[:idx]), "content-length") {
				contentLen, _ = strconv.Atoi(strings.TrimSpace(line[idx+1:]))
			}
		}
		if contentLen <= 0 {
			continue
		}
		body := make([]byte, contentLen)
		if _, err := io.ReadFull(br, body); err != nil {
			os.Exit(0)
		}
		var env rpcEnvelope
		if json.Unmarshal(body, &env) != nil {
			continue
		}
		switch env.Method {
		case "initialize":
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"id":      env.ID,
				"result":  map[string]any{"capabilities": map[string]any{"hoverProvider": true}},
			})
		case "initialized":
			// Exercise server->client request handling.
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"id":      999,
				"method":  "workspace/configuration",
				"params":  map[string]any{"items": []any{}},
			})
		case "textDocument/didSave":
			var p struct {
				TextDocument struct {
					URI string `json:"uri"`
				} `json:"textDocument"`
				Text string `json:"text"`
			}
			_ = json.Unmarshal(env.Params, &p)
			diags := []any{}
			if strings.Contains(p.Text, "BROKEN_TYPE") {
				diags = append(diags, map[string]any{
					"range":    map[string]any{"start": map[string]any{"line": 2, "character": 4}},
					"severity": 1,
					"source":   "mock-lsp",
					"message":  "cannot use string as int",
				})
			}
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"method":  "textDocument/publishDiagnostics",
				"params": map[string]any{
					"uri":         p.TextDocument.URI,
					"diagnostics": diags,
				},
			})
		case "textDocument/definition":
			var p struct {
				TextDocument struct {
					URI string `json:"uri"`
				} `json:"textDocument"`
			}
			_ = json.Unmarshal(env.Params, &p)
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"id":      env.ID,
				"result": []any{
					map[string]any{
						"uri":   p.TextDocument.URI,
						"range": map[string]any{"start": map[string]any{"line": 9, "character": 5}},
					},
				},
			})
		case "textDocument/hover":
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"id":      env.ID,
				"result": map[string]any{
					"contents": map[string]any{"kind": "markdown", "value": "```go\nfunc Compute(x int) int\n```"},
				},
			})
		case "textDocument/documentSymbol":
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"id":      env.ID,
				"result": []any{
					map[string]any{
						"name":  "Compute",
						"kind":  12,
						"range": map[string]any{"start": map[string]any{"line": 4}, "end": map[string]any{"line": 10}},
					},
				},
			})
		case "workspace/symbol":
			var p struct {
				Query string `json:"query"`
			}
			_ = json.Unmarshal(env.Params, &p)
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"id":      env.ID,
				"result": []any{
					map[string]any{
						"name": p.Query + "Handler",
						"kind": 12,
						"location": map[string]any{
							"uri":   PathToURI(filepath.Join(os.TempDir(), "handler.go")),
							"range": map[string]any{"start": map[string]any{"line": 14}},
						},
					},
				},
			})
		case "shutdown":
			writeMsg(map[string]any{"jsonrpc": "2.0", "id": env.ID, "result": nil})
		case "exit":
			os.Exit(0)
		}
	}
}

func TestClientFullLSPProtocol(t *testing.T) {
	dir := t.TempDir()
	goFile := filepath.Join(dir, "app.go")
	if err := os.WriteFile(goFile, []byte("package app\n\nvar x int = BROKEN_TYPE\n"), 0644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("MIHANI_TEST_LSP_HELPER", "1")
	spec := ServerSpec{
		Language: "go",
		Name:     "mock-lsp",
		Command:  os.Args[0],
		Args:     []string{"-test.run=TestHelperLSPServer"},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	cl, err := StartClient(ctx, spec, os.Args[0], dir)
	if err != nil {
		t.Fatalf("StartClient failed: %v", err)
	}
	defer cl.Close()

	// 1. Live diagnostics via didOpen + didSave + publishDiagnostics.
	diags, err := cl.Diagnostics(ctx, goFile, 3*time.Second)
	if err != nil {
		t.Fatalf("Diagnostics failed: %v", err)
	}
	if len(diags) != 1 || !strings.Contains(diags[0].Message, "cannot use string as int") || diags[0].Line != 3 {
		t.Fatalf("unexpected diagnostics: %+v", diags)
	}
	formatted := FormatDiagnostics(diags, dir, 10)
	if !strings.Contains(formatted, "app.go:3:5: error: cannot use string as int") {
		t.Fatalf("formatted diagnostics = %q", formatted)
	}

	// 2. Definition (1-based line 3 -> returned 0-based line 9 -> 1-based line 10).
	locs, err := cl.Definition(ctx, goFile, 3, 5)
	if err != nil || len(locs) != 1 || locs[0].Line != 10 || locs[0].Col != 6 {
		t.Fatalf("Definition = (%+v, %v)", locs, err)
	}

	// 3. Hover.
	hover, err := cl.Hover(ctx, goFile, 3, 5)
	if err != nil || !strings.Contains(hover, "func Compute(x int) int") {
		t.Fatalf("Hover = (%q, %v)", hover, err)
	}

	// 4. Document symbols.
	syms, err := cl.DocumentSymbols(ctx, goFile)
	if err != nil || len(syms) != 1 || syms[0].Name != "Compute" || syms[0].Line != 5 {
		t.Fatalf("DocumentSymbols = (%+v, %v)", syms, err)
	}

	// 5. Workspace symbols.
	wsyms, err := cl.WorkspaceSymbols(ctx, "Auth")
	if err != nil || len(wsyms) != 1 || wsyms[0].Name != "AuthHandler" || wsyms[0].Line != 15 {
		t.Fatalf("WorkspaceSymbols = (%+v, %v)", wsyms, err)
	}
}
