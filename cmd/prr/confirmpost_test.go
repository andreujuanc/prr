package main

import (
	"strings"
	"testing"

	"github.com/andreujuanc/prr/internal/review"
	"github.com/andreujuanc/prr/internal/state"
)

// The confirmation prompt is the user's last look before posting: its
// inline count must be what PostStructuredReview posts inline for the
// same plan, not every finding that happens to carry a line.
func TestPostSummaryCounts(t *testing.T) {
	diffs := map[string]string{"a.go": "@@ -1,2 +1,3 @@\n a := 1\n+b := 2\n c := 3\n"}
	findings := []state.ReviewFinding{
		{Severity: "high", File: "a.go", Line: 2},  // on the diff
		{Severity: "high", File: "a.go", Line: 40}, // off the diff
		{Severity: "low", File: "a.go", Line: 1},   // on the diff, low
		{Severity: "medium"},                       // PR-level
	}
	tests := []struct {
		name  string
		min   string
		diffs map[string]string
		want  string
	}{
		{"no threshold, checked", "", diffs, "4 finding(s), 2 inline, 2 in review body"},
		{"threshold medium", "medium", diffs, "4 finding(s), 1 inline, 3 in review body"},
		{"threshold critical", "critical", diffs, "4 finding(s), 0 inline, 4 in review body"},
		{"no diffs: lines unchecked", "", nil, "4 finding(s), 3 inline, 1 in review body"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := postSummary(findings, review.PlanPost(findings, tc.min, tc.diffs))
			if !strings.HasPrefix(got, tc.want) {
				t.Errorf("postSummary = %q, want prefix %q", got, tc.want)
			}
		})
	}
}
