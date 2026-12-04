package review

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/andreujuanc/prr/internal/git"
	"github.com/andreujuanc/prr/internal/state"
)

const (
	headA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	headB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	headC = "cccccccccccccccccccccccccccccccccccccccc"
)

func gateState(head string, draft, fork bool) git.PRGateState {
	return git.PRGateState{HeadRefOid: head, IsDraft: draft, IsCrossRepository: fork}
}

func reviewBy(login, body string) git.PRReview {
	r := git.PRReview{Body: body}
	r.User.Login = login
	return r
}

// markerReview is a trusted --ci review of head, submitted at minute m.
func markerReview(head string, m int) git.PRReview {
	r := reviewBy(DefaultCIReviewer, "## AI Review Summary\n\n"+ReviewMarker(head))
	r.SubmittedAt = time.Date(2026, 12, 4, 10, m, 0, 0, time.UTC)
	return r
}

// ancestorsOf builds a CheckSince fake: the listed commits are
// ancestors of the head; anything else is not.
func ancestorsOf(shas ...string) func(since, head string) error {
	return func(since, _ string) error {
		for _, s := range shas {
			if s == since {
				return nil
			}
		}
		return fmt.Errorf("%s: %w", since, git.ErrSinceNotAncestor)
	}
}

func TestDecideCIGate(t *testing.T) {
	bot := DefaultCIReviewer
	tests := []struct {
		name      string
		st        git.PRGateState
		reviews   []git.PRReview
		local     string
		ancestors []string
		want      CIAction
		since     string // expected incremental base ("" = full review)
	}{
		{name: "draft skips", st: gateState(headA, true, false), local: headA, want: CISkip},
		// Forks: the Actions token cannot post or use Copilot, so the
		// required check must fail (admins bypass), never pass silently.
		{name: "fork fails", st: gateState(headA, false, true), local: headA, want: CIFail},
		{name: "no marker: full review", st: gateState(headA, false, false), local: headA, want: CIReview},
		// A checkout that is not the PR head (stale run or wrong ref)
		// must not review — and must not pass either.
		{name: "local checkout not PR head fails", st: gateState(headA, false, false), local: headB, want: CIFail},
		{name: "marker on head: already reviewed", st: gateState(headB, false, false),
			reviews: []git.PRReview{markerReview(headB, 1)}, local: headB, want: CISkip},
		// New commits since the last review: review just those.
		{name: "older marker: incremental", st: gateState(headB, false, false),
			reviews: []git.PRReview{markerReview(headA, 1)}, local: headB, ancestors: []string{headA},
			want: CIReview, since: headA},
		// The latest trusted review decides, whatever the list order.
		{name: "latest marker by submit time", st: gateState(headC, false, false),
			reviews: []git.PRReview{markerReview(headB, 2), markerReview(headA, 1)}, local: headC, ancestors: []string{headA, headB},
			want: CIReview, since: headB},
		// Anyone can paste the marker; only the CI identity's counts,
		// or the required review could be bypassed (or shrunk to an
		// incremental one).
		{name: "untrusted marker ignored", st: gateState(headB, false, false),
			reviews: []git.PRReview{reviewBy("mallory", ReviewMarker(headB)), reviewBy("mallory", ReviewMarker(headA))},
			local:   headB, ancestors: []string{headA}, want: CIReview},
		// Rebase / force-push: the reviewed commit is not in the head's
		// history, so a diff from it means nothing: review in full.
		{name: "marker not an ancestor: full review", st: gateState(headB, false, false),
			reviews: []git.PRReview{markerReview(headA, 1)}, local: headB, want: CIReview},
		{name: "reviews without a marker don't count", st: gateState(headB, false, false),
			reviews: []git.PRReview{markerReview(headA, 1), reviewBy(bot, "a comment from the bot")}, local: headB, ancestors: []string{headA},
			want: CIReview, since: headA},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := DecideCIGate(tt.st, tt.reviews, tt.local, bot, ancestorsOf(tt.ancestors...))
			if got.Action != tt.want || got.Since != tt.since {
				t.Errorf("got action=%v since=%q (%q), want action=%v since=%q", got.Action, got.Since, got.Message, tt.want, tt.since)
			}
		})
	}
}

func TestDecideCIGate_FallbackSaysWhy(t *testing.T) {
	missing := func(since, _ string) error { return fmt.Errorf("%s: %w", since, git.ErrSinceMissing) }
	got := DecideCIGate(gateState(headB, false, false), []git.PRReview{markerReview(headA, 1)}, headB, DefaultCIReviewer, missing)
	if got.Action != CIReview || got.Since != "" || !strings.Contains(got.Message, "fetch-depth: 0") {
		t.Errorf("missing marker commit: %+v", got)
	}
	got = DecideCIGate(gateState(headB, false, false), []git.PRReview{markerReview(headA, 1)}, headB, DefaultCIReviewer, ancestorsOf())
	if !strings.Contains(got.Message, "in full") || !strings.Contains(got.Message, "rebased or force-pushed") {
		t.Errorf("non-ancestor message = %q", got.Message)
	}
}

