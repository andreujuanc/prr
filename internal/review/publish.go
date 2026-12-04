package review

import (
	"fmt"
	"strings"

	"github.com/andreujuanc/prr/internal/git"
	"github.com/andreujuanc/prr/internal/state"
)

// PostStructuredReview submits the synthesized review as a single
// GitHub PR review (event=COMMENT) with one inline comment per finding
// that has a valid file and line. The review body carries the summary
// paragraph, severity counts, missing tests, and questions for the
// author — the narrative context that doesn't anchor to a line.
//
// minSeverity ("" = post everything) is the posting threshold: placeable
// findings below it are listed in a collapsed block in the body instead
// of becoming inline comments, so they stay visible without opening a
// conversation thread (which "require conversation resolution" would
// make blocking). Severity counts still cover every finding.
//
// The body always ends with ReviewMarker(commitSHA), which is how
// `prr review --ci` recognises what it has already reviewed. A review
// with zero findings is still posted, with a short "no findings" body.
// scope says whether the review was incremental; the body says so.
//
// Mirrors the TUI's batch-submit path (publishBatchReview) so headless
// and interactive runs produce equivalent reviews on GitHub.
func PostStructuredReview(prNumber, commitSHA string, sr *state.ReviewOutput, minSeverity string, scope ReviewScope) (posted int, err error) {
	if sr == nil {
		return 0, fmt.Errorf("nil ReviewOutput")
	}
	inline, lower := splitByPostSeverity(sr.Findings, minSeverity)
	comments := make([]git.ReviewFindingComment, 0, len(inline))
	for _, f := range inline {
		comments = append(comments, git.ReviewFindingComment{
			Path: f.File,
			Line: f.Line,
			Body: formatFindingMarkdown(f),
			Side: "RIGHT",
		})
	}
	body := formatBatchBody(sr, lower, minSeverity, scope.note(commitSHA)) + "\n\n" + ReviewMarker(commitSHA)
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

// splitByPostSeverity splits the findings that can be anchored to a
// diff line into those posted inline (at or above min) and those only
// listed in the body (below min). An empty min posts everything inline.
// Findings without a file and line are in neither list, as before.
func splitByPostSeverity(findings []state.ReviewFinding, min string) (inline, lower []state.ReviewFinding) {
	for _, f := range findings {
		if f.File == "" || f.Line <= 0 {
			continue
		}
		if min == "" || severityRank(f.Severity) <= severityRank(min) {
			inline = append(inline, f)
		} else {
			lower = append(lower, f)
		}
	}
	return inline, lower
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

func formatBatchBody(sr *state.ReviewOutput, lower []state.ReviewFinding, minSeverity, scopeNote string) string {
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
	if len(lower) > 0 {
		fmt.Fprintf(&b, "\n<details><summary>%d lower-severity finding(s) (%s)</summary>\n\n", len(lower), strings.Join(severitiesBelow(minSeverity), "/"))
		for _, f := range lower {
			fmt.Fprintf(&b, "- `%s:%d` **%s** %s", f.File, f.Line, f.Severity, f.Title)
			if d := firstTextLine(f.Detail); d != "" {
				fmt.Fprintf(&b, " — %s", d)
			}
			b.WriteString("\n")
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
