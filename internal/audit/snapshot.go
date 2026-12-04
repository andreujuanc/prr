package audit

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/andreujuanc/prr/internal/git"
	"github.com/andreujuanc/prr/internal/state"
)

const snapshotFile = "audit-snapshot.json"

// snapshotDir returns the directory holding the audit snapshot:
// <git dir>/pr-tui. The git dir is resolved via git so this also works
// in a linked worktree, where <repoRoot>/.git is a file; outside a git
// repo it falls back to <repoRoot>/.git.
func snapshotDir(repoRoot string) string {
	gitDir, err := git.GitDir(repoRoot)
	if err != nil || gitDir == "" {
		gitDir = filepath.Join(repoRoot, ".git")
	}
	return filepath.Join(gitDir, "pr-tui")
}

// SaveSnapshot persists current findings as the "last audit" baseline.
// Stored in <git dir>/pr-tui/audit-snapshot.json
func SaveSnapshot(repoRoot string, findings []state.DeepFinding) error {
	dir := snapshotDir(repoRoot)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(findings, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, snapshotFile), data, 0o644)
}

// LoadSnapshot loads the previous audit's findings snapshot.
// Returns nil slice (not error) if no previous snapshot exists.
func LoadSnapshot(repoRoot string) ([]state.DeepFinding, error) {
	path := filepath.Join(snapshotDir(repoRoot), snapshotFile)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var findings []state.DeepFinding
	if err := json.Unmarshal(data, &findings); err != nil {
		return nil, err
	}
	return findings, nil
}
