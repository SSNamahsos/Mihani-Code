package session

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

type Record struct {
	ID        string           `json:"id"`
	Workspace string           `json:"workspace"`
	Title     string           `json:"title,omitempty"`
	Provider  string           `json:"provider"`
	Model     string           `json:"model"`
	Mode      string           `json:"mode"`
	CreatedAt time.Time        `json:"created_at,omitempty"`
	UpdatedAt time.Time        `json:"updated_at"`
	History   []map[string]any `json:"history,omitempty"`
}

// ID returns the workspace-hash id kept for backward compatibility.
func ID(workspace string) string {
	sum := sha256.Sum256([]byte(workspace))
	return hex.EncodeToString(sum[:])[:16]
}

// NewID mints a fresh timestamped session id.
func NewID() string {
	now := time.Now().UTC()
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	return now.Format("20060102-150405") + "-" + hex.EncodeToString(rnd[:])
}

func dir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".mihani", "sessions"), nil
}

func Save(record Record) error {
	d, err := dir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(d, 0700); err != nil {
		return err
	}
	if record.ID == "" {
		record.ID = ID(record.Workspace)
	}
	if record.CreatedAt.IsZero() {
		if existing, err := Load(record.ID); err == nil {
			record.CreatedAt = existing.CreatedAt
			record.Title = firstNonEmpty(record.Title, existing.Title)
		}
		if record.CreatedAt.IsZero() {
			record.CreatedAt = time.Now().UTC()
		}
	}
	record.UpdatedAt = time.Now().UTC()
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(d, record.ID+".json"), data, 0600)
}

func Load(id string) (Record, error) {
	d, err := dir()
	if err != nil {
		return Record{}, err
	}
	data, err := os.ReadFile(filepath.Join(d, id+".json"))
	if err != nil {
		return Record{}, err
	}
	var record Record
	err = json.Unmarshal(data, &record)
	return record, err
}

// List returns every stored session ordered most-recent first.
func List() ([]Record, error) {
	d, err := dir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(d)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var records []Record
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		id := filepath.Base(entry.Name())
		record, err := Load(id[:len(id)-len(".json")])
		if err != nil {
			continue
		}
		records = append(records, record)
	}
	sort.Slice(records, func(i, j int) bool {
		return records[i].UpdatedAt.After(records[j].UpdatedAt)
	})
	return records, nil
}

// SameWorkspace reports whether two folder paths are the same folder. Windows
// paths are case-insensitive, and a terminal may open C:\WINDOWS\system32 one
// day and C:\Windows\System32 the next.
func SameWorkspace(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// hasAssistantReply reports whether the conversation got any answer at all.
func hasAssistantReply(history []map[string]any) bool {
	for _, msg := range history {
		if role, _ := msg["role"].(string); role == "assistant" {
			return true
		}
	}
	return false
}

// Resumable returns the conversations in a folder worth offering in /resume,
// newest first. It leaves out records with nothing to resume (no history, or a
// prompt that never got an answer) and collapses repeats: when the same first
// prompt was sent again after a failed attempt, only the newest, fullest copy
// is listed instead of one row per attempt.
func Resumable(workspace string) ([]Record, error) {
	records, err := List()
	if err != nil {
		return nil, err
	}
	var out []Record
	longest := map[string]int{} // title -> history length of the newer kept copy
	for _, r := range records {
		if !SameWorkspace(r.Workspace, workspace) || len(r.History) == 0 || !hasAssistantReply(r.History) {
			continue
		}
		if r.Title != "" {
			if n, seen := longest[r.Title]; seen && n >= len(r.History) {
				continue // a newer copy of this conversation already covers it
			}
			if len(r.History) > longest[r.Title] {
				longest[r.Title] = len(r.History)
			}
		}
		out = append(out, r)
	}
	return out, nil
}

// LatestForWorkspace returns the newest session in the workspace that has a
// conversation to continue (used by `mihani -c`).
func LatestForWorkspace(workspace string) (Record, error) {
	records, err := List()
	if err != nil {
		return Record{}, err
	}
	for _, r := range records {
		if SameWorkspace(r.Workspace, workspace) && len(r.History) > 0 {
			return r, nil
		}
	}
	return Record{}, fmt.Errorf("no previous session for this workspace")
}

// workspaceModelsPath is kept outside the sessions folder so List never reads
// it as a conversation.
func workspaceModelsPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".mihani", "workspace_models.json"), nil
}

type modelChoice struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

func workspaceKey(workspace string) string {
	key := filepath.Clean(workspace)
	if runtime.GOOS == "windows" {
		key = strings.ToLower(key)
	}
	return key
}

// RememberModel records the provider and model last used in a folder, so the
// next launch there starts on the same model.
func RememberModel(workspace, provider, model string) {
	if strings.TrimSpace(workspace) == "" || strings.TrimSpace(model) == "" {
		return
	}
	p, err := workspaceModelsPath()
	if err != nil {
		return
	}
	all := map[string]modelChoice{}
	if data, err := os.ReadFile(p); err == nil {
		_ = json.Unmarshal(data, &all)
	}
	key := workspaceKey(workspace)
	if all[key] == (modelChoice{Provider: provider, Model: model}) {
		return
	}
	all[key] = modelChoice{Provider: provider, Model: model}
	data, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return
	}
	if os.MkdirAll(filepath.Dir(p), 0700) == nil {
		_ = os.WriteFile(p, data, 0600)
	}
}

// RecallModel returns the provider and model last used in a folder. It falls
// back to the newest saved conversation there, so folders used before this
// was recorded still remember their model.
func RecallModel(workspace string) (provider, model string, ok bool) {
	if p, err := workspaceModelsPath(); err == nil {
		if data, err := os.ReadFile(p); err == nil {
			all := map[string]modelChoice{}
			if json.Unmarshal(data, &all) == nil {
				if c, found := all[workspaceKey(workspace)]; found && c.Model != "" {
					return c.Provider, c.Model, true
				}
			}
		}
	}
	records, err := List()
	if err != nil {
		return "", "", false
	}
	for _, r := range records {
		if SameWorkspace(r.Workspace, workspace) && r.Model != "" {
			return r.Provider, r.Model, true
		}
	}
	return "", "", false
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
