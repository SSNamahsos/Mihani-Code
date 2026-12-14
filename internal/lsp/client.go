package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Diagnostic represents one LSP diagnostic item (error/warning/info).
type Diagnostic struct {
	File     string
	Line     int // 1-based
	Col      int // 1-based
	Severity int // 1=Error, 2=Warning, 3=Info, 4=Hint
	Source   string
	Message  string
}

// Location represents a 1-based file/line/column target returned by
// definition or references queries.
type Location struct {
	File string
	Line int // 1-based
	Col  int // 1-based
}

// Symbol represents a document or workspace symbol.
type Symbol struct {
	Name      string
	Kind      string
	Container string
	File      string
	Line      int // 1-based
	EndLine   int // 1-based
}

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	result json.RawMessage
	err    error
}

// Client speaks JSON-RPC 2.0 LSP over stdio to a single language server process.
type Client struct {
	spec    ServerSpec
	root    string
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	writeMu sync.Mutex

	nextID  atomic.Int64
	pendMu  sync.Mutex
	pending map[int64]chan rpcResponse

	docMu    sync.Mutex
	docs     map[string]*openDoc // uri -> open doc state
	diagMu   sync.Mutex
	diags    map[string][]Diagnostic // normalized URI -> latest diagnostics
	diagSeq  map[string]int64        // bumped on each publishDiagnostics
	diagWait map[string][]chan struct{}

	closed atomic.Bool
	done   chan struct{}
}

type openDoc struct {
	version int
	content string
}

// StartClient launches an LSP server process and completes the initialize /
// initialized handshake.
func StartClient(ctx context.Context, spec ServerSpec, binPath, root string) (*Client, error) {
	if binPath == "" {
		binPath = spec.Command
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		absRoot = root
	}
	cmd := exec.Command(binPath, spec.Args...)
	cmd.Dir = absRoot
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("lsp %s stdin: %w", spec.Name, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("lsp %s stdout: %w", spec.Name, err)
	}
	cmd.Stderr = io.Discard

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start lsp %s: %w", spec.Name, err)
	}

	c := &Client{
		spec:     spec,
		root:     absRoot,
		cmd:      cmd,
		stdin:    stdin,
		pending:  map[int64]chan rpcResponse{},
		docs:     map[string]*openDoc{},
		diags:    map[string][]Diagnostic{},
		diagSeq:  map[string]int64{},
		diagWait: map[string][]chan struct{}{},
		done:     make(chan struct{}),
	}
	go c.readLoop(stdout)

	initCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()

	rootURI := PathToURI(absRoot)
	params := map[string]any{
		"processId": os.Getpid(),
		"rootUri":   rootURI,
		"rootPath":  absRoot,
		"workspaceFolders": []map[string]any{
			{"uri": rootURI, "name": filepath.Base(absRoot)},
		},
		"capabilities": map[string]any{
			"textDocument": map[string]any{
				"synchronization": map[string]any{
					"didSave": true,
				},
				"hover": map[string]any{
					"contentFormat": []string{"markdown", "plaintext"},
				},
				"definition": map[string]any{},
				"references": map[string]any{},
				"documentSymbol": map[string]any{
					"hierarchicalDocumentSymbolSupport": true,
				},
				"publishDiagnostics": map[string]any{},
			},
			"workspace": map[string]any{
				"symbol":           map[string]any{},
				"workspaceFolders": true,
			},
		},
	}
	if _, err := c.call(initCtx, "initialize", params); err != nil {
		c.Close()
		return nil, fmt.Errorf("lsp %s initialize: %w", spec.Name, err)
	}
	_ = c.notify("initialized", map[string]any{})
	return c, nil
}

// Close shuts down the language server gracefully and terminates the process.
func (c *Client) Close() {
	if !c.closed.CompareAndSwap(false, true) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	_, _ = c.call(ctx, "shutdown", nil)
	cancel()
	_ = c.notify("exit", nil)
	_ = c.stdin.Close()

	select {
	case <-c.done:
	case <-time.After(1 * time.Second):
		if c.cmd != nil && c.cmd.Process != nil {
			_ = c.cmd.Process.Kill()
		}
	}
	if c.cmd != nil {
		_ = c.cmd.Wait()
	}
}

