package review

import (
	"fmt"
	"log"
	"strings"

	"github.com/andreujuanc/prr/internal/git"
	"github.com/andreujuanc/prr/internal/state"
)

// PostStructuredReview submits the synthesized review as a single
// GitHub PR review (event=COMMENT) with one inline comment per finding
// anchored on a line of the PR diff (see PlanPost). The review body
// carries the summary paragraph, severity counts, the findings that
// are not inline, missing tests, and questions for the author — the
// narrative context that doesn't anchor to a line.
//
// minSeverity ("" = post everything) is the posting threshold: findings
// below it are listed in a collapsed block in the body instead of
// becoming inline comments, so they stay visible without opening a
// conversation thread (which "require conversation resolution" would
// make blocking). Severity counts still cover every finding.
//
// diffs (path → the file's unified PR diff) are the lines GitHub
// accepts inline comments on; nil skips that check.
//
// The body always ends with ReviewMarker(commitSHA), which is how
// `prr review --ci` recognises what it has already reviewed. A review
// with zero findings is still posted, with a short "no findings" body.
// scope says whether the review was incremental; the body says so.
//
// Mirrors the TUI's batch-submit path (publishBatchReview) so headless
// and interactive runs produce equivalent reviews on GitHub.
func PostStructuredReview(prNumber, commitSHA string, sr *state.ReviewOutput, diffs map[string]string, minSeverity string, scope ReviewScope) (posted int, err error) {
	if sr == nil {
		return 0, fmt.Errorf("nil ReviewOutput")
	}
	plan := PlanPost(sr.Findings, minSeverity, diffs)
	for _, f := range plan.General {
		if f.Note != "" {
			log.Printf("post: %q (%s:%d): %s; listed in the review body", f.Title, f.File, f.Line, f.Note)
		}
	}
	comments := make([]git.ReviewFindingComment, 0, len(plan.Inline))
	for _, f := range plan.Inline {
		comments = append(comments, git.ReviewFindingComment{
			Path: f.File,
			Line: f.Line,
			Body: formatFindingMarkdown(f),
			Side: "RIGHT",
		})
	}
	body := FormatReviewBody(sr, plan, minSeverity, scope.note(commitSHA)) + "\n\n" + ReviewMarker(commitSHA)
	if err := git.SubmitReviewWithFindings(prNumber, commitSHA, body, comments); err != nil {
		return 0, err
	}
	return len(comments), nil
}

// ReviewScope is what a posted review covered. The zero value is a
// full review of the PR.
type ReviewScope struct {
	Since string // incremental: the changes since this commit
	Files int    // incremental: files with changes in range
}

// note is the body line announcing an incremental review; "" for a
// full review.
func (s ReviewScope) note(head string) string {
	if s.Since == "" {
		return ""
	}
	files := "files"
	if s.Files == 1 {
		files = "file"
	}
	return fmt.Sprintf("Incremental review of `%s..%s` (%d %s): only the changes since the last prr review.", shortSHA(s.Since), shortSHA(head), s.Files, files)
}

// PostPlan is where each finding goes when a review is posted.
type PostPlan struct {
	// Inline findings become inline comments; Line is a line of the
	// PR diff (possibly moved off a blank line, see AnchorLine).
	Inline []state.ReviewFinding
	// General findings are at or above the threshold but have no diff
	// line to anchor on: listed in the body under "General findings".
	General []BodyFinding
	// Lower findings are below the threshold: listed in the body's
	// collapsed block, anchored or not.
	Lower []BodyFinding
}

// BodyFinding is a finding listed in the review body. Note says why a
// finding that cites a line is not an inline comment.
type BodyFinding struct {
	state.ReviewFinding
	Note string
}