// fakeCI is a scripted CIGitHub: successive GateState calls return
// states[0], states[1], … (the last one repeats).
type fakeCI struct {
	states    []git.PRGateState
	calls     int
	reviews   []git.PRReview
	local     string
	ancestors []string
}

func (f *fakeCI) GateState(string) (git.PRGateState, error) {
	i := min(f.calls, len(f.states)-1)
	f.calls++
	return f.states[i], nil
}
func (f *fakeCI) Reviews(string) ([]git.PRReview, error) { return f.reviews, nil }
func (f *fakeCI) LocalHead() (string, error)             { return f.local, nil }
func (f *fakeCI) CheckSince(since, head string) error {
	return ancestorsOf(f.ancestors...)(since, head)
}

func okResult(head string) *PRReviewResult {
	return &PRReviewResult{
		PR:               &git.PullRequest{HeadRefOid: head},
		StructuredReview: &state.ReviewOutput{},
	}
}

type ciHarness struct {
	gh          *fakeCI
	result      *PRReviewResult
	reviewEr    error
	postErr     error
	reviewed    bool
	reviewSince string // since passed to Review
	posted      string // head SHA passed to Post
	postScope   ReviewScope
	out         bytes.Buffer
}

func (h *ciHarness) run() error {
	return RunCI(context.Background(), CIRun{
		PR: "7",
		GH: h.gh,
		Review: func(_ context.Context, since string) (*PRReviewResult, error) {
			h.reviewed, h.reviewSince = true, since
			return h.result, h.reviewEr
		},
		Post: func(head string, _ *state.ReviewOutput, scope ReviewScope) (int, error) {
			h.posted, h.postScope = head, scope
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
	if h.posted != headA || h.reviewSince != "" || h.postScope != (ReviewScope{}) {
		t.Errorf("posted=%q since=%q scope=%+v, want a full review of %q", h.posted, h.reviewSince, h.postScope, headA)
	}
}

// A push after the first review is reviewed from the last marker and
// posted as an incremental review recording the new head.
func TestRunCI_IncrementalReview(t *testing.T) {
	gh := &fakeCI{
		states:    []git.PRGateState{gateState(headB, false, false)},
		reviews:   []git.PRReview{markerReview(headA, 1)},
		local:     headB,
		ancestors: []string{headA},
	}
	res := okResult(headB)
	res.FilesReviewed = 2
	h := &ciHarness{gh: gh, result: res}
	if err := h.run(); err != nil {
		t.Fatalf("RunCI: %v", err)
	}
	if h.reviewSince != headA {
		t.Errorf("review since = %q, want %q", h.reviewSince, headA)
	}
	if h.posted != headB || h.postScope != (ReviewScope{Since: headA, Files: 2}) {
		t.Errorf("posted=%q scope=%+v", h.posted, h.postScope)
	}
}

// Nothing new (e.g. the push only merged the base branch): pass the
// check without posting, so the marker stays on the older commit.
func TestRunCI_NothingNewPassesWithoutPosting(t *testing.T) {
	gh := &fakeCI{
		states:    []git.PRGateState{gateState(headB, false, false)},
		reviews:   []git.PRReview{markerReview(headA, 1)},
		local:     headB,
		ancestors: []string{headA},
	}
	h := &ciHarness{gh: gh, reviewEr: fmt.Errorf("%w since aaaaaaa", ErrNothingToReview)}
	if err := h.run(); err != nil {
		t.Fatalf("empty delta must pass the check, got %v", err)
	}
	if h.posted != "" {
		t.Error("empty delta must not post")
	}
	if !strings.Contains(h.out.String(), "nothing new to review since aaaaaaa") {
		t.Errorf("output = %q", h.out.String())
	}

	// A full review has no "nothing new": the same error fails closed.
	full := &ciHarness{gh: &fakeCI{states: []git.PRGateState{gateState(headA, false, false)}, local: headA}, reviewEr: ErrNothingToReview}
	if err := full.run(); err == nil {
		t.Error("full review: ErrNothingToReview must fail the check")
	}
}

func TestRunCI_SkipsDoNotReview(t *testing.T) {
	for name, gh := range map[string]*fakeCI{
		"draft":            {states: []git.PRGateState{gateState(headA, true, false)}, local: headA},
		"already reviewed": {states: []git.PRGateState{gateState(headA, false, false)}, local: headA, reviews: []git.PRReview{markerReview(headA, 1)}},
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

func TestRunCI_TrustedOverride(t *testing.T) {
	gh := &fakeCI{
		states:  []git.PRGateState{gateState(headA, false, false)},
		reviews: []git.PRReview{reviewBy("my-app[bot]", ReviewMarker(headA))},
		local:   headA,
	}
	h := &ciHarness{gh: gh, result: okResult(headA)}
	err := RunCI(context.Background(), CIRun{
		PR: "7", Trusted: "my-app[bot]", GH: gh, Out: &h.out,
		Review: func(context.Context, string) (*PRReviewResult, error) { h.reviewed = true; return h.result, nil },
		Post:   func(string, *state.ReviewOutput, ReviewScope) (int, error) { return 0, nil },
	})
	if err != nil || h.reviewed {
		t.Errorf("marker from the configured reviewer should skip: err=%v reviewed=%v", err, h.reviewed)
	}
}
