package ui

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/andreujuanc/prr/internal/git"
	"github.com/andreujuanc/prr/internal/state"
)

// gitRun runs git in dir with an isolated config, failing the test on error.
func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// Findings on files skipped from AI review (generated, large, binary)
// and on renamed files must anchor against the diff GitHub has for
// them: computeHashes keeps an anchor diff for every PR file, while the
// AI diffs still leave the skipped ones out.
func TestComputeHashes_AnchorDiffs(t *testing.T) {
	for k, v := range map[string]string{
		"GIT_AUTHOR_NAME": "T", "GIT_AUTHOR_EMAIL": "t@t", "GIT_COMMITTER_NAME": "T", "GIT_COMMITTER_EMAIL": "t@t",
		"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
	} {
		t.Setenv(k, v)
	}
	bare, work := t.TempDir(), t.TempDir()
	gitRun(t, bare, "init", "--bare")
	gitRun(t, work, "init")
	gitRun(t, work, "remote", "add", "origin", bare)
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(work, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var lines []string
	for i := 0; i < 20; i++ {
		lines = append(lines, "line")
	}
	old := strings.Join(lines, "\n") + "\n"
	write("a.go", "package a\n")
	write("old.txt", old)
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "-m", "base")
	gitRun(t, work, "branch", "-M", "main")
	gitRun(t, work, "push", "origin", "main")
	gitRun(t, work, "checkout", "-b", "feature")
	write("a.go", "package a\n\nvar x = 1\n")
	write("package-lock.json", "{\n  \"lockfileVersion\": 3\n}\n")
	gitRun(t, work, "mv", "old.txt", "new.txt")
	write("new.txt", "changed\n"+strings.Join(lines[1:], "\n")+"\n")
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "-m", "feature")
	gitRun(t, work, "push", "origin", "feature")
	t.Chdir(work)

	files := []git.PRFile{{Path: "a.go"}, {Path: "package-lock.json"}, {Path: "new.txt", PreviousPath: "old.txt"}}
	msg, ok := computeHashes("1", "main", "feature", files, true)().(DiffHashedMsg)
	if !ok || msg.Err != nil {
		t.Fatalf("computeHashes: %#v", msg)
	}
	if _, in := msg.RawDiffs["package-lock.json"]; in {
		t.Fatal("precondition: package-lock.json should be skipped from AI review")
	}
	for _, p := range []string{"a.go", "package-lock.json", "new.txt"} {
		if msg.AnchorDiffs[p] == "" {
			t.Errorf("no anchor diff for %s", p)
		}
	}
	if !strings.Contains(msg.AnchorDiffs["new.txt"], "rename from old.txt") {
		t.Errorf("renamed file anchors on its all-added diff:\n%s", msg.AnchorDiffs["new.txt"])
	}

	m := newTestModel(t)
	m.anchorDiffs = msg.AnchorDiffs
	m.reviewFindings = []state.ReviewFinding{
		{Severity: "high", Title: "lock", File: "package-lock.json", Line: 2},
		{Severity: "high", Title: "renamed, edited", File: "new.txt", Line: 1},
		{Severity: "high", Title: "renamed, untouched", File: "new.txt", Line: 15},
	}
	plan := m.newBatchReviewModal().plan
	var inline []string
	for _, f := range plan.Inline {
		inline = append(inline, f.Title)
	}
	if got := strings.Join(inline, ","); got != "lock,renamed, edited" {
		t.Errorf("inline = %q, want the skipped file's and the renamed file's edited line only", got)
	}
}

// In the TUI default flow synthesis is skipped: the Review tab shows
// DeepFindings and Review.Structured is nil. Enter on the batch modal
// must post the findings it shows, not silently nothing.
func TestBatchReview_PostsModalFindings(t *testing.T) {
	m := newTestModel(t)
	m.reviewState.Review = nil
	m.anchorDiffs = map[string]string{"cmd/main.go": "@@ -0,0 +1,2 @@\n+package main\n+func main() {}\n"}
	m.reviewFindings = []state.ReviewFinding{
		{Severity: "high", Title: "inline", File: "cmd/main.go", Line: 2},
		{Severity: "medium", Title: "general"},
	}
	m.confirmOverlay = m.newBatchReviewModal()
	modal := m.confirmOverlay
	if len(modal.plan.Inline) != 1 || len(modal.plan.General) != 1 {
		t.Fatalf("plan = %+v, want 1 inline + 1 general", modal.plan)
	}
	if m.executeConfirmAction() == nil {
		t.Fatal("Enter posts nothing without a synthesized review")
	}
	sr := m.batchReviewOutput(modal.findings)
	if len(sr.Findings) != 2 {
		t.Errorf("posted %d findings, want the modal's 2", len(sr.Findings))
	}

	// With synthesis, its summary and questions ride along, but the
	// findings are still the ones the modal showed.
	m.reviewState.Review = &state.AIReview{Structured: &state.ReviewOutput{
		Summary:            "sum",
		QuestionsForAuthor: []string{"why?"},
		Findings:           []state.ReviewFinding{{Title: "stale"}},
	}}
	sr = m.batchReviewOutput(modal.findings)
	if sr.Summary != "sum" || len(sr.QuestionsForAuthor) != 1 || len(sr.Findings) != 2 || sr.Findings[0].Title != "inline" {
		t.Errorf("batch review output = %+v", sr)
	}
	if m.reviewState.Review.Structured.Findings[0].Title != "stale" {
		t.Error("building the output must not modify the stored review")
	}
}
