package review

import (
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

// The threshold decides which findings open a conversation thread: with
// "require conversation resolution" on, inline comments block merging,
// so only findings at or above the threshold may become one.
func TestSplitByPostSeverity(t *testing.T) {
	inline, lower := splitByPostSeverity(postFixture(), "medium")
	titles := func(fs []state.ReviewFinding) string {
		var out []string
		for _, f := range fs {
			out = append(out, f.Title)
		}
		return strings.Join(out, ",")
	}
	if got := titles(inline); got != "SQL injection,Missing timeout" {
		t.Errorf("inline = %s", got)
	}
	if got := titles(lower); got != "Shadowed err,Typo" {
		t.Errorf("lower = %s", got)
	}

	// No threshold: everything placeable inline, as before.
	inline, lower = splitByPostSeverity(postFixture(), "")
	if len(inline) != 4 || len(lower) != 0 {
		t.Errorf("no threshold: inline=%d lower=%d, want 4/0", len(inline), len(lower))
	}
}

func TestFormatBatchBody_LowerFindingsCollapsed(t *testing.T) {
	sr := &state.ReviewOutput{Summary: "Looks risky.", Findings: postFixture()}
	_, lower := splitByPostSeverity(sr.Findings, "medium")
	body := formatBatchBody(sr, lower, "medium", "")

	// Counts still cover every finding, not just the inline ones.
	if !strings.Contains(body, "**5 findings**") || !strings.Contains(body, "1 critical · 1 high · 1 med · 1 low · 1 nit") {
		t.Errorf("counts should reflect all findings:\n%s", body)
	}
	if !strings.Contains(body, "<details><summary>2 lower-severity finding(s) (low/nit)</summary>") {
		t.Errorf("missing collapsed block:\n%s", body)
	}
	if !strings.Contains(body, "- `a.go:3` **low** Shadowed err — err shadowed") {
		t.Errorf("lower finding line missing:\n%s", body)
	}
	if strings.Contains(body, "SQL injection") {
		t.Errorf("inline findings must not be repeated in the body:\n%s", body)
	}

	// Without a threshold there is no collapsed block.
	if b := formatBatchBody(sr, nil, "", ""); strings.Contains(b, "<details>") {
		t.Errorf("unexpected collapsed block:\n%s", b)
	}
}

// A clean PR still gets a review so the --ci marker exists.
func TestFormatBatchBody_NoFindings(t *testing.T) {
	body := formatBatchBody(&state.ReviewOutput{}, nil, "", "")
	if !strings.Contains(body, "No findings") || strings.Contains(body, "**0 findings**") {
		t.Errorf("body = %q", body)
	}
}

func TestReviewMarkerRoundTrip(t *testing.T) {
	sha := "0123456789abcdef0123456789abcdef01234567"
	body := formatBatchBody(&state.ReviewOutput{}, nil, "", "") + "\n\n" + ReviewMarker(sha)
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

	clean := formatBatchBody(&state.ReviewOutput{}, nil, "", note)
	if !strings.Contains(clean, note) || !strings.Contains(clean, "**No new findings.**") {
		t.Errorf("clean incremental body = %q", clean)
	}
	withFindings := formatBatchBody(&state.ReviewOutput{Findings: postFixture()}, nil, "", note)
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
