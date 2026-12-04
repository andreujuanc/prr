package review

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"

	"github.com/andreujuanc/prr/internal/git"
	"github.com/andreujuanc/prr/internal/state"
)

// `prr review --ci`: the required-check mode run by a central workflow
// (GitHub org ruleset). The first run reviews the whole PR; every later
// push gets an incremental review of what changed since the last prr
// review. It fails closed, and uses a hidden marker in each posted
// review to remember the commit it reviewed.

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

// latestTrustedMarker returns the head SHA recorded by the most
// recently submitted review authored by trusted that carries a marker
// ("" when there is none). Markers anyone else posted are ignored:
// otherwise pasting a marker into a review would skip the required
// review.
func latestTrustedMarker(reviews []git.PRReview, trusted string) string {
	var latest string
	var latestReview git.PRReview
	for _, r := range reviews {
		if r.User.Login != trusted {
			continue
		}
		m := reviewMarkerRe.FindAllStringSubmatch(r.Body, -1)
		if len(m) == 0 {
			continue
		}
		// The API lists reviews oldest first; on equal (or missing)
		// times the later one wins.
		if latest == "" || !r.SubmittedAt.Before(latestReview.SubmittedAt) {
			latest, latestReview = m[len(m)-1][1], r
		}
	}
	return latest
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
	// Since is set for an incremental review: the commit of the last
	// prr review. Empty means a full review.
	Since string
}

// DecideCIGate decides, before any model call, whether and how this run
// reviews the PR. localHead is the commit checked out for the run;
// checkSince is git.CheckSince (whether the last reviewed commit can be
// diffed against the head).
func DecideCIGate(st git.PRGateState, reviews []git.PRReview, localHead, trusted string, checkSince func(since, head string) error) CIGate {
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

	last := latestTrustedMarker(reviews, trusted)
	switch {
	case last == "":
		return CIGate{Action: CIReview, HeadSHA: head, Message: "reviewing " + short(head)}
	case last == head:
		return CIGate{Action: CISkip, HeadSHA: head, Message: "already reviewed: " + short(head)}
	}
	if err := checkSince(last, head); err != nil {
		why := "it is not in the head's history (rebased or force-pushed?)"
		if errors.Is(err, git.ErrSinceMissing) {
			why = "it is not in this checkout (force-pushed away, or a shallow checkout: use fetch-depth: 0)"
		} else if !errors.Is(err, git.ErrSinceNotAncestor) {
			why = err.Error()
		}
		return CIGate{Action: CIReview, HeadSHA: head, Message: fmt.Sprintf(
			"reviewing %s in full: cannot diff from the last reviewed commit %s: %s", short(head), short(last), why)}
	}
	return CIGate{Action: CIReview, HeadSHA: head, Since: last, Message: fmt.Sprintf(
		"incremental review of %s..%s", short(last), short(head))}
}

// CIGitHub is the GitHub/git access --ci needs; the real implementation
// shells out to gh and git (see internal/git/ci.go).
type CIGitHub interface {
	GateState(pr string) (git.PRGateState, error)
	Reviews(pr string) ([]git.PRReview, error)
	LocalHead() (string, error)
	CheckSince(since, head string) error
}

// GhCI is the CIGitHub backed by the gh and git CLIs.
type GhCI struct{}

func (GhCI) GateState(pr string) (git.PRGateState, error) { return git.FetchPRGateState(pr) }
func (GhCI) Reviews(pr string) ([]git.PRReview, error)    { return git.FetchPRReviews(pr) }
func (GhCI) LocalHead() (string, error)                   { return git.LocalHead() }
func (GhCI) CheckSince(since, head string) error          { return git.CheckSince(since, head) }

// CIRun wires one --ci run.
type CIRun struct {
	PR      string
	Trusted string // login whose markers count; DefaultCIReviewer if empty
	GH      CIGitHub
	// Review runs the review pipeline; since is PRReviewOptions.Since
	// ("" = full review).
	Review func(ctx context.Context, since string) (*PRReviewResult, error)
	// Post posts the review for headSHA (PostStructuredReview).
	Post func(headSHA string, sr *state.ReviewOutput, scope ReviewScope) (int, error)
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
	gate := DecideCIGate(st, reviews, local, trusted, r.GH.CheckSince)
	switch gate.Action {
	case CISkip:
		say("%s", gate.Message)
		return nil
	case CIFail:
		return fmt.Errorf("%s", gate.Message)
	}
	say("%s", gate.Message)

	res, err := r.Review(ctx, gate.Since)
	if gate.Since != "" && errors.Is(err, ErrNothingToReview) {
		// Not posting leaves the marker where it was: the next push
		// diffs from it again and still covers everything.
		say("nothing new to review since %s", shortSHA(gate.Since))
		return nil
	}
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

	var scope ReviewScope
	if gate.Since != "" {
		scope = ReviewScope{Since: gate.Since, Files: res.FilesReviewed}
	}
	n, err := r.Post(gate.HeadSHA, res.StructuredReview, scope)
	if err != nil {
		return fmt.Errorf("posting review: %w", err)
	}
	say("posted review of %s (%d finding(s), %d inline comment(s))", short(gate.HeadSHA), len(res.StructuredReview.Findings), n)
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
