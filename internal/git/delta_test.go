package git

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// deltaRepo is a throwaway repository for incremental-diff tests,
// with the process chdir'd into it (the git helpers run in cwd).
type deltaRepo struct {
	t   *testing.T
	dir string
}

func newDeltaRepo(t *testing.T) *deltaRepo {
	t.Helper()
	hermeticGitEnv(t)
	dir := t.TempDir()
	t.Chdir(dir)
	r := &deltaRepo{t: t, dir: dir}
	r.git("init", "-q", "-b", "main")
	return r
}

func (r *deltaRepo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = r.dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r *deltaRepo) write(path string, lines ...string) {
	r.t.Helper()
	full := filepath.Join(r.dir, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

// commit stages everything and returns the new commit's SHA.
func (r *deltaRepo) commit(msg string) string {
	r.t.Helper()
	r.git("add", "-A")
	r.git("commit", "-q", "-m", msg)
	return r.git("rev-parse", "HEAD")
}

// tenLines returns "<prefix>1" … "<prefix>10".
func tenLines(prefix string) []string {
	var out []string
	for i := 1; i <= 10; i++ {
		out = append(out, prefix+string(rune('0'+i/10))+string(rune('0'+i%10)))
	}
	return out
}

func with(lines []string, n int, s string) []string {
	out := append([]string(nil), lines...)
	out[n-1] = s
	return out
}

// startPR creates main with base files, then the feature branch with a
// first PR commit changing line 3 of a.go. Returns that commit (the
// "already reviewed" point).
func startPR(r *deltaRepo) (reviewed string) {
	r.write("a.go", tenLines("a")...)
	r.write("b.go", tenLines("b")...)
	r.commit("base")
	r.git("checkout", "-q", "-b", "feature")
	r.write("a.go", with(tenLines("a"), 3, "pr change 3")...)
	return r.commit("pr 1")
}

func changed(t *testing.T, since string) map[string][]int {
	t.Helper()
	got, err := ChangedSince("main", "feature", since)
	if err != nil {
		t.Fatalf("ChangedSince: %v", err)
	}
	return got
}

func assertDelta(t *testing.T, got, want map[string][]int) {
	t.Helper()
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("delta = %v, want %v", got, want)
	}
}

func TestChangedSince_FollowUpCommit(t *testing.T) {
	r := newDeltaRepo(t)
	reviewed := startPR(r)
	a := with(tenLines("a"), 3, "pr change 3")
	r.write("a.go", with(a, 7, "pr change 7")...)
	r.commit("pr 2")

	// Line 3 was reviewed already; only line 7 is new.
	assertDelta(t, changed(t, reviewed), map[string][]int{"a.go": {7}})
}

// Merging the base branch into the PR brings in code the PR author did
// not write; it must not be reviewed as part of the PR.
func TestChangedSince_BaseMergeExcluded(t *testing.T) {
	r := newDeltaRepo(t)
	reviewed := startPR(r)

	r.git("checkout", "-q", "main")
	r.write("a.go", with(tenLines("a"), 9, "main change 9")...) // same file as the PR
	r.write("b.go", with(tenLines("b"), 2, "main change 2")...) // file the PR never touched
	r.write("m.go", "package m")                                // new file on main
	r.commit("main moves on")

	r.git("checkout", "-q", "feature")
	r.git("merge", "-q", "--no-edit", "main")

	t.Run("merge only: nothing new", func(t *testing.T) {
		assertDelta(t, changed(t, reviewed), nil)
	})

	a := with(with(tenLines("a"), 3, "pr change 3"), 9, "main change 9")
	r.write("a.go", with(a, 5, "pr change 5")...)
	r.commit("pr 2")

	t.Run("PR line kept, merged lines and files excluded", func(t *testing.T) {
		assertDelta(t, changed(t, reviewed), map[string][]int{"a.go": {5}})
	})
}

func TestChangedSince_NewFile(t *testing.T) {
	r := newDeltaRepo(t)
	reviewed := startPR(r)
	r.write("n.go", "one", "two", "three")
	r.commit("add n.go")

	assertDelta(t, changed(t, reviewed), map[string][]int{"n.go": {1, 2, 3}})
}

// A deleted file has no head side to comment on.
func TestChangedSince_DeletedFile(t *testing.T) {
	r := newDeltaRepo(t)
	reviewed := startPR(r)
	r.git("rm", "-q", "b.go")
	r.commit("delete b.go")

	assertDelta(t, changed(t, reviewed), nil)
}

func TestChangedSince_Rename(t *testing.T) {
	t.Run("pure rename: nothing new", func(t *testing.T) {
		r := newDeltaRepo(t)
		reviewed := startPR(r)
		r.git("mv", "b.go", "c.go")
		r.commit("rename")
		assertDelta(t, changed(t, reviewed), nil)
	})
	t.Run("rename with an edit: only the edited line", func(t *testing.T) {
		r := newDeltaRepo(t)
		reviewed := startPR(r)
		r.git("mv", "b.go", "c.go")
		r.write("c.go", with(tenLines("b"), 4, "edited after rename")...)
		r.commit("rename + edit")
		assertDelta(t, changed(t, reviewed), map[string][]int{"c.go": {4}})
	})
}

// Deleting lines is a change too (e.g. removing a check); it is
// anchored to the lines around the gap.
func TestChangedSince_PureDeletion(t *testing.T) {
	r := newDeltaRepo(t)
	r.write("a.go", tenLines("a")...)
	r.commit("base")
	r.git("checkout", "-q", "-b", "feature")
	pr := append(append(append([]string(nil), tenLines("a")[:5]...), "new 6", "new 7", "new 8"), tenLines("a")[5:]...)
	r.write("a.go", pr...)
	reviewed := r.commit("pr adds 3 lines after line 5")

	// Remove "new 7": head is a01..a05, new 6, new 8, a06..a10.
	r.write("a.go", append(append(append([]string(nil), tenLines("a")[:5]...), "new 6", "new 8"), tenLines("a")[5:]...)...)
	r.commit("drop new 7")

	assertDelta(t, changed(t, reviewed), map[string][]int{"a.go": {6, 7}})
}

func TestCheckSince(t *testing.T) {
	r := newDeltaRepo(t)
	reviewed := startPR(r)
	r.write("a.go", "rewritten")
	r.commit("pr 2")
	if err := CheckSince(reviewed, "feature"); err != nil {
		t.Errorf("ancestor: %v", err)
	}

	// Force-push / rebase: the reviewed commit is no longer in history.
	r.git("reset", "-q", "--hard", "main")
	r.write("a.go", "rebased")
	r.commit("rewritten history")
	if err := CheckSince(reviewed, "feature"); !errors.Is(err, ErrSinceNotAncestor) {
		t.Errorf("rewritten history: err = %v, want ErrSinceNotAncestor", err)
	}

	if err := CheckSince("0123456789abcdef0123456789abcdef01234567", "feature"); !errors.Is(err, ErrSinceMissing) {
		t.Errorf("unknown commit: err = %v, want ErrSinceMissing", err)
	}
}

func TestParseZeroContextDiff_Paths(t *testing.T) {
	diff := "diff --git a/x b/x\n--- a/x\n+++ /dev/null\n@@ -1,2 +0,0 @@\n-a\n-b\n" +
		"diff --git \"a/sp\\tc\" \"b/sp\\tc\"\n--- \"a/sp\\tc\"\n+++ \"b/sp\\tc\"\n@@ -1 +1,2 @@\n-a\n+b\n+c\n"
	got := parseZeroContextDiff(diff)
	if _, ok := got["x"]; ok {
		t.Error("deleted file must not have a head side")
	}
	if fc := got["sp\tc"]; fc == nil || !fc.added[1] || !fc.added[2] || len(fc.added) != 2 {
		t.Errorf("quoted path: %+v", got)
	}
}