func (c *Client) Alive() bool {
	if c.closed.Load() {
		return false
	}
	select {
	case <-c.done:
		return false
	default:
		return true
	}
}

func (c *Client) sendJSON(v any) error {
	payload, err := json.Marshal(v)
	if err != nil {
		return err
	}
	header := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(payload))
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if _, err := io.WriteString(c.stdin, header); err != nil {
		return err
	}
	_, err = c.stdin.Write(payload)
	return err
}

func (c *Client) notify(method string, params any) error {
	return c.sendJSON(map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	})
}

func (c *Client) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if !c.Alive() {
		return nil, errors.New("lsp server is not running")
	}
	id := c.nextID.Add(1)
	ch := make(chan rpcResponse, 1)
	c.pendMu.Lock()
	c.pending[id] = ch
	c.pendMu.Unlock()

	err := c.sendJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		c.pendMu.Lock()
		delete(c.pending, id)
		c.pendMu.Unlock()
		return nil, err
	}

	select {
	case resp := <-ch:
		return resp.result, resp.err
	case <-c.done:
		return nil, errors.New("lsp server exited")
	case <-ctx.Done():
		c.pendMu.Lock()
		delete(c.pending, id)
		c.pendMu.Unlock()
		return nil, ctx.Err()
	}
}

func (c *Client) readLoop(r io.Reader) {
	defer func() {
		close(c.done)
		c.pendMu.Lock()
		for id, ch := range c.pending {
			ch <- rpcResponse{err: errors.New("lsp server closed")}
			delete(c.pending, id)
		}
		c.pendMu.Unlock()
	}()

	br := bufio.NewReader(r)
	for {
		contentLen := -1
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				break
			}
			if idx := strings.IndexByte(line, ':'); idx > 0 {
				k := strings.ToLower(strings.TrimSpace(line[:idx]))
				v := strings.TrimSpace(line[idx+1:])
				if k == "content-length" {
					if n, nerr := strconv.Atoi(v); nerr == nil {
						contentLen = n
					}
				}
			}
		}
		if contentLen <= 0 || contentLen > 32*1024*1024 {
			continue
		}
		body := make([]byte, contentLen)
		if _, err := io.ReadFull(br, body); err != nil {
			return
		}
		var env rpcEnvelope
		if err := json.Unmarshal(body, &env); err != nil {
			continue
		}
		// 1. Response to one of our requests (Method == "" && len(ID) > 0).
		if env.Method == "" && len(env.ID) > 0 {
			var id int64
			if json.Unmarshal(env.ID, &id) == nil {
				c.pendMu.Lock()
				ch := c.pending[id]
				delete(c.pending, id)
				c.pendMu.Unlock()
				if ch != nil {
					var rerr error
					if env.Error != nil {
						rerr = fmt.Errorf("lsp error (%d): %s", env.Error.Code, env.Error.Message)
					}
					ch <- rpcResponse{result: env.Result, err: rerr}
				}
			}
			continue
		}
		// 2. Server-to-client request (has both Method and ID): answer cleanly
		// so strict servers (gopls, pyright, tsserver) never stall.
		if env.Method != "" && len(env.ID) > 0 {
			var res any
			if env.Method == "workspace/configuration" {
				res = []any{map[string]any{}}
			}
			_ = c.sendJSON(map[string]any{
				"jsonrpc": "2.0",
				"id":      env.ID,
				"result":  res,
			})
			continue
		}
		// 3. Server notification.
		if env.Method == "textDocument/publishDiagnostics" {
			c.handlePublishDiagnostics(env.Params)
		}
	}
}

