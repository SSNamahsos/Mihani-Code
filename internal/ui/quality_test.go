package ui

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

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
