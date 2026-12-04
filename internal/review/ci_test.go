package review

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/andreujuanc/prr/internal/git"
	"github.com/andreujuanc/prr/internal/state"
)

const (
	headA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	headB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func gateState(head string, draft, fork bool, labels ...string) git.PRGateState {
	st := git.PRGateState{HeadRefOid: head, IsDraft: draft, IsCrossRepository: fork}
	for _, l := range labels {
		st.Labels = append(st.Labels, struct {
			Name string `json:"name"`
		}{l})
	}
	return st
}

func reviewBy(login, body string) git.PRReview {
	r := git.PRReview{Body: body}
	r.User.Login = login
	return r
}

func TestDecideCIGate(t *testing.T) {
	bot := DefaultCIReviewer
	markA := "## AI Review Summary\n\n" + ReviewMarker(headA)
	tests := []struct {
		name     string
		st       git.PRGateState
		reviews  []git.PRReview
		local    string
		want     CIAction
		rereview bool
	}{
		{name: "draft skips", st: gateState(headA, true, false), local: headA, want: CISkip},
		// Forks: the Actions token cannot post or use Copilot, so the
		// required check must fail (admins bypass), never pass silently.
		{name: "fork fails", st: gateState(headA, false, true), local: headA, want: CIFail},
		{name: "fresh PR reviews", st: gateState(headA, false, false), local: headA, want: CIReview},
		// A checkout that is not the PR head (stale run or wrong ref)
		// must not review — and must not pass either.
		{name: "local checkout not PR head fails", st: gateState(headA, false, false), local: headB, want: CIFail},
		{name: "trusted marker skips", st: gateState(headB, false, false),
			reviews: []git.PRReview{reviewBy(bot, markA)}, local: headB, want: CISkip},
		// Anyone can paste the marker; only the CI identity's counts,
		// or the required review could be bypassed.
		{name: "untrusted marker ignored", st: gateState(headA, false, false),
			reviews: []git.PRReview{reviewBy("mallory", markA)}, local: headA, want: CIReview},
		{name: "rereview label reviews again", st: gateState(headB, false, false, CIRereviewLabel),
			reviews: []git.PRReview{reviewBy(bot, markA)}, local: headB, want: CIReview, rereview: true},
		{name: "rereview label but current head already reviewed", st: gateState(headA, false, false, CIRereviewLabel),
			reviews: []git.PRReview{reviewBy(bot, markA)}, local: headA, want: CISkip},
		{name: "rereview label on unreviewed PR is a plain review", st: gateState(headA, false, false, CIRereviewLabel),
			local: headA, want: CIReview},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := DecideCIGate(tt.st, tt.reviews, tt.local, bot)
			if got.Action != tt.want || got.Rereview != tt.rereview {
				t.Errorf("got action=%v rereview=%v (%q), want action=%v rereview=%v", got.Action, got.Rereview, got.Message, tt.want, tt.rereview)
			}
		})
	}
}

// fakeCI is a scripted CIGitHub: successive GateState calls return
// states[0], states[1], … (the last one repeats).
type fakeCI struct {
	states       []git.PRGateState
	calls        int
	reviews      []git.PRReview
	local        string
	removeErr    error
	removedLabel string
}

func (f *fakeCI) GateState(string) (git.PRGateState, error) {
	i := min(f.calls, len(f.states)-1)
	f.calls++
	return f.states[i], nil
}
func (f *fakeCI) Reviews(string) ([]git.PRReview, error) { return f.reviews, nil }
func (f *fakeCI) LocalHead() (string, error)             { return f.local, nil }
func (f *fakeCI) RemoveLabel(_, label string) error {
	f.removedLabel = label
	return f.removeErr
}

func okResult(head string) *PRReviewResult {
	return &PRReviewResult{
		PR:               &git.PullRequest{HeadRefOid: head},
		StructuredReview: &state.ReviewOutput{},
	}
}

type ciHarness struct {
	gh       *fakeCI
	result   *PRReviewResult
	reviewEr error
	postErr  error
	reviewed bool
	posted   string // head SHA passed to Post
	out      bytes.Buffer
}

func (h *ciHarness) run() error {
	return RunCI(context.Background(), CIRun{
		PR: "7",
		GH: h.gh,
		Review: func(context.Context) (*PRReviewResult, error) {
			h.reviewed = true
			return h.result, h.reviewEr
		},
		Post: func(head string, _ *state.ReviewOutput) (int, error) {
			h.posted = head
			return 0, h.postErr
		},
		Out: &h.out,
	})
}

func TestRunCI_ReviewsAndPostsWithGateHead(t *testing.T) {
	h := &ciHarness{gh: &fakeCI{states: []git.PRGateState{gateState(headA, false, false)}, local: headA}, result: okResult(headA)}
	if err := h.run(); err != nil {
		t.Fatalf("RunCI: %v", err)
	}
	if h.posted != headA {
		t.Errorf("posted head = %q, want %q", h.posted, headA)
	}
	if h.gh.removedLabel != "" {
		t.Errorf("label removed without a rereview: %q", h.gh.removedLabel)
	}
}

