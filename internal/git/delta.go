package git

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strconv"
	"strings"
)

// Incremental review: which lines of a PR changed since an earlier
// reviewed commit.
//
// The lines to review are those that are BOTH part of the PR diff
// (merge-base(base, head)..head, what a full review covers) AND changed
// in since..head. The intersection drops code that reached the PR by
// merging the base branch into it: those lines are in since..head but
// not in the PR diff. All line numbers are on the head side, which
// both diffs share.

var (
	// ErrSinceMissing: the commit is not in the local repository
	// (force-pushed away, or a shallow checkout).
	ErrSinceMissing = errors.New("commit not found locally")
	// ErrSinceNotAncestor: the commit is not in the head's history
	// (the branch was rebased or force-pushed).
	ErrSinceNotAncestor = errors.New("commit is not an ancestor of the head")
)

// CheckSince reports whether an incremental diff from since to head is
// meaningful: since must exist locally and be an ancestor of head.
// Returns ErrSinceMissing / ErrSinceNotAncestor (wrapped) otherwise.
func CheckSince(since, head string) error {
	if err := exec.Command("git", "cat-file", "-e", since+"^{commit}").Run(); err != nil {
		return fmt.Errorf("%s: %w", since, ErrSinceMissing)
	}
	err := exec.Command("git", "merge-base", "--is-ancestor", since, head).Run()
	if err == nil {
		return nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return fmt.Errorf("%s: %w", since, ErrSinceNotAncestor)
	}
	return fmt.Errorf("git merge-base --is-ancestor %s %s: %w", since, head, err)
}

// ChangedSince returns, per file (head-side path), the sorted head-side
// line numbers to review incrementally: lines of the PR diff
// baseRef...headRef that also changed in since..headRef.
//
//   - Added / modified lines count when added in both diffs.
//   - A pure deletion in since..head has no head-side line; it is
//     anchored to the lines on either side of the gap, and counts when
//     the PR diff added those lines or deleted at the same spot.
//   - Deleted files have no head side and never appear.
//   - Binary files and pure renames have no hunks and never appear
//     (prr does not send binary files to the model anyway).
//   - The PR diff is taken without rename detection, like the per-file
//     diffs prr reviews (a renamed file is all new lines there); the
//     since diff uses rename detection, so a file renamed since the
//     last review only contributes the lines that changed.
//
// Files without any line to review are absent from the result.
func ChangedSince(baseRef, headRef, since string) (map[string][]int, error) {
	prDiff, err := zeroContextDiff("--no-renames", baseRef+"..."+headRef)
	if err != nil {
		return nil, err
	}
	sinceDiff, err := zeroContextDiff("-M", since, headRef)
	if err != nil {
		return nil, err
	}
	return intersectDiffs(prDiff, sinceDiff), nil
}

func zeroContextDiff(args ...string) (string, error) {
	full := append([]string{"-c", "core.quotePath=false", "diff", "-U0", "--no-color", "--no-ext-diff",
		"--src-prefix=a/", "--dst-prefix=b/"}, args...)
	cmd := exec.Command("git", full...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git diff %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return stdout.String(), nil
}

// fileChanges is one file's head-side changes in a -U0 diff.
type fileChanges struct {
	added   map[int]bool // lines added on the head side
	anchors map[int]bool // lines next to a pure deletion
}

func intersectDiffs(prDiff, sinceDiff string) map[string][]int {
	pr := parseZeroContextDiff(prDiff)
	since := parseZeroContextDiff(sinceDiff)
	out := map[string][]int{}
	for path, s := range since {
		p, ok := pr[path]
		if !ok {
			continue // only touched outside the PR diff (e.g. a base merge)
		}
		var lines []int
		for l := range s.added {
			if p.added[l] {
				lines = append(lines, l)
			}
		}
		for l := range s.anchors {
			if !s.added[l] && (p.added[l] || p.anchors[l]) {
				lines = append(lines, l)
			}
		}
		if len(lines) > 0 {
			sort.Ints(lines)
			out[path] = lines
		}
	}
	return out
}

// parseZeroContextDiff maps each head-side path of a `git diff -U0`
// output to its added lines and deletion anchors. Files with no head
// side (deleted) are skipped.
func parseZeroContextDiff(diff string) map[string]*fileChanges {
	out := map[string]*fileChanges{}
	var cur *fileChanges
	for line := range strings.SplitSeq(diff, "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			cur = nil
		case strings.HasPrefix(line, "+++ "):
			path := diffPath(strings.TrimPrefix(line, "+++ "))
			if path == "" {
				cur = nil // /dev/null: deleted file
				continue
			}
			cur = &fileChanges{added: map[int]bool{}, anchors: map[int]bool{}}
			out[path] = cur
		case strings.HasPrefix(line, "@@ ") && cur != nil:
			start, count, ok := parseNewRange(line)
			if !ok {
				continue
			}
			if count == 0 {
				// Pure deletion after line `start`: anchor both sides.
				if start > 0 {
					cur.anchors[start] = true
				}
				cur.anchors[start+1] = true
				continue
			}
			for l := start; l < start+count; l++ {
				cur.added[l] = true
			}
		}
	}
	return out
}

// diffPath turns a "+++ " target ("b/path", a quoted form, or
// "/dev/null") into a repo path; "" for /dev/null.
func diffPath(s string) string {
	s = strings.TrimSuffix(s, "\t")
	if s == "/dev/null" {
		return ""
	}
	if strings.HasPrefix(s, `"`) {
		if u, err := strconv.Unquote(s); err == nil {
			s = u
		}
	}
	return strings.TrimPrefix(s, "b/")
}

// parseNewRange reads the head-side "+start[,count]" of a hunk header.
func parseNewRange(header string) (start, count int, ok bool) {
	_, rest, found := strings.Cut(header, " +")
	if !found {
		return 0, 0, false
	}
	spec, _, _ := strings.Cut(rest, " ")
	count = 1
	if s, c, hasCount := strings.Cut(spec, ","); hasCount {
		n, err := strconv.Atoi(c)
		if err != nil {
			return 0, 0, false
		}
		count = n
		spec = s
	}
	start, err := strconv.Atoi(spec)
	if err != nil {
		return 0, 0, false
	}
	return start, count, true
}
