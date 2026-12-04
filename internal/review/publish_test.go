package review

import (
	"reflect"
	"strings"
	"testing"

	"github.com/andreujuanc/prr/internal/git"
	"github.com/andreujuanc/prr/internal/state"
)

func postFixture() []state.ReviewFinding {
	return []state.ReviewFinding{
		{Severity: "critical", Title: "SQL injection", File: "db.go", Line: 10, Detail: "raw query"},
		{Severity: "medium", Title: "Missing timeout", File: "http.go", Line: 5, Detail: "no deadline\nsecond line"},
		{Severity: "low", Title: "Shadowed err", File: "a.go", Line: 3, Detail: "err shadowed"},
		{Severity: "nit", Title: "Typo", File: "b.go", Line: 1},
		{Severity: "high", Title: "No anchor"}, // cannot be placed on a line
	}
}

// postDiffs is a PR diff with blank and whitespace-only lines next to
// code, and a gap between hunks (lines 16-40 are not in the diff).
func postDiffs() map[string]string {
	return map[string]string{"db.go": "diff --git a/db.go b/db.go\n--- a/db.go\n+++ b/db.go\n" +
		"@@ -8,5 +8,8 @@ func q() {\n" +
		" \ta := 1\n" + //               8
		" \tb := 2\n" + //               9
		"-\told := 0\n" +
		"+\trows := db.Query(raw)\n" + // 10
		"+\n" + //                       11 blank, added
		"+\treturn rows\n" + //          12
		"+  \n" + //                     13 whitespace only, added
		" \n" + //                       14 blank, context
		" \tc := 3\n" + //               15
		"@@ -40,3 +41,3 @@\n" +
		" \tx := 1\n" + //               41
		"-\ty := 2\n" +
		"+\ty := 3\n" + //               42
		" \n" + //                       43 blank, context
		"@@ -60,0 +61,5 @@\n" +
		"+\tz()\n" + //                  61
		"+\n+\n+\n+\n", //               62-65 blank
	}
}

// GitHub rejects a whole review (422) when one inline comment is off
// the diff, and a comment on a blank line reads as pointing at
// nothing. AnchorLine keeps code lines, moves blank ones onto nearby
// code of the same hunk, and refuses lines outside every hunk.
func TestAnchorLine(t *testing.T) {
	diff := postDiffs()["db.go"]
	tests := []struct {
		name   string
		line   int
		want   int
		wantOK bool
	}{
		{"added code line stays", 10, 10, true},
		{"context code line stays", 15, 15, true},
		{"blank added line: nearest added code, below on a tie", 11, 12, true},
		{"whitespace-only line counts as blank", 13, 12, true},
		{"blank context line prefers added code over closer context", 14, 12, true},
		{"blank line in a later hunk", 43, 42, true},
		{"no code within the window: stays as cited", 65, 65, true},
		{"between hunks", 30, 0, false},
		{"past the last hunk", 100, 0, false},
		{"no line", 0, 0, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := AnchorLine(diff, tc.line)
			if got != tc.want || ok != tc.wantOK {
				t.Errorf("AnchorLine(%d) = (%d, %v), want (%d, %v)", tc.line, got, ok, tc.want, tc.wantOK)
			}
		})
	}
	if _, ok := AnchorLine("", 10); ok {
		t.Error("a file with no PR diff has no line to anchor on")
	}
}

