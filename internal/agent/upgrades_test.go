package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/SSNamahsos/Mihani-Code/internal/config"
	"github.com/SSNamahsos/Mihani-Code/internal/tools"
)

func TestRunToolBatchPreservesOrderAcrossParallelReads(t *testing.T) {
	root := t.TempDir()
	for i := 1; i <= 4; i++ {
		name := fmt.Sprintf("f%d.txt", i)
		if err := os.WriteFile(filepath.Join(root, name), []byte(fmt.Sprintf("content-%d\n", i)), 0644); err != nil {
			t.Fatal(err)
		}
	}
	a := &Agent{Root: root}
	calls := []toolCall{
		{ID: "c1", Name: tools.ToolReadFile, Input: map[string]any{"path": "f1.txt"}},
		{ID: "c2", Name: tools.ToolReadFile, Input: map[string]any{"path": "f2.txt"}},
		{ID: "c3", Name: tools.ToolReadFile, Input: map[string]any{"path": "f3.txt"}},
		{ID: "c4", Name: tools.ToolReadFile, Input: map[string]any{"path": "f4.txt"}},
	}
	var doneEvents int
	results, err := a.runToolBatch(context.Background(), calls, nil, func(ev Event) {
		if ev.Kind == "tool_done" {
			doneEvents++
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if doneEvents != 4 {
		t.Fatalf("expected 4 tool_done events, got %d", doneEvents)
	}
	for i := 1; i <= 4; i++ {
		want := fmt.Sprintf("content-%d", i)
		if !strings.Contains(results[i-1], want) {
			t.Fatalf("result[%d] = %q, want %q", i-1, results[i-1], want)
		}
	}
}

func TestSubagentRunsIsolatedReadOnlyTurn(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "readme.txt"), []byte("secret-architecture-note"), 0644); err != nil {
		t.Fatal(err)
	}

	var reqCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := reqCount.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		if n == 1 {
			// Verify subagent runs in plan mode (no write/edit/bash tools exposed).
			var body struct {
				Tools []struct {
					Function struct {
						Name string `json:"name"`
					} `json:"function"`
				} `json:"tools"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			for _, td := range body.Tools {
				switch td.Function.Name {
				case tools.ToolWriteFile, tools.ToolEditFile, tools.ToolMultiEdit, tools.ToolDeleteFile, tools.ToolBash, tools.ToolSubagent:
					t.Errorf("subagent should not expose %s", td.Function.Name)
				}
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Found readme.txt with architecture note.\"},\"finish_reason\":\"stop\"}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
		}
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer srv.Close()

	cfg := config.Config{
		CurrentProvider: "test",
		CurrentModel:    "test-model",
		MaxTokens:       1024,
		Providers: map[string]config.Provider{
			"test": {Type: "openai", BaseURL: srv.URL, Models: []string{"test-model"}},
		},
	}
	parent := &Agent{Cfg: cfg, Root: root, Client: srv.Client()}
	out, err := parent.runTool(context.Background(), tools.ToolSubagent, map[string]any{
		"prompt": "Find architecture notes",
		"focus":  ".",
	}, "sub1", nil, func(Event) {})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Found readme.txt") {
		t.Fatalf("unexpected subagent output: %q", out)
	}

	// Nested subagents must be blocked.
	nested := &Agent{Cfg: cfg, Root: root, subagentDepth: 1}
	nestedOut, _ := nested.runTool(context.Background(), tools.ToolSubagent, map[string]any{"prompt": "again"}, "sub2", nil, func(Event) {})
	if !strings.HasPrefix(nestedOut, "ERROR:") {
		t.Fatalf("expected nested subagent refusal, got %q", nestedOut)
	}
}

func TestCompactSmartSummarizesAndFallsBack(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"- Goal: refactor auth\\n- Changes: updated login.go\"},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	cfg := config.Config{
		CurrentProvider: "test",
		CurrentModel:    "test-model",
		MaxTokens:       1024,
		Providers: map[string]config.Provider{
			"test": {Type: "openai", BaseURL: srv.URL, Models: []string{"test-model"}},
		},
	}
	a := &Agent{Cfg: cfg, Client: srv.Client()}
	a.Restore([]map[string]any{
		{"role": "system", "content": "sys"},
		{"role": "user", "content": strings.Repeat("old user context ", 100)},
		{"role": "assistant", "content": strings.Repeat("old reply context ", 100)},
		{"role": "user", "content": "older follow-up"},
		{"role": "assistant", "content": "older answer"},
		{"role": "user", "content": "latest question"},
		{"role": "assistant", "content": "latest answer"},
	})
	report := a.CompactSmart(context.Background())
	if !strings.Contains(report, "smart compacted:") {
		t.Fatalf("expected smart compaction report, got %q", report)
	}
	foundSummary := false
	foundLatest := false
	for _, m := range a.History() {
		c, _ := m["content"].(string)
		if strings.Contains(c, "refactor auth") {
			foundSummary = true
		}
		if strings.Contains(c, "latest question") {
			foundLatest = true
		}
	}
	if !foundSummary || !foundLatest {
		t.Fatalf("history missing summary=%v or latest=%v: %+v", foundSummary, foundLatest, a.History())
	}
}

func TestRunToolEmitsFileChangeOnEdit(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "x.txt"), []byte("one\ntwo\n"), 0644); err != nil {
		t.Fatal(err)
	}
	a := &Agent{Root: root}
	var gotChange *tools.FileChange
	_, err := a.runTool(context.Background(), tools.ToolEditFile, map[string]any{
		"path":    "x.txt",
		"old_str": "two",
		"new_str": "two\nthree",
	}, "e1", func(string, map[string]any) bool { return true }, func(ev Event) {
		if ev.Kind == "tool_done" && ev.Change != nil {
			gotChange = ev.Change
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotChange == nil || gotChange.Path != "x.txt" || gotChange.Added != 1 || gotChange.Removed != 0 {
		t.Fatalf("unexpected FileChange: %+v", gotChange)
	}
}

func TestHidesMultiEditInReadOnlyModes(t *testing.T) {
	a := &Agent{mode: "plan"}
	if !a.hidesTool(tools.ToolMultiEdit) {
		t.Fatal("expected Mihani_Multi_Edit to be hidden in plan mode")
	}
	a.mode = "ask"
	if !a.hidesTool(tools.ToolMultiEdit) {
		t.Fatal("expected Mihani_Multi_Edit to be hidden in ask mode")
	}
	a.mode = "build"
	if a.hidesTool(tools.ToolMultiEdit) {
		t.Fatal("Mihani_Multi_Edit should be visible in build mode")
	}
}