func (c *Client) handlePublishDiagnostics(raw json.RawMessage) {
	var payload struct {
		URI         string `json:"uri"`
		Diagnostics []struct {
			Range struct {
				Start struct {
					Line      int `json:"line"`
					Character int `json:"character"`
				} `json:"start"`
			} `json:"range"`
			Severity int    `json:"severity"`
			Source   string `json:"source"`
			Message  string `json:"message"`
		} `json:"diagnostics"`
	}
	if json.Unmarshal(raw, &payload) != nil || payload.URI == "" {
		return
	}
	key := normalizeURIKey(payload.URI)
	file := URIToPath(payload.URI)
	out := make([]Diagnostic, 0, len(payload.Diagnostics))
	for _, d := range payload.Diagnostics {
		sev := d.Severity
		if sev == 0 {
			sev = 1
		}
		out = append(out, Diagnostic{
			File:     file,
			Line:     d.Range.Start.Line + 1,
			Col:      d.Range.Start.Character + 1,
			Severity: sev,
			Source:   d.Source,
			Message:  strings.TrimSpace(d.Message),
		})
	}
	c.diagMu.Lock()
	c.diags[key] = out
	c.diagSeq[key]++
	waiters := c.diagWait[key]
	delete(c.diagWait, key)
	c.diagMu.Unlock()
	for _, ch := range waiters {
		close(ch)
	}
}

// SyncFile opens or updates a file in the language server from disk and sends
// didSave so diagnostic engines analyze the latest contents.
func (c *Client) SyncFile(filePath string, saved bool) (string, int64, error) {
	abs, err := filepath.Abs(filePath)
	if err != nil {
		return "", 0, err
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return "", 0, err
	}
	content := string(data)
	uri := PathToURI(abs)
	key := normalizeURIKey(uri)

	c.diagMu.Lock()
	seqBefore := c.diagSeq[key]
	c.diagMu.Unlock()

	c.docMu.Lock()
	defer c.docMu.Unlock()
	if doc, ok := c.docs[key]; ok {
		if doc.content != content {
			doc.version++
			doc.content = content
			_ = c.notify("textDocument/didChange", map[string]any{
				"textDocument":   map[string]any{"uri": uri, "version": doc.version},
				"contentChanges": []map[string]any{{"text": content}},
			})
		}
		if saved {
			_ = c.notify("textDocument/didSave", map[string]any{
				"textDocument": map[string]any{"uri": uri},
				"text":         content,
			})
		}
		return uri, seqBefore, nil
	}

	langID := LanguageForFile(abs)
	if langID == "" {
		langID = c.spec.Language
	}
	c.docs[key] = &openDoc{version: 1, content: content}
	_ = c.notify("textDocument/didOpen", map[string]any{
		"textDocument": map[string]any{
			"uri":        uri,
			"languageId": langID,
			"version":    1,
			"text":       content,
		},
	})
	if saved {
		_ = c.notify("textDocument/didSave", map[string]any{
			"textDocument": map[string]any{"uri": uri},
			"text":         content,
		})
	}
	return uri, seqBefore, nil
}

// Diagnostics syncs filePath with the server, waits up to wait for fresh
// publishDiagnostics, and returns the latest diagnostics for that file.
func (c *Client) Diagnostics(ctx context.Context, filePath string, wait time.Duration) ([]Diagnostic, error) {
	uri, seqBefore, err := c.SyncFile(filePath, true)
	if err != nil {
		return nil, err
	}
	key := normalizeURIKey(uri)

	c.diagMu.Lock()
	if c.diagSeq[key] > seqBefore {
		out := append([]Diagnostic(nil), c.diags[key]...)
		c.diagMu.Unlock()
		return out, nil
	}
	ch := make(chan struct{})
	c.diagWait[key] = append(c.diagWait[key], ch)
	c.diagMu.Unlock()

	if wait <= 0 {
		wait = 1200 * time.Millisecond
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C:
	case <-ctx.Done():
	case <-c.done:
	}

	c.diagMu.Lock()
	out := append([]Diagnostic(nil), c.diags[key]...)
	c.diagMu.Unlock()
	return out, nil
}

// Definition queries textDocument/definition at 1-based line, col.
func (c *Client) Definition(ctx context.Context, filePath string, line, col int) ([]Location, error) {
	uri, _, err := c.SyncFile(filePath, false)
	if err != nil {
		return nil, err
	}
	raw, err := c.call(ctx, "textDocument/definition", textDocPosition(uri, line, col))
	if err != nil {
		return nil, err
	}
	return parseLocations(raw), nil
}