// Every finding is posted somewhere: inline when it sits on a line of
// the PR diff, otherwise in the body. Before, findings without a file
// and line were silently left out of the posted review.
func TestPlanPost(t *testing.T) {
	findings := []state.ReviewFinding{
		{Severity: "critical", Title: "on code", File: "db.go", Line: 10},
		{Severity: "high", Title: "on blank", File: "db.go", Line: 11},
		{Severity: "high", Title: "off diff", File: "db.go", Line: 30},
		{Severity: "medium", Title: "file not in diff", File: "other.go", Line: 5},
		{Severity: "high", Title: "PR-level"},
		{Severity: "medium", Title: "file-level", File: "db.go"},
		{Severity: "low", Title: "low off diff", File: "db.go", Line: 30},
		{Severity: "nit", Title: "nit PR-level"},
	}
	type entry struct {
		title string
		line  int
		note  string
	}
	inline := func(fs []state.ReviewFinding) (out []entry) {
		for _, f := range fs {
			out = append(out, entry{f.Title, f.Line, ""})
		}
		return out
	}
	body := func(fs []BodyFinding) (out []entry) {
		for _, f := range fs {
			out = append(out, entry{f.Title, f.Line, f.Note})
		}
		return out
	}
	tests := []struct {
		name                 string
		min                  string
		diffs                map[string]string
		inline, general, low []entry
	}{
		{
			name:   "threshold and diff check",
			min:    "medium",
			diffs:  postDiffs(),
			inline: []entry{{"on code", 10, ""}, {"on blank", 12, ""}},
			general: []entry{
				{"off diff", 30, "line not in the PR diff"},
				{"file not in diff", 5, "line not in the PR diff"},
				{"PR-level", 0, ""},
				{"file-level", 0, ""},
			},
			low: []entry{{"low off diff", 30, ""}, {"nit PR-level", 0, ""}},
		},
		{
			name:   "no threshold: unanchored findings still go to the body",
			diffs:  postDiffs(),
			inline: []entry{{"on code", 10, ""}, {"on blank", 12, ""}},
			general: []entry{
				{"off diff", 30, "line not in the PR diff"},
				{"file not in diff", 5, "line not in the PR diff"},
				{"PR-level", 0, ""},
				{"file-level", 0, ""},
				{"low off diff", 30, "line not in the PR diff"},
				{"nit PR-level", 0, ""},
			},
		},
		{
			name:    "no diffs: lines are not checked",
			min:     "medium",
			inline:  []entry{{"on code", 10, ""}, {"on blank", 11, ""}, {"off diff", 30, ""}, {"file not in diff", 5, ""}},
			general: []entry{{"PR-level", 0, ""}, {"file-level", 0, ""}},
			low:     []entry{{"low off diff", 30, ""}, {"nit PR-level", 0, ""}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := PlanPost(findings, tc.min, tc.diffs)
			if got := inline(p.Inline); !reflect.DeepEqual(got, tc.inline) {
				t.Errorf("inline = %v, want %v", got, tc.inline)
			}
			if got := body(p.General); !reflect.DeepEqual(got, tc.general) {
				t.Errorf("general = %v, want %v", got, tc.general)
			}
			if got := body(p.Lower); !reflect.DeepEqual(got, tc.low) {
				t.Errorf("lower = %v, want %v", got, tc.low)
			}
			if n := len(p.Inline) + len(p.General) + len(p.Lower); n != len(findings) {
				t.Errorf("%d findings planned, want all %d", n, len(findings))
			}
		})
	}
}

