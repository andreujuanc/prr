package git

import "testing"

func TestParsePRGateState(t *testing.T) {
	st, err := parsePRGateState([]byte(`{"headRefOid":"abc123","isCrossRepository":true,"isDraft":false}`))
	if err != nil {
		t.Fatal(err)
	}
	if st.HeadRefOid != "abc123" || !st.IsCrossRepository || st.IsDraft {
		t.Errorf("state = %+v", st)
	}

	// Without a head SHA the gate cannot tie a review to a commit.
	if _, err := parsePRGateState([]byte(`{"isDraft":false}`)); err == nil {
		t.Error("expected error for missing headRefOid")
	}
}

func TestDecodePRReviews(t *testing.T) {
	// REST shape across two pages (gh api --paginate).
	in := `[{"id":1,"body":"hi","user":{"login":"github-actions[bot]"},"commit_id":"abc","submitted_at":"2026-12-04T10:00:00Z"}][{"id":2,"body":"x","user":{"login":"alice"},"commit_id":"def"}]`
	got, err := decodePaginatedArrays[PRReview]([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].User.Login != "github-actions[bot]" || got[1].CommitID != "def" ||
		got[0].SubmittedAt.IsZero() || !got[1].SubmittedAt.IsZero() {
		t.Errorf("reviews = %+v", got)
	}
}
