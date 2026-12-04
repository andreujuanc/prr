package review

import (
	"errors"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"

	"github.com/andreujuanc/prr/internal/git"
	"github.com/andreujuanc/prr/internal/state"
)

// Incremental review (`prr review --since=<sha>`, and `--ci` after the
// first review): the normal pipeline runs on the PR files that changed
// since <sha>, each file's diff cut down to the hunks holding those
// changes, and findings must land on a changed line.

// ErrNothingToReview is returned (wrapped) by RunPRReview when an
// incremental review finds no PR change since the given commit: the
// push only merged the base branch, renamed or deleted files, or
// touched files prr does not review.
var ErrNothingToReview = errors.New("nothing new to review")

// IncrementalScope is what an incremental review covers: per file, the
// head-side lines changed since Since that are part of the PR diff.
type IncrementalScope struct {
	Since string
	Lines map[string]map[int]bool
}

// InRange reports whether file:line is one of the lines to review.
func (s *IncrementalScope) InRange(file string, line int) bool {
	return s.Lines[file][line]
}

// restrictToIncremental narrows the PR's per-file diffs to the
// incremental range. changed is git.ChangedSince's output. A file
// stays only if it is still reviewable (in rawDiffs) and has changed
// lines inside its diff hunks (the lines GitHub can anchor a comment
// to); its diff keeps only the hunks containing those lines. The
// returned scope's Lines are exactly the lines kept.
func restrictToIncremental(rawDiffs map[string]string, changed map[string][]int, since string) (map[string]string, *IncrementalScope) {
	scope := &IncrementalScope{Since: since, Lines: map[string]map[int]bool{}}
	out := map[string]string{}
	for path, diff := range rawDiffs {
		hunks := ParseHunkRanges(diff)
		lines := map[int]bool{}
		for _, l := range changed[path] {
			if inHunks(l, hunks) {
				lines[l] = true
			}
		}
		if len(lines) == 0 {
			log.Printf("incremental: skipping %s (no PR change since %s)", path, shortSHA(since))
			continue
		}
		scope.Lines[path] = lines
		out[path] = scope.FilterDiff(path, diff)
	}
	return out, scope
}

func inHunks(line int, hunks []HunkRange) bool {
	for _, h := range hunks {
		if line >= h.Start && line < h.End {
			return true
		}
	}
	return false
}

// FilterDiff returns diff with only the hunks that contain a line of
// the incremental range for path (file header kept). Works for any
// context width, so the AOI pre-scan's wider re-diff is cut the same
// way.
func (s *IncrementalScope) FilterDiff(path, diff string) string {
	lines := s.Lines[path]
	var out []string
	keep := true // file header, before the first hunk
	for _, l := range strings.SplitAfter(diff, "\n") {
		if strings.HasPrefix(l, "@@ ") {
			keep = false
			for _, h := range ParseHunkRanges(l) {
				for n := h.Start; n < h.End && !keep; n++ {
					keep = lines[n]
				}
			}
		}
		if keep {
			out = append(out, l)
		}
	}
	return strings.Join(out, "")
}

// PromptSection is appended to the PR metadata every review prompt
// sees: what to review, and that everything else is context.
func (s *IncrementalScope) PromptSection() string {
	paths := make([]string, 0, len(s.Lines))
	for p := range s.Lines {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var b strings.Builder
	fmt.Fprintf(&b, "## Incremental review\n\nThis PR was already reviewed up to commit %s. Review ONLY what changed since then, these lines (head side):\n\n", shortSHA(s.Since))
	for _, p := range paths {
		fmt.Fprintf(&b, "- `%s`: lines %s\n", p, lineRanges(s.Lines[p], 40))
	}
	b.WriteString("\nThe diffs you get show only the hunks containing these lines. Other lines in those hunks, and the rest of the PR, were reviewed before: use them as context only. " +
		"Every finding must cite one of the lines above as its first line; findings on other lines are discarded.\n\n")
	return b.String()
}

// lineRanges renders a line set as "3, 7-9, 12", capped at max ranges.
func lineRanges(set map[int]bool, max int) string {
	lines := make([]int, 0, len(set))
	for l := range set {
		lines = append(lines, l)
	}
	sort.Ints(lines)
	var parts []string
	for i := 0; i < len(lines); {
		j := i
		for j+1 < len(lines) && lines[j+1] == lines[j]+1 {
			j++
		}
		if len(parts) == max {
			parts = append(parts, "…")
			break
		}
		if i == j {
			parts = append(parts, strconv.Itoa(lines[i]))
		} else {
			parts = append(parts, fmt.Sprintf("%d-%d", lines[i], lines[j]))
		}
		i = j + 1
	}
	return strings.Join(parts, ", ")
}

// keepFinding is the incremental-range rule shared by the deep-finding
// filter and the validator: PR-level findings (no file) stay; a file
// finding needs its file in range, and its line (when it has one) to
// be a changed line.
func (s *IncrementalScope) keepFinding(file string, line int) bool {
	if file == "" {
		return true
	}
	if _, ok := s.Lines[file]; !ok {
		return false
	}
	return line <= 0 || s.InRange(file, line)
}

// filterDeepFindings drops deep findings outside the range right after
// the review calls, so recheck does not spend on them and synthesis
// does not summarise them.
func (s *IncrementalScope) filterDeepFindings(findings []state.DeepFinding) []state.DeepFinding {
	kept := findings[:0:0]
	for _, f := range findings {
		if s.keepFinding(normaliseFilePath(f.File), firstLine(f.Lines)) {
			kept = append(kept, f)
		} else {
			log.Printf("incremental: dropped %q (%s:%s): outside incremental range", f.Title, f.File, f.Lines)
		}
	}
	return kept
}

// prrCommentSignature ends every inline comment prr posts
// (formatFindingMarkdown); it identifies earlier prr findings.
const prrCommentSignature = "_Posted by [prr](https://github.com/andreujuanc/prr) AI review_"

// maxPriorFindings caps the earlier-findings list fed to the model.
const maxPriorFindings = 50

// priorFindingsSection lists the inline findings earlier prr reviews
// posted on the PR, so an incremental review does not post them again.
// Only top-level comments carrying prr's signature count, and when
// author is set only those by that login (in --ci the trusted
// reviewer: anyone else could pose as prr to suppress a finding).
// Returns "" when there are none.
func priorFindingsSection(comments []git.ReviewComment, author string) string {
	var items []string
	for _, c := range comments {
		if c.InReplyToID != 0 || !strings.Contains(c.Body, prrCommentSignature) {
			continue
		}
		if author != "" && c.Author != author {
			continue
		}
		title := strings.Trim(firstTextLine(c.Body), "* ")
		if r := []rune(title); len(r) > 200 {
			title = string(r[:200]) + "…"
		}
		loc := c.Path
		if c.Line > 0 {
			loc += ":" + strconv.Itoa(c.Line)
		}
		items = append(items, fmt.Sprintf("- `%s` %s\n", loc, title))
	}
	if len(items) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Findings already posted by earlier prr reviews\n\n" +
		"The author already has these. Do not report them again; report the same kind of issue only where the new changes introduce it.\n\n")
	if len(items) > maxPriorFindings {
		fmt.Fprintf(&b, "(%d most recent of %d)\n", maxPriorFindings, len(items))
		items = items[len(items)-maxPriorFindings:]
	}
	for _, it := range items {
		b.WriteString(it)
	}
	b.WriteString("\n")
	return b.String()
}

// shortSHA abbreviates a commit to 7 characters for messages.
func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