// References queries textDocument/references at 1-based line, col.
func (c *Client) References(ctx context.Context, filePath string, line, col int) ([]Location, error) {
	uri, _, err := c.SyncFile(filePath, false)
	if err != nil {
		return nil, err
	}
	params := textDocPosition(uri, line, col)
	params["context"] = map[string]any{"includeDeclaration": true}
	raw, err := c.call(ctx, "textDocument/references", params)
	if err != nil {
		return nil, err
	}
	return parseLocations(raw), nil
}

// Hover queries textDocument/hover at 1-based line, col.
func (c *Client) Hover(ctx context.Context, filePath string, line, col int) (string, error) {
	uri, _, err := c.SyncFile(filePath, false)
	if err != nil {
		return "", err
	}
	raw, err := c.call(ctx, "textDocument/hover", textDocPosition(uri, line, col))
	if err != nil {
		return "", err
	}
	return parseHover(raw), nil
}

// DocumentSymbols queries textDocument/documentSymbol for filePath.
func (c *Client) DocumentSymbols(ctx context.Context, filePath string) ([]Symbol, error) {
	uri, _, err := c.SyncFile(filePath, false)
	if err != nil {
		return nil, err
	}
	raw, err := c.call(ctx, "textDocument/documentSymbol", map[string]any{
		"textDocument": map[string]any{"uri": uri},
	})
	if err != nil {
		return nil, err
	}
	return parseSymbols(raw, filePath), nil
}

// WorkspaceSymbols queries workspace/symbol for query.
func (c *Client) WorkspaceSymbols(ctx context.Context, query string) ([]Symbol, error) {
	raw, err := c.call(ctx, "workspace/symbol", map[string]any{"query": query})
	if err != nil {
		return nil, err
	}
	return parseSymbols(raw, ""), nil
}

func textDocPosition(uri string, line, col int) map[string]any {
	if line < 1 {
		line = 1
	}
	if col < 1 {
		col = 1
	}
	return map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"position":     map[string]any{"line": line - 1, "character": col - 1},
	}
}

// PathToURI converts a local filesystem path into a canonical file:// URI.
func PathToURI(p string) string {
	abs, err := filepath.Abs(p)
	if err == nil {
		p = abs
	}
	slashed := filepath.ToSlash(p)
	if runtime.GOOS == "windows" && len(slashed) >= 2 && slashed[1] == ':' {
		slashed = "/" + strings.ToUpper(slashed[:1]) + slashed[1:]
	}
	u := url.URL{Scheme: "file", Path: slashed}
	return u.String()
}

// URIToPath converts an LSP file:// URI back into a local OS path.
func URIToPath(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "file" {
		return raw
	}
	p := u.Path
	if unesc, uerr := url.PathUnescape(p); uerr == nil {
		p = unesc
	}
	if runtime.GOOS == "windows" && len(p) >= 3 && p[0] == '/' && p[2] == ':' {
		p = p[1:]
	}
	return filepath.Clean(filepath.FromSlash(p))
}

func normalizeURIKey(uri string) string {
	p := URIToPath(uri)
	if runtime.GOOS == "windows" {
		return strings.ToLower(p)
	}
	return p
}

func parseLocations(raw json.RawMessage) []Location {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	type pos struct {
		Line      int `json:"line"`
		Character int `json:"character"`
	}
	type rng struct {
		Start pos `json:"start"`
	}
	type rawLoc struct {
		URI                  string `json:"uri"`
		Range                rng    `json:"range"`
		TargetURI            string `json:"targetUri"`
		TargetSelectionRange rng    `json:"targetSelectionRange"`
		TargetRange          rng    `json:"targetRange"`
	}
	convert := func(rl rawLoc) (Location, bool) {
		if rl.URI != "" {
			return Location{File: URIToPath(rl.URI), Line: rl.Range.Start.Line + 1, Col: rl.Range.Start.Character + 1}, true
		}
		if rl.TargetURI != "" {
			r := rl.TargetSelectionRange
			if r.Start.Line == 0 && r.Start.Character == 0 && rl.TargetRange.Start.Line > 0 {
				r = rl.TargetRange
			}
			return Location{File: URIToPath(rl.TargetURI), Line: r.Start.Line + 1, Col: r.Start.Character + 1}, true
		}
		return Location{}, false
	}
	var list []rawLoc
	if json.Unmarshal(raw, &list) == nil {
		out := make([]Location, 0, len(list))
		for _, item := range list {
			if loc, ok := convert(item); ok {
				out = append(out, loc)
			}
		}
		return out
	}
	var single rawLoc
	if json.Unmarshal(raw, &single) == nil {
		if loc, ok := convert(single); ok {
			return []Location{loc}
		}
	}
	return nil
}

