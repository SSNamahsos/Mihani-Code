package gitx

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Worktree describes an isolated Git worktree created for a subagent.
type Worktree struct {
	Path   string
	Branch string
	Dirty  bool
}

var safeSlugRe = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

// RepoRoot resolves the top-level Git repository root containing dir.
func RepoRoot(ctx context.Context, dir string) (string, error) {
	out, err := Run(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	return filepath.Clean(strings.TrimSpace(out)), nil
}

// CreateWorktree creates a new isolated Git worktree under
// <repoRoot>/.mihani/worktrees/<slug>-<ts> on a fresh branch
// mihani-agent/<slug>-<ts> starting from HEAD.
func CreateWorktree(ctx context.Context, dir, name string) (Worktree, error) {
	repoRoot, err := RepoRoot(ctx, dir)
	if err != nil {
		return Worktree{}, fmt.Errorf("not inside a git repository: %w", err)
	}
	slug := strings.ToLower(strings.TrimSpace(safeSlugRe.ReplaceAllString(name, "-")))
	slug = strings.Trim(slug, "-_")
	if slug == "" {
		slug = "worker"
	}
	if len(slug) > 24 {
		slug = slug[:24]
	}
	stamp := time.Now().Format("150405") + fmt.Sprintf("-%03d", time.Now().Nanosecond()/1_000_000)
	id := slug + "-" + stamp
	branch := "mihani-agent/" + id
	wtDir := filepath.Join(repoRoot, ".mihani", "worktrees", id)

	if err := os.MkdirAll(filepath.Dir(wtDir), 0755); err != nil {
		return Worktree{}, err
	}
	ensureGitExclude(ctx, repoRoot, ".mihani/worktrees/")

	if out, err := Run(ctx, repoRoot, "worktree", "add", "-b", branch, wtDir, "HEAD"); err != nil {
		return Worktree{}, fmt.Errorf("create worktree: %v (%s)", err, out)
	}
	return Worktree{Path: wtDir, Branch: branch}, nil
}

// WorktreeSummary reports whether a worktree has modifications (including
// untracked files) plus a concise status and diff excerpt.
func WorktreeSummary(ctx context.Context, wtPath string) (changed bool, status string, diff string) {
	st, err := Run(ctx, wtPath, "status", "--porcelain")
	if err != nil || strings.TrimSpace(st) == "" {
		return false, "", ""
	}
	stat, _ := Run(ctx, wtPath, "diff", "--stat")
	fullDiff, _ := Run(ctx, wtPath, "diff", "--", ".")
	summary := strings.TrimSpace(st)
	if stat != "" {
		summary += "\n\n" + stat
	}
	return true, summary, fullDiff
}

// RemoveWorktree forcefully removes a subagent worktree directory and deletes
// its temporary branch.
func RemoveWorktree(ctx context.Context, dir string, wt Worktree) error {
	repoRoot, err := RepoRoot(ctx, dir)
	if err != nil {
		repoRoot = dir
	}
	if wt.Path != "" {
		_, _ = Run(ctx, repoRoot, "worktree", "remove", "--force", wt.Path)
		_ = os.RemoveAll(wt.Path)
	}
	_, _ = Run(ctx, repoRoot, "worktree", "prune")
	if strings.HasPrefix(wt.Branch, "mihani-agent/") {
		_, _ = Run(ctx, repoRoot, "branch", "-D", wt.Branch)
	}
	return nil
}

// ListMihaniWorktrees returns all active worktrees managed under .mihani/worktrees.
func ListMihaniWorktrees(ctx context.Context, dir string) ([]Worktree, error) {
	repoRoot, err := RepoRoot(ctx, dir)
	if err != nil {
		return nil, err
	}
	out, err := Run(ctx, repoRoot, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var result []Worktree
	var cur Worktree
	flush := func() {
		if cur.Path == "" {
			return
		}
		slashed := filepath.ToSlash(cur.Path)
		if strings.Contains(slashed, "/.mihani/worktrees/") || strings.HasPrefix(cur.Branch, "mihani-agent/") {
			changed, _, _ := WorktreeSummary(ctx, cur.Path)
			cur.Dirty = changed
			result = append(result, cur)
		}
		cur = Worktree{}
	}
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			flush()
			continue
		}
		if strings.HasPrefix(line, "worktree ") {
			flush()
			cur.Path = filepath.Clean(strings.TrimSpace(strings.TrimPrefix(line, "worktree ")))
		} else if strings.HasPrefix(line, "branch ") {
			b := strings.TrimSpace(strings.TrimPrefix(line, "branch "))
			b = strings.TrimPrefix(b, "refs/heads/")
			cur.Branch = b
		}
	}
	flush()
	return result, nil
}

func ensureGitExclude(ctx context.Context, repoRoot, pattern string) {
	gitDir, err := Run(ctx, repoRoot, "rev-parse", "--git-common-dir")
	if err != nil || gitDir == "" {
		return
	}
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(repoRoot, gitDir)
	}
	excludePath := filepath.Join(gitDir, "info", "exclude")
	data, _ := os.ReadFile(excludePath)
	if strings.Contains(string(data), pattern) {
		return
	}
	_ = os.MkdirAll(filepath.Dir(excludePath), 0755)
	f, err := os.OpenFile(excludePath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return
	}
	defer f.Close()
	if len(data) > 0 && data[len(data)-1] != '\n' {
		_, _ = f.WriteString("\n")
	}
	_, _ = f.WriteString(pattern + "\n")
}