func TestRunCI_SkipsDoNotReview(t *testing.T) {
	for name, gh := range map[string]*fakeCI{
		"draft":            {states: []git.PRGateState{gateState(headA, true, false)}, local: headA},
		"already reviewed": {states: []git.PRGateState{gateState(headA, false, false)}, local: headA, reviews: []git.PRReview{reviewBy(DefaultCIReviewer, ReviewMarker(headA))}},
	} {
		t.Run(name, func(t *testing.T) {
			h := &ciHarness{gh: gh, result: okResult(headA)}
			if err := h.run(); err != nil {
				t.Fatalf("skip must pass the check, got %v", err)
			}
			if h.reviewed || h.posted != "" {
				t.Error("skip must not review or post")
			}
		})
	}
}

func TestRunCI_HeadMovedDoesNotPost(t *testing.T) {
	t.Run("moved during review", func(t *testing.T) {
		gh := &fakeCI{states: []git.PRGateState{gateState(headA, false, false), gateState(headB, false, false)}, local: headA}
		h := &ciHarness{gh: gh, result: okResult(headA)}
		if err := h.run(); err != nil {
			t.Fatalf("head moved must exit 0, got %v", err)
		}
		if h.posted != "" {
			t.Error("must not post a review of a superseded head")
		}
		if !strings.Contains(h.out.String(), "head moved") {
			t.Errorf("output = %q", h.out.String())
		}
	})
	t.Run("pipeline fetched a newer head", func(t *testing.T) {
		gh := &fakeCI{states: []git.PRGateState{gateState(headA, false, false)}, local: headA}
		h := &ciHarness{gh: gh, result: okResult(headB)}
		if err := h.run(); err != nil {
			t.Fatalf("head moved must exit 0, got %v", err)
		}
		if h.posted != "" {
			t.Error("must not post when the reviewed diff is not the gate's head")
		}
	})
}

func TestRunCI_FailsClosed(t *testing.T) {
	gateA := func() *fakeCI {
		return &fakeCI{states: []git.PRGateState{gateState(headA, false, false)}, local: headA}
	}
	partial := okResult(headA)
	partial.StructuredReview.Coverage = &state.ReviewCoverage{Files: []state.FileCoverage{{File: "a.go", Failed: 1}}}

	cases := map[string]*ciHarness{
		"fork":               {gh: &fakeCI{states: []git.PRGateState{gateState(headA, false, true)}, local: headA}, result: okResult(headA)},
		"review error":       {gh: gateA(), reviewEr: errors.New("model down")},
		"no structured":      {gh: gateA(), result: &PRReviewResult{PR: &git.PullRequest{HeadRefOid: headA}}},
		"failed review call": {gh: gateA(), result: partial},
		"post error":         {gh: gateA(), result: okResult(headA), postErr: errors.New("403")},
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			if err := h.run(); err == nil {
				t.Fatal("expected a failing check")
			}
			if name != "post error" && h.posted != "" {
				t.Error("must not post after a failed or partial review")
			}
		})
	}
}

func TestRunCI_RereviewRemovesLabel(t *testing.T) {
	gh := &fakeCI{
		states:  []git.PRGateState{gateState(headB, false, false, CIRereviewLabel)},
		reviews: []git.PRReview{reviewBy(DefaultCIReviewer, ReviewMarker(headA))},
		local:   headB,
	}
	h := &ciHarness{gh: gh, result: okResult(headB)}
	if err := h.run(); err != nil {
		t.Fatalf("RunCI: %v", err)
	}
	if h.posted != headB || gh.removedLabel != CIRereviewLabel {
		t.Errorf("posted=%q removed=%q", h.posted, gh.removedLabel)
	}

	// The review is posted; failing to clear the label only warns.
	gh2 := &fakeCI{states: gh.states, reviews: gh.reviews, local: headB, removeErr: errors.New("403")}
	h2 := &ciHarness{gh: gh2, result: okResult(headB)}
	if err := h2.run(); err != nil {
		t.Fatalf("label removal failure must not fail the check: %v", err)
	}
	if !strings.Contains(h2.out.String(), "warning") {
		t.Errorf("expected a warning, got %q", h2.out.String())
	}
}

func TestRunCI_TrustedOverride(t *testing.T) {
	gh := &fakeCI{
		states:  []git.PRGateState{gateState(headA, false, false)},
		reviews: []git.PRReview{reviewBy("my-app[bot]", ReviewMarker(headA))},
		local:   headA,
	}
	h := &ciHarness{gh: gh, result: okResult(headA)}
	err := RunCI(context.Background(), CIRun{
		PR: "7", Trusted: "my-app[bot]", GH: gh, Out: &h.out,
		Review: func(context.Context) (*PRReviewResult, error) { h.reviewed = true; return h.result, nil },
		Post:   func(string, *state.ReviewOutput) (int, error) { return 0, nil },
	})
	if err != nil || h.reviewed {
		t.Errorf("marker from the configured reviewer should skip: err=%v reviewed=%v", err, h.reviewed)
	}
}
