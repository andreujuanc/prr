package review

import (
	"context"
	"fmt"
	"io"
	"regexp"

	"github.com/andreujuanc/prr/internal/git"
	"github.com/andreujuanc/prr/internal/state"
)

// `prr review --ci`: the required-check mode run by a central workflow
// (GitHub org ruleset). It reviews each PR once, fails closed, and uses
// a hidden marker in the posted review to remember what it reviewed.

// CIRereviewLabel asks --ci for a fresh review of a PR it already
// reviewed. It is one-shot: removed after the new review is posted.
const CIRereviewLabel = "prr:rereview"

// DefaultCIReviewer is the login whose reviews --ci trusts as its own:
// reviews posted with the Actions job token. Override with
// PRR_CI_REVIEWER when the workflow posts as another identity.
const DefaultCIReviewer = "github-actions[bot]"

// ReviewMarker is the hidden line every posted review ends with,
// recording the head commit that was reviewed.
func ReviewMarker(headSHA string) string {
	return "<!-- prr-review head=" + headSHA + " -->"
}

var reviewMarkerRe = regexp.MustCompile(`<!-- prr-review head=([0-9a-f]{7,64}) -->`)

// trustedReviewedHeads returns the head SHAs recorded by markers in
// reviews authored by trusted. Markers anyone else posted are ignored:
// otherwise pasting the marker into a review would skip the required
// review.
func trustedReviewedHeads(reviews []git.PRReview, trusted string) map[string]bool {
	heads := map[string]bool{}
	for _, r := range reviews {
		if r.User.Login != trusted {
			continue
		}
		for _, m := range reviewMarkerRe.FindAllStringSubmatch(r.Body, -1) {
			heads[m[1]] = true
		}
	}
	return heads
}

// CIAction is what the gate decided.
type CIAction int

const (
	CIReview CIAction = iota // run the review and post it
	CISkip                   // nothing to do: exit 0
	CIFail                   // cannot review: exit non-zero
)

// CIGate is the gate decision for one run.
type CIGate struct {
	Action  CIAction
	Message string
	HeadSHA string
	// Rereview is set when the review runs because of CIRereviewLabel;
	// the label is removed once the review is posted.
	Rereview bool
}

// DecideCIGate decides, before any model call, whether this run reviews
// the PR. localHead is the commit checked out for the run.
func DecideCIGate(st git.PRGateState, reviews []git.PRReview, localHead, trusted string) CIGate {
	head := st.HeadRefOid
	switch {
	case st.IsDraft:
		return CIGate{Action: CISkip, Message: "skipped: draft PR", HeadSHA: head}
	case st.IsCrossRepository:
		return CIGate{Action: CIFail, HeadSHA: head, Message: "PR is from a fork: the Actions token cannot use Copilot or post reviews for fork PRs. " +
			"An admin can bypass the required check, or the branch can be pushed to this repository."}
	case localHead != head:
		// Either a newer commit was pushed (its own run reviews it) or
		// the workflow checks out the wrong commit (e.g. the default
		// merge ref). Failing is safe in both cases: a stale commit's
		// check does not gate merging, and a misconfigured checkout must
		// not pass without a review.
		return CIGate{Action: CIFail, HeadSHA: head, Message: fmt.Sprintf(
			"checked-out commit %s is not the PR head %s: check out ref ${{ github.event.pull_request.head.sha }} (if a newer commit was pushed, its run reviews it)",
			short(localHead), short(head))}
	}

	reviewed := trustedReviewedHeads(reviews, trusted)
	if reviewed[head] {
		return CIGate{Action: CISkip, HeadSHA: head, Message: "already reviewed: " + short(head)}
	}
	if len(reviewed) > 0 {
		if !st.HasLabel(CIRereviewLabel) {
			return CIGate{Action: CISkip, HeadSHA: head, Message: fmt.Sprintf("already reviewed (add the %q label and push or re-run to review again)", CIRereviewLabel)}
		}
		return CIGate{Action: CIReview, HeadSHA: head, Rereview: true, Message: fmt.Sprintf("re-reviewing %s (%q label)", short(head), CIRereviewLabel)}
	}
	return CIGate{Action: CIReview, HeadSHA: head, Message: "reviewing " + short(head)}
}

