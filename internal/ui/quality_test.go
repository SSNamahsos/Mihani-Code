package ui

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SSNamahsos/Mihani-Code/internal/agent"
	"github.com/SSNamahsos/Mihani-Code/internal/config"
	"github.com/SSNamahsos/Mihani-Code/internal/session"
)

// The "New in ..." line on the home card must announce the release the binary
// is, i.e. the newest CHANGELOG entry.
func TestHomeNewsMatchesChangelog(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "CHANGELOG.md"))
	if err != nil {
		t.Fatal(err)
	}
	mm := regexp.MustCompile(`(?m)^## v(\d+\.\d+\.\d+)`).FindSubmatch(data)
	if mm == nil {
		t.Fatal("no release heading in CHANGELOG.md")
	}
	if homeNewsRelease != string(mm[1]) {
		t.Fatalf("home card says %q but the newest changelog entry is %q", homeNewsRelease, mm[1])
	}
	m := smokeModel(t, 120, 40)
	card := m.homeCard()
	if !strings.Contains(card, "New in "+homeNewsRelease) || strings.Contains(card, "New in 1.5") {
		t.Fatalf("home card is stale:\n%s", card)
	}
}

// Launching and quitting without saying anything must not leave an empty
// record behind for /resume to list.
func TestSaveSessionSkipsEmptyConversation(t *testing.T) {
	m := smokeModel(t, 100, 30)
	m.agent.Reset()
	m.saveSession()
	records, _ := session.List()
	for _, r := range records {
		if r.ID == m.sessionID {
			t.Fatal("an empty conversation was saved")
		}
	}
}

// Resuming a conversation returns to the model it was using, and the last model
// is remembered for the folder.
func TestRestoreSwitchesToSessionModel(t *testing.T) {
	m := smokeModel(t, 100, 30)
	m.cfg.CurrentModel = "DeepSeek-V4-Pro"
	rec := session.Record{
		ID: "r1", Workspace: m.root, Provider: config.BuiltinPrimary, Model: "step-3.7-flash",
		History: []map[string]any{{"role": "user", "content": "hi"}, {"role": "assistant", "content": "yo"}},
	}
	if !m.restore(rec) {
		t.Fatal("restore failed")
	}
	if m.cfg.CurrentModel != "step-3.7-flash" {
		t.Fatalf("model = %q, want the session's model", m.cfg.CurrentModel)
	}
	m.agent.Restore(rec.History)
	m.saveSession()
	_, model, ok := session.RecallModel(m.root)
	if !ok || model != "step-3.7-flash" {
		t.Fatalf("folder did not remember its model: %q %v", model, ok)
	}
}

// /resume shows one row for a conversation that was retried after a failure.
func TestResumeOverlayListsConversationOnce(t *testing.T) {
	m := smokeModel(t, 100, 30)
	const title = "make the site work"
	hist := func(replies int) []map[string]any {
		h := []map[string]any{{"role": "user", "content": title}}
		for i := 0; i < replies; i++ {
			h = append(h, map[string]any{"role": "assistant", "content": "ok"})
		}
		return h
	}
	for i, n := range []int{0, 1, 12} {
		if err := session.Save(session.Record{ID: "s" + string(rune('a'+i)), Workspace: m.root, Title: title, Provider: config.BuiltinPrimary, Model: "DeepSeek-V4-Pro", History: hist(n)}); err != nil {
			t.Fatal(err)
		}
	}
	_ = session.Save(session.Record{ID: "blank", Workspace: m.root})
	m.command("/resume")
	if m.overlay != "Resume conversation" || len(m.resumeRecords) != 1 {
		t.Fatalf("overlay=%q rows=%d, want 1 row", m.overlay, len(m.resumeRecords))
	}
	_ = agent.SoftRetryLimit
}

// The reconnect loop runs on a background goroutine, so it must report
// progress through events and never write the Model itself. Writing UI state
// from there raced with the UI loop (the overnight crash: Go aborts on a
// concurrent map access and dumps every goroutine). Run under -race.
func TestReconnectLoopLeavesModelAlone(t *testing.T) {
	isolatedUsageHome(t)
	orig := turnBackoffs
	turnBackoffs = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	defer func() { turnBackoffs = orig }()

	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls <= 2 {
			w.WriteHeader(502)
			_, _ = w.Write([]byte(`{"error":{"message":"bad gateway"}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer server.Close()

	a := &agent.Agent{Cfg: config.Config{CurrentProvider: "t", CurrentModel: "m", MaxTokens: 64,
		Providers: map[string]config.Provider{"t": {Type: "openai", BaseURL: server.URL + "/v1"}}}, Client: server.Client()}
	var kinds []string
	var mu sync.Mutex
	err := retryTurn(context.Background(), a, "hello", "build", nil,
		func(string, map[string]any) bool { return true },
		func(ev agent.Event) { mu.Lock(); kinds = append(kinds, ev.Kind); mu.Unlock() })
	if err != nil {
		t.Fatalf("turn should succeed after retries, got %v", err)
	}
	n := 0
	for _, k := range kinds {
		if k == "reconnecting" {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("want 2 reconnecting events, got %d (%v)", n, kinds)
	}
}

// Giving up wraps the error so the UI can say how many retries burned tokens.
func TestRetryExhaustionIsWrappedForTheUI(t *testing.T) {
	isolatedUsageHome(t)
	m := newTestModel(100, 40)
	m.finishTurn(resultMsg{err: &retriesExhausted{err: errors.New("provider returned 503"), retries: 9}})
	b := m.blocks[len(m.blocks)-1]
	if b.kind != blockError || !strings.Contains(b.content, "9 time(s)") {
		t.Fatalf("exhaustion should report the retry count, got %q", b.content)
	}
	if m.reconnectFailures != 0 {
		t.Fatal("reconnect counter must reset when the turn ends")
	}
}
