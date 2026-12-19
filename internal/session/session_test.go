package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// isolatedHome points the session store at a temp directory for the test.
func isolatedHome(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
}

func TestIDIsStable(t *testing.T) {
	if ID("C:\\project") != ID("C:\\project") {
		t.Fatal("session ID is not stable")
	}
}

func TestSaveLoadListAndLatest(t *testing.T) {
	isolatedHome(t)

	first := Record{ID: NewID(), Workspace: "ws-a", Title: "first task", Model: "m1", History: []map[string]any{{"role": "user", "content": "hi"}}}
	if err := Save(first); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	second := Record{ID: NewID(), Workspace: "ws-b", Title: "other workspace", Model: "m2"}
	if err := Save(second); err != nil {
		t.Fatal(err)
	}

	loaded, err := Load(first.ID)
	if err != nil || loaded.Title != "first task" || len(loaded.History) != 1 {
		t.Fatalf("load round-trip failed: %#v %v", loaded, err)
	}
	if loaded.CreatedAt.IsZero() || loaded.UpdatedAt.IsZero() {
		t.Fatal("timestamps were not populated")
	}

	records, err := List()
	if err != nil || len(records) != 2 {
		t.Fatalf("expected 2 records, got %d (%v)", len(records), err)
	}
	if records[0].ID != second.ID {
		t.Fatalf("list should be newest first, got %v then %v", records[0].ID, records[1].ID)
	}

	latest, err := LatestForWorkspace("ws-a")
	if err != nil || latest.ID != first.ID {
		t.Fatalf("latest-for-workspace mismatch: %#v %v", latest, err)
	}
	if _, err := LatestForWorkspace("missing"); err == nil {
		t.Fatal("expected error for unknown workspace")
	}

	dir, _ := dir()
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Fatalf("unexpected files in session dir: %d", len(entries))
	}
	_ = filepath.Separator
}

func conv(user string, replies int) []map[string]any {
	h := []map[string]any{{"role": "user", "content": user}}
	for i := 0; i < replies; i++ {
		h = append(h, map[string]any{"role": "assistant", "content": "ok"})
	}
	return h
}

func saveConv(t *testing.T, id, ws, title string, history []map[string]any) {
	t.Helper()
	if err := Save(Record{ID: id, Workspace: ws, Title: title, Model: "m-" + id, History: history}); err != nil {
		t.Fatal(err)
	}
}

// The same first prompt re-sent after failed attempts, plus empty records,
// must show up in /resume once.
func TestResumableListsEachConversationOnce(t *testing.T) {
	isolatedHome(t)
	ws := filepath.Join(t.TempDir(), "image provider")
	const title = "make this website work"
	saveConv(t, "a1", ws, title, conv(title, 0)) // failed attempt: never answered
	time.Sleep(5 * time.Millisecond)
	saveConv(t, "a2", ws, title, conv(title, 1)) // short retry
	time.Sleep(5 * time.Millisecond)
	saveConv(t, "a3", ws, title, conv(title, 30)) // the real conversation
	time.Sleep(5 * time.Millisecond)
	saveConv(t, "empty", ws, "", nil) // launched and quit
	saveConv(t, "other", filepath.Join(t.TempDir(), "elsewhere"), "x", conv("x", 2))

	got, err := Resumable(ws)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "a3" {
		ids := []string{}
		for _, r := range got {
			ids = append(ids, r.ID)
		}
		t.Fatalf("want only the full conversation a3, got %v", ids)
	}
}

// Two conversations that start the same way both stay when the older one is
// the longer, i.e. it is not a superseded retry.
func TestResumableKeepsLongerOlderConversation(t *testing.T) {
	isolatedHome(t)
	ws := filepath.Join(t.TempDir(), "proj")
	saveConv(t, "long", ws, "hi", conv("hi", 40))
	time.Sleep(5 * time.Millisecond)
	saveConv(t, "short", ws, "hi", conv("hi", 1))
	got, _ := Resumable(ws)
	if len(got) != 2 {
		t.Fatalf("want both conversations, got %d", len(got))
	}
}

func TestSaveKeepsCreatedAt(t *testing.T) {
	isolatedHome(t)
	ws := t.TempDir()
	saveConv(t, "s1", ws, "t", conv("t", 1))
	first, _ := Load("s1")
	time.Sleep(10 * time.Millisecond)
	saveConv(t, "s1", ws, "t", conv("t", 2))
	second, _ := Load("s1")
	if first.CreatedAt.IsZero() || !second.CreatedAt.Equal(first.CreatedAt) {
		t.Fatalf("CreatedAt changed on re-save: %v -> %v", first.CreatedAt, second.CreatedAt)
	}
}
