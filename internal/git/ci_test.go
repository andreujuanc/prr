package git

import "testing"

func TestParsePRGateState(t *testing.T) {
	st, err := parsePRGateState([]byte(`{"headRefOid":"abc123","isCrossRepository":true,"isDraft":false,"labels":[{"id":"L1","name":"prr:rereview","color":"fff"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if st.HeadRefOid != "abc123" || !st.IsCrossRepository || st.IsDraft {
		t.Errorf("state = %+v", st)
	}
	if !st.HasLabel("prr:rereview") || st.HasLabel("other") {
		t.Errorf("labels = %+v", st.Labels)
	}

	// Without a head SHA the gate cannot tie a review to a commit.
	if _, err := parsePRGateState([]byte(`{"isDraft":false}`)); err == nil {
		t.Error("expected error for missing headRefOid")
	}
}

func TestDecodePRReviews(t *testing.T) {
	// REST shape across two pages (gh api --paginate).
	in := `[{"id":1,"body":"hi","user":{"login":"github-actions[bot]"},"commit_id":"abc"}][{"id":2,"body":"x","user":{"login":"alice"},"commit_id":"def"}]`
	got, err := decodePaginatedArrays[PRReview]([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].User.Login != "github-actions[bot]" || got[1].CommitID != "def" {
		t.Errorf("reviews = %+v", got)
	}
}