func parseHover(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var payload struct {
		Contents json.RawMessage `json:"contents"`
	}
	if json.Unmarshal(raw, &payload) != nil || len(payload.Contents) == 0 {
		return ""
	}
	var str string
	if json.Unmarshal(payload.Contents, &str) == nil {
		return strings.TrimSpace(str)
	}
	var markup struct {
		Value string `json:"value"`
	}
	if json.Unmarshal(payload.Contents, &markup) == nil && markup.Value != "" {
		return strings.TrimSpace(markup.Value)
	}
	var arr []json.RawMessage
	if json.Unmarshal(payload.Contents, &arr) == nil {
		var parts []string
		for _, item := range arr {
			var s string
			if json.Unmarshal(item, &s) == nil && strings.TrimSpace(s) != "" {
				parts = append(parts, strings.TrimSpace(s))
				continue
			}
			var m struct {
				Language string `json:"language"`
				Value    string `json:"value"`
			}
			if json.Unmarshal(item, &m) == nil && strings.TrimSpace(m.Value) != "" {
				parts = append(parts, strings.TrimSpace(m.Value))
			}
		}
		return strings.Join(parts, "\n\n")
	}
	return ""
}

func parseSymbols(raw json.RawMessage, defaultFile string) []Symbol {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	type pos struct {
		Line int `json:"line"`
	}
	type rng struct {
		Start pos `json:"start"`
		End   pos `json:"end"`
	}
	type rawSym struct {
		Name          string   `json:"name"`
		Kind          int      `json:"kind"`
		ContainerName string   `json:"containerName"`
		Range         rng      `json:"range"`
		Children      []rawSym `json:"children"`
		Location      *struct {
			URI   string `json:"uri"`
			Range rng    `json:"range"`
		} `json:"location"`
	}
	var list []rawSym
	if json.Unmarshal(raw, &list) != nil {
		return nil
	}
	var out []Symbol
	var walk func(items []rawSym, parent string)
	walk = func(items []rawSym, parent string) {
		for _, it := range items {
			if it.Name == "" {
				continue
			}
			sym := Symbol{
				Name:      it.Name,
				Kind:      symbolKindName(it.Kind),
				Container: it.ContainerName,
				File:      defaultFile,
				Line:      it.Range.Start.Line + 1,
				EndLine:   it.Range.End.Line + 1,
			}
			if sym.Container == "" {
				sym.Container = parent
			}
			if it.Location != nil {
				if it.Location.URI != "" {
					sym.File = URIToPath(it.Location.URI)
				}
				sym.Line = it.Location.Range.Start.Line + 1
				sym.EndLine = it.Location.Range.End.Line + 1
			}
			out = append(out, sym)
			if len(it.Children) > 0 {
				walk(it.Children, it.Name)
			}
		}
	}
	walk(list, "")
	return out
}

func symbolKindName(k int) string {
	switch k {
	case 1:
		return "file"
	case 2:
		return "module"
	case 3:
		return "namespace"
	case 4:
		return "package"
	case 5:
		return "class"
	case 6:
		return "method"
	case 7:
		return "property"
	case 8:
		return "field"
	case 9:
		return "constructor"
	case 10:
		return "enum"
	case 11:
		return "interface"
	case 12:
		return "func"
	case 13:
		return "var"
	case 14:
		return "const"
	case 23:
		return "struct"
	case 26:
		return "type"
	default:
		return "symbol"
	}
}
