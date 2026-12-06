package ui

import (
	"fmt"

	"github.com/andreujuanc/prr/internal/state"
)

// ── GitHub writes (comments, reviews) ───────────────────────────────────

// findingKey identifies a finding for the session's posted-findings
// set. It is taken from the finding as listed, before anchoring moves
// its line.
func findingKey(f state.ReviewFinding) string {
	return fmt.Sprintf("%s\x00%d\x00%s", f.File, f.Line, f.Title)
}

// refreshBusyMsg is flashed for actions refused while an `o` refresh
// runs: its DiffHashedMsg syncs m.reviewState with the new diffs and
// replaces the diffs and the head OID, so a chat, review or comment
// started under it would lose its state or mix old and new.
const refreshBusyMsg = "Refreshing — try again in a moment"

// postBlockedReason says why the GitHub write modal asks for can't
// start, or "" when it can. modal == nil is a write with no finding
// (a line comment, the review submit). Non-GitHub actions (pipe, fix)
// are never blocked.
func (m *Model) postBlockedReason(modal *confirmModal) string {
	if modal != nil && modal.action != confirmPublishComment && modal.action != confirmPRComment && modal.action != confirmBatchReview {
		return ""
	}
	if m.githubPosting {
		return "Still posting to GitHub…"
	}
	if m.refreshing {
		// The refresh is about to replace the head OID and the diffs
		// the comment's line was picked from.
		return refreshBusyMsg
	}
	if modal == nil {
		return ""
	}
	switch modal.action {
	case confirmPublishComment, confirmPRComment:
		if modal.finding != nil && m.postedFindings[findingKey(*modal.finding)] {
			return "Finding already posted"
		}
	case confirmBatchReview:
		if len(m.reviewFindings) > 0 && len(m.unpostedFindings(modal.findings)) == 0 {
			return "All findings already posted"
		}
	}
	return ""
}

// openConfirm shows modal, or flashes why its GitHub write can't run.
func (m *Model) openConfirm(modal *confirmModal) {
	if reason := m.postBlockedReason(modal); reason != "" {
		m.flashMsg = reason
		return
	}
	m.confirmOverlay = modal
}

// unpostedFindings returns the findings not yet posted this session.
func (m *Model) unpostedFindings(findings []state.ReviewFinding) []state.ReviewFinding {
	var out []state.ReviewFinding
	for _, f := range findings {
		if !m.postedFindings[findingKey(f)] {
			out = append(out, f)
		}
	}
	return out
}

// startGitHubWrite marks a write in flight; findings are the ones it
// posts. render shows "Posting to GitHub…" while githubPosting is set.
func (m *Model) startGitHubWrite(findings ...state.ReviewFinding) {
	m.githubPosting = true
	m.postingFindingKeys = nil
	for _, f := range findings {
		m.postingFindingKeys = append(m.postingFindingKeys, findingKey(f))
	}
}

// finishGitHubWrite ends the write in flight; on success its findings
// count as posted.
func (m *Model) finishGitHubWrite(err error) {
	if err == nil && len(m.postingFindingKeys) > 0 {
		if m.postedFindings == nil {
			m.postedFindings = make(map[string]bool)
		}
		for _, k := range m.postingFindingKeys {
			m.postedFindings[k] = true
		}
	}
	m.githubPosting = false
	m.postingFindingKeys = nil
}

// canSubmitReview reports whether there is a synthesized review for
// submitReviewToGitHub to submit.
func (m *Model) canSubmitReview() bool {
	return m.reviewState != nil && m.reviewState.Review != nil && m.reviewState.Review.Structured != nil
}

// keepDiffCursorVisible scrolls the diff so the cursor row stays on
// screen after the viewport shrinks (the comment box takes its rows).
func (m *Model) keepDiffCursorVisible() {
	h := m.diffViewport.Height()
	if h <= 0 || m.diffCursor < h {
		return
	}
	before := m.diffViewport.YOffset()
	m.diffViewport.SetYOffset(before + m.diffCursor - h + 1)
	m.diffCursor -= m.diffViewport.YOffset() - before
	m.clampDiffCursor()
}