// PlanPost splits findings into inline comments and body entries.
// Below minSeverity ("" = no threshold) → Lower. Otherwise a finding
// goes inline when it has a file and line and, when diffs is non-nil,
// AnchorLine finds that line in the file's PR diff; else → General.
// GitHub rejects the whole review (422) if one inline comment is off
// the diff, so a line that is not in it is listed in the body instead.
func PlanPost(findings []state.ReviewFinding, minSeverity string, diffs map[string]string) PostPlan {
	var p PostPlan
	for _, f := range findings {
		if minSeverity != "" && severityRank(f.Severity) > severityRank(minSeverity) {
			p.Lower = append(p.Lower, BodyFinding{ReviewFinding: f})
			continue
		}
		if f.File == "" || f.Line <= 0 {
			p.General = append(p.General, BodyFinding{ReviewFinding: f})
			continue
		}
		if diffs != nil {
			line, ok := AnchorLine(diffs[f.File], f.Line)
			if !ok {
				p.General = append(p.General, BodyFinding{ReviewFinding: f, Note: "line not in the PR diff"})
				continue
			}
			f.Line = line
		}
		p.Inline = append(p.Inline, f)
	}
	return p
}

// anchorSnapWindow is how far (in lines) AnchorLine looks for code
// when a finding cites a blank line.
const anchorSnapWindow = 3

// AnchorLine checks line against the new (RIGHT) side of a file's
// unified PR diff and returns the line to put an inline comment on.
// ok is false when the line is not in any hunk (GitHub would reject
// the comment). A blank or whitespace-only line moves to the nearest
// non-blank line of the same hunk within anchorSnapWindow, preferring
// an added line, then the line below on ties; with none in reach the
// line stays as cited.
func AnchorLine(diff string, line int) (anchor int, ok bool) {
	if line <= 0 || diff == "" {
		return 0, false
	}
	right := map[int]git.DiffLine{}
	for _, l := range git.ParseDiffLines(diff) {
		if l.New > 0 {
			right[l.New] = l
		}
	}
	at, ok := right[line]
	if !ok {
		return 0, false
	}
	code := func(l git.DiffLine) string {
		if l.Text == "" {
			return ""
		}
		return strings.TrimSpace(l.Text[1:])
	}
	if code(at) != "" {
		return line, true
	}
	nearest := func(accept func(git.DiffLine) bool) int {
		for d := 1; d <= anchorSnapWindow; d++ {
			for _, n := range []int{line + d, line - d} {
				if c, in := right[n]; in && c.Hunk == at.Hunk && code(c) != "" && accept(c) {
					return n
				}
			}
		}
		return 0
	}
	if n := nearest(func(c git.DiffLine) bool { return c.Kind == '+' }); n > 0 {
		return n, true
	}
	if n := nearest(func(git.DiffLine) bool { return true }); n > 0 {
		return n, true
	}
	return line, true
}

func formatFindingMarkdown(f state.ReviewFinding) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**[%s/%s] %s**\n\n", f.Severity, f.Category, f.Title)
	b.WriteString(f.Detail + "\n")
	if f.Suggestion != "" {
		fmt.Fprintf(&b, "\n> **Suggestion:** %s\n", f.Suggestion)
	}
	b.WriteString("\n---\n" + prrCommentSignature)
	return b.String()
}