// Findings that are not inline comments are written into the body:
// at or above the threshold in a visible section, below it in the
// collapsed block, each with the location it has (file:line, file, or
// "general").
func TestFormatReviewBody_BodyFindings(t *testing.T) {
	findings := []state.ReviewFinding{
		{Severity: "critical", Category: "security", Title: "SQL injection", File: "db.go", Line: 10, Detail: "raw query"},
		{Severity: "high", Category: "correctness", Title: "Off-diff bug", File: "db.go", Line: 30, Detail: "first\n\nsecond", Suggestion: "check it\n```go\nif x {}\n```"},
		{Severity: "high", Category: "testing", Title: "No tests for retry", Detail: "retry path untested"},
		{Severity: "medium", Title: "File-wide", File: "util.go", Detail: "applies to the whole file"},
		{Severity: "low", Title: "Shadowed err", File: "a.go", Line: 3, Detail: "err shadowed"},
		{Severity: "low", Title: "Naming", File: "b.go", Detail: "inconsistent"},
		{Severity: "nit", Title: "Typo in PR title"},
	}
	sr := &state.ReviewOutput{Summary: "Looks risky.", Findings: findings}
	body := FormatReviewBody(sr, PlanPost(findings, "medium", postDiffs()), "medium", "")

	tests := []struct {
		name string
		want string
	}{
		{"counts cover every finding", "**7 findings** across 4 files: 1 critical · 2 high · 1 med · 2 low · 1 nit"},
		{"general section", "\n### General findings\n\n"},
		{"off-diff finding keeps its line and says why", "- `db.go:30` **high/correctness** Off-diff bug _(line not in the PR diff)_\n"},
		// No inline comment carries these: the whole detail, not its first line.
		{"full detail under the item", "Off-diff bug _(line not in the PR diff)_\n  first\n\n  second\n  > **Suggestion:** check it"},
		{"suggestion under its finding", "  > **Suggestion:** check it\n  > ```go\n  > if x {}\n  > ```\n"},
		{"PR-level finding", "- general **high/testing** No tests for retry\n  retry path untested\n"},
		{"file-level finding without category", "- `util.go` **medium** File-wide\n  applies to the whole file\n"},
		{"collapsed block", "<details><summary>3 lower-severity finding(s) (low/nit)</summary>"},
		{"lower with line", "- `a.go:3` **low** Shadowed err — err shadowed\n"},
		{"lower file-only, no :0", "- `b.go` **low** Naming — inconsistent\n"},
		{"lower PR-level", "- general **nit** Typo in PR title\n"},
	}
	for _, tc := range tests {
		if !strings.Contains(body, tc.want) {
			t.Errorf("%s: body lacks %q:\n%s", tc.name, tc.want, body)
		}
	}
	if strings.Contains(body, "SQL injection") {
		t.Errorf("inline findings must not be repeated in the body:\n%s", body)
	}
	if strings.Contains(body, ":0`") {
		t.Errorf("a finding without a line must not render as file:0:\n%s", body)
	}

	// Without a threshold or body findings there is neither section.
	anchored := findings[:1]
	b := FormatReviewBody(&state.ReviewOutput{Findings: anchored}, PlanPost(anchored, "", postDiffs()), "", "")
	if strings.Contains(b, "<details>") || strings.Contains(b, "General findings") {
		t.Errorf("unexpected body sections:\n%s", b)
	}
}

// A clean PR still gets a review so the --ci marker exists.
func TestFormatBatchBody_NoFindings(t *testing.T) {
	body := FormatReviewBody(&state.ReviewOutput{}, PostPlan{}, "", "")
	if !strings.Contains(body, "No findings") || strings.Contains(body, "**0 findings**") {
		t.Errorf("body = %q", body)
	}
}

func TestReviewMarkerRoundTrip(t *testing.T) {
	sha := "0123456789abcdef0123456789abcdef01234567"
	body := FormatReviewBody(&state.ReviewOutput{}, PostPlan{}, "", "") + "\n\n" + ReviewMarker(sha)
	r := reviewBy(DefaultCIReviewer, body)
	if got := latestTrustedMarker([]git.PRReview{r}, DefaultCIReviewer); got != sha {
		t.Errorf("marker not recognised in %q", body)
	}
}

// An incremental review says so (readers should not take it for a
// review of the whole PR), and a clean one still posts so the marker
// moves to the new head.
func TestFormatBatchBody_Incremental(t *testing.T) {
	scope := ReviewScope{Since: "1111111aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Files: 2}
	note := scope.note("2222222bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
	if note != "Incremental review of `1111111..2222222` (2 files): only the changes since the last prr review." {
		t.Errorf("note = %q", note)
	}
	if (ReviewScope{}).note("2222222") != "" {
		t.Error("a full review has no incremental note")
	}

	clean := FormatReviewBody(&state.ReviewOutput{}, PostPlan{}, "", note)
	if !strings.Contains(clean, note) || !strings.Contains(clean, "**No new findings.**") {
		t.Errorf("clean incremental body = %q", clean)
	}
	withFindings := FormatReviewBody(&state.ReviewOutput{Findings: postFixture()}, PostPlan{}, "", note)
	if !strings.Contains(withFindings, note) || !strings.Contains(withFindings, "**5 findings**") {
		t.Errorf("incremental body = %q", withFindings)
	}
}

// Earlier prr findings are recognised by the signature every inline
// comment carries; the two must stay in sync.
func TestFindingMarkdownCarriesSignature(t *testing.T) {
	if !strings.Contains(formatFindingMarkdown(postFixture()[0]), prrCommentSignature) {
		t.Error("inline comments must end with prrCommentSignature")
	}
}