// CIGitHub is the GitHub/git access --ci needs; the real implementation
// shells out to gh and git (see internal/git/ci.go).
type CIGitHub interface {
	GateState(pr string) (git.PRGateState, error)
	Reviews(pr string) ([]git.PRReview, error)
	LocalHead() (string, error)
	RemoveLabel(pr, label string) error
}

// GhCI is the CIGitHub backed by the gh and git CLIs.
type GhCI struct{}

func (GhCI) GateState(pr string) (git.PRGateState, error) { return git.FetchPRGateState(pr) }
func (GhCI) Reviews(pr string) ([]git.PRReview, error)    { return git.FetchPRReviews(pr) }
func (GhCI) LocalHead() (string, error)                   { return git.LocalHead() }
func (GhCI) RemoveLabel(pr, label string) error           { return git.RemovePRLabel(pr, label) }

// CIRun wires one --ci run.
type CIRun struct {
	PR      string
	Trusted string // login whose markers count; DefaultCIReviewer if empty
	GH      CIGitHub
	// Review runs the review pipeline.
	Review func(ctx context.Context) (*PRReviewResult, error)
	// Post posts the review for headSHA (PostStructuredReview).
	Post func(headSHA string, sr *state.ReviewOutput) (int, error)
	Out  io.Writer // progress / outcome lines
}

// RunCI runs the gate, the review and the post. A nil error means the
// check passes (reviewed and posted, or nothing to do); any error must
// fail the check.
func RunCI(ctx context.Context, r CIRun) error {
	trusted := r.Trusted
	if trusted == "" {
		trusted = DefaultCIReviewer
	}
	say := func(format string, a ...any) { fmt.Fprintf(r.Out, "prr --ci: "+format+"\n", a...) }

	st, err := r.GH.GateState(r.PR)
	if err != nil {
		return fmt.Errorf("fetching PR state: %w", err)
	}
	var reviews []git.PRReview
	var local string
	if !st.IsDraft && !st.IsCrossRepository {
		if reviews, err = r.GH.Reviews(r.PR); err != nil {
			return fmt.Errorf("fetching PR reviews: %w", err)
		}
		if local, err = r.GH.LocalHead(); err != nil {
			return err
		}
	}
	gate := DecideCIGate(st, reviews, local, trusted)
	switch gate.Action {
	case CISkip:
		say("%s", gate.Message)
		return nil
	case CIFail:
		return fmt.Errorf("%s", gate.Message)
	}
	say("%s", gate.Message)

	res, err := r.Review(ctx)
	if err != nil {
		return fmt.Errorf("review failed: %w", err)
	}
	if err := ciReviewComplete(res); err != nil {
		return err
	}

	// Only post a review of the commit the gate saw: the pipeline
	// fetched the PR again, and the head can move at any point.
	if res.PR.HeadRefOid != gate.HeadSHA {
		say("head moved; newer run will review")
		return nil
	}
	now, err := r.GH.GateState(r.PR)
	if err != nil {
		return fmt.Errorf("re-fetching PR head: %w", err)
	}
	if now.HeadRefOid != gate.HeadSHA {
		say("head moved; newer run will review")
		return nil
	}

	n, err := r.Post(gate.HeadSHA, res.StructuredReview)
	if err != nil {
		return fmt.Errorf("posting review: %w", err)
	}
	say("posted review of %s (%d finding(s), %d inline comment(s))", short(gate.HeadSHA), len(res.StructuredReview.Findings), n)

	if gate.Rereview {
		if err := r.GH.RemoveLabel(r.PR, CIRereviewLabel); err != nil {
			say("warning: could not remove the %q label: %v", CIRereviewLabel, err)
		}
	}
	return nil
}

// ciReviewComplete fails a run whose review is not a complete answer: no
// structured output, or review calls that failed. Posting it would mark
// the PR reviewed (and pass the check) on a partial review.
func ciReviewComplete(res *PRReviewResult) error {
	if res == nil || res.PR == nil || res.StructuredReview == nil {
		return fmt.Errorf("review produced no structured result")
	}
	if cov := res.StructuredReview.Coverage; cov != nil {
		failed := 0
		for _, f := range cov.Files {
			failed += f.Failed
		}
		if failed > 0 {
			return fmt.Errorf("%d review call(s) failed; not posting a partial review (re-run the job)", failed)
		}
	}
	return nil
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