// FormatReviewBody renders the body of a posted review: summary,
// severity counts over every finding, the plan's General and Lower
// findings, missing tests and questions for the author.
func FormatReviewBody(sr *state.ReviewOutput, plan PostPlan, minSeverity, scopeNote string) string {
	counts := severityCounts(sr.Findings)
	files := uniqueFindingFiles(sr.Findings)
	var b strings.Builder
	b.WriteString("## AI Review Summary\n\n")
	if scopeNote != "" {
		b.WriteString(scopeNote + "\n\n")
	}
	if sr.Summary != "" {
		b.WriteString(sr.Summary)
		b.WriteString("\n\n")
	}
	if len(sr.Findings) == 0 && scopeNote != "" {
		b.WriteString("**No new findings.**\n")
	} else if len(sr.Findings) == 0 {
		b.WriteString("**No findings.**\n")
	} else {
		fmt.Fprintf(&b, "**%d findings** across %d files: %s\n", len(sr.Findings), len(files), counts)
	}
	if len(plan.General) > 0 {
		b.WriteString("\n### General findings\n\n")
		for _, f := range plan.General {
			tag := f.Severity
			if f.Category != "" {
				tag += "/" + f.Category.String()
			}
			writeBodyFinding(&b, f, tag, true)
			if f.Suggestion != "" {
				lines := strings.Split(strings.TrimSpace(f.Suggestion), "\n")
				b.WriteString("  > **Suggestion:** " + lines[0] + "\n")
				for _, l := range lines[1:] {
					b.WriteString("  > " + l + "\n")
				}
			}
		}
	}
	if len(plan.Lower) > 0 {
		fmt.Fprintf(&b, "\n<details><summary>%d lower-severity finding(s) (%s)</summary>\n\n", len(plan.Lower), strings.Join(severitiesBelow(minSeverity), "/"))
		for _, f := range plan.Lower {
			writeBodyFinding(&b, f, f.Severity, false)
		}
		b.WriteString("\n</details>\n")
	}
	if len(sr.MissingTests) > 0 {
		b.WriteString("\n### Missing tests\n")
		for _, t := range sr.MissingTests {
			fmt.Fprintf(&b, "- %s\n", t)
		}
	}
	if len(sr.QuestionsForAuthor) > 0 {
		b.WriteString("\n### Questions for the author\n")
		for _, q := range sr.QuestionsForAuthor {
			fmt.Fprintf(&b, "- %s\n", q)
		}
	}
	b.WriteString("\n---\n_Posted by [prr](https://github.com/andreujuanc/prr) AI review_")
	return b.String()
}

// writeBodyFinding writes one body list item:
// "- `file:line` **tag** Title — first detail line _(note)_".
// The location is `file` without a line, "general" without a file.
// full writes the whole Detail instead, indented under the item
// (the General section: these findings have no inline comment).
func writeBodyFinding(b *strings.Builder, f BodyFinding, tag string, full bool) {
	loc := "general"
	switch {
	case f.File != "" && f.Line > 0:
		loc = fmt.Sprintf("`%s:%d`", f.File, f.Line)
	case f.File != "":
		loc = "`" + f.File + "`"
	}
	fmt.Fprintf(b, "- %s **%s** %s", loc, tag, f.Title)
	if d := firstTextLine(f.Detail); !full && d != "" {
		fmt.Fprintf(b, " — %s", d)
	}
	if f.Note != "" {
		fmt.Fprintf(b, " _(%s)_", f.Note)
	}
	b.WriteString("\n")
	if full && strings.TrimSpace(f.Detail) != "" {
		for _, l := range strings.Split(strings.TrimSpace(f.Detail), "\n") {
			if l = strings.TrimRight(l, " \t"); l != "" {
				l = "  " + l
			}
			b.WriteString(l + "\n")
		}
	}
}

func severityCounts(findings []state.ReviewFinding) string {
	counts := map[string]int{}
	for _, f := range findings {
		counts[f.Severity]++
	}
	var parts []string
	for _, sev := range []string{"critical", "high", "medium", "low", "nit"} {
		if n, ok := counts[sev]; ok {
			label := sev
			if sev == "medium" {
				label = "med"
			}
			parts = append(parts, fmt.Sprintf("%d %s", n, label))
		}
	}
	return strings.Join(parts, " · ")
}

func uniqueFindingFiles(findings []state.ReviewFinding) []string {
	seen := make(map[string]bool)
	var files []string
	for _, f := range findings {
		if f.File != "" && !seen[f.File] {
			seen[f.File] = true
			files = append(files, f.File)
		}
	}
	return files
}

// firstTextLine returns the first non-empty line of s, trimmed.
func firstTextLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return ""
}

// severitiesBelow returns the severity levels ranked below min, e.g.
// ["low", "nit"] for "medium".
func severitiesBelow(min string) []string {
	for i, lvl := range minSeverityLevels {
		if lvl == min {
			return minSeverityLevels[i+1:]
		}
	}
	return nil
}
