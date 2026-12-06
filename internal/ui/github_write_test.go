package ui

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/andreujuanc/prr/internal/git"
	"github.com/andreujuanc/prr/internal/state"
)

// fileDiffModel opens cmd/main.go in the diff pane with a numbered diff
// (parseable by getDiffCursorInfo) longer than the viewport.
func fileDiffModel(t *testing.T) Model {
	t.Helper()
	m := newTestModel(t)
	m.focusedPane = PaneDiff
	m.viewMode = viewModeFile
	m.selectedFile = "cmd/main.go"
	var lines []string
	for i := 1; i <= 200; i++ {
		lines = append(lines, fmt.Sprintf("%4d │ %4d │ code line %d", i, i, i))
	}
	m.diffContent = strings.Join(lines, "\n")
	m.setDiffContent(m.diffContent)
	return m
}

// commentDraftModel has the comment box open on line 3 holding body.
func commentDraftModel(t *testing.T, body string) Model {
	t.Helper()
	m := fileDiffModel(t)
	m.commenting = true
	m.commentLine = 3
	m.commentSide = "RIGHT"
	m.commentInput.Focus()
	m.commentInput.SetValue(body)
	m.syncLayout()
	return m
}

// #3: a comment GitHub rejects must come back as an editable draft,
// not vanish and replace the diff with an error.
func TestCommentPost_ErrorKeepsDraft(t *testing.T) {
	m := commentDraftModel(t, "my draft")
	diffBefore := m.diffViewport.View()

	m = skey(m, "ctrl+s")
	if !m.commenting || m.commentInput.Value() != "my draft" {
		t.Fatalf("while posting the box stays open with the draft; commenting=%v value=%q", m.commenting, m.commentInput.Value())
	}
	if m.commentInput.Focused() {
		t.Error("while posting the box is blurred")
	}
	if !m.githubPosting || !strings.Contains(m.render(), "Posting to GitHub") {
		t.Errorf("posting should show in flight; githubPosting=%v", m.githubPosting)
	}
	m = key(m, 'x')
	if m.commentInput.Value() != "my draft" {
		t.Errorf("typing while posting must not edit the draft; value = %q", m.commentInput.Value())
	}

	m = updateMsg(m, CommentCreatedMsg{Err: errors.New("422 line not in diff")})
	if !m.commenting || !m.commentInput.Focused() || m.commentInput.Value() != "my draft" {
		t.Errorf("on error the draft reopens for editing; commenting=%v focused=%v value=%q",
			m.commenting, m.commentInput.Focused(), m.commentInput.Value())
	}
	if !strings.Contains(m.flashErr, "422 line not in diff") {
		t.Errorf("error should be flashed as an error, flashErr = %q", m.flashErr)
	}
	if strings.Contains(m.diffViewport.View(), "Error posting comment") {
		t.Error("error must not replace the diff")
	}
	if !strings.Contains(m.diffViewport.View(), strings.Split(diffBefore, "\n")[0]) {
		t.Error("diff content should be kept")
	}
	if m.githubPosting {
		t.Error("the write is over once the result arrives")
	}
}

// A post whose gh hung until the write timeout must end like any other
// failed post: the draft back for editing, the error flashed, and the
// posting lock released so the user can retry.
func TestCommentPost_TimeoutKeepsDraftAndAllowsRetry(t *testing.T) {
	m := commentDraftModel(t, "my draft")
	m = skey(m, "ctrl+s")
	if !m.githubPosting {
		t.Fatal("ctrl+s should start posting")
	}

	m = updateMsg(m, CommentCreatedMsg{Err: errors.New("failed to create comment: gh api timed out after 30s")})
	if !m.commenting || !m.commentInput.Focused() || m.commentInput.Value() != "my draft" {
		t.Errorf("on timeout the draft reopens for editing; commenting=%v focused=%v value=%q",
			m.commenting, m.commentInput.Focused(), m.commentInput.Value())
	}
	if !strings.Contains(m.flashErr, "timed out after 30s") {
		t.Errorf("the timeout should be flashed as an error, flashErr = %q", m.flashErr)
	}
	if m.githubPosting {
		t.Fatal("a timed-out write must release the posting lock")
	}

	m = skey(m, "ctrl+s")
	if !m.githubPosting {
		t.Error("after a timeout ctrl+s should post the draft again")
	}
}

func TestCommentPost_SuccessClosesBox(t *testing.T) {
	m := commentDraftModel(t, "looks good")
	m = skey(m, "ctrl+s")
	m = updateMsg(m, CommentCreatedMsg{Comment: &git.ReviewComment{Path: "cmd/main.go", Line: 3, Body: "looks good"}})
	if m.commenting || m.commentInput.Value() != "" {
		t.Errorf("on success the box closes and resets; commenting=%v value=%q", m.commenting, m.commentInput.Value())
	}
	if m.flashMsg != "Comment posted" {
		t.Errorf("flash = %q, want %q", m.flashMsg, "Comment posted")
	}
	if len(m.comments["cmd/main.go"]) != 1 {
		t.Error("posted comment should be added to local state")
	}
}

// #21: c can't start a second comment while a write is in flight.
func TestComment_RefusedWhilePosting(t *testing.T) {
	m := fileDiffModel(t)
	m.githubPosting = true
	m = key(m, 'c')
	if m.commenting {
		t.Error("c must not open a comment while a GitHub write is in flight")
	}
	if m.flashMsg == "" {
		t.Error("refusal should be flashed")
	}
}

// #4: ctrl+s with only a run marker (no synthesized review) must not
// open the submit modal, which would render nothing and swallow keys.
func TestSubmitReview_NothingToSubmit(t *testing.T) {
	m := newTestModel(t)
	m.focusedPane = PaneFileList
	m.reviewState.LastReview = &state.ReviewMeta{}
	m = skey(m, "ctrl+s")
	if m.showSubmitReview {
		t.Error("submit modal must not open without a synthesized review")
	}
	if m.flashMsg != "Nothing to submit" {
		t.Errorf("flash = %q, want %q", m.flashMsg, "Nothing to submit")
	}

	m.reviewState.Review = &state.AIReview{Structured: &state.ReviewOutput{Verdict: "comment"}}
	m = skey(m, "ctrl+s")
	if !m.showSubmitReview {
		t.Error("submit modal should open with a synthesized review")
	}
}

// #21: a successful submit flashes; it must not wipe the chat.
func TestSubmitReview_SuccessKeepsChat(t *testing.T) {
	m := newTestModel(t)
	m.reviewState.Review = &state.AIReview{Structured: &state.ReviewOutput{Verdict: "comment"}}
	const chatMarker = "<<chat-history>>"
	m.chatViewport.SetContent(chatMarker)

	if m.submitReviewToGitHub() == nil {
		t.Fatal("precondition: submit should start")
	}
	if !m.githubPosting || !strings.Contains(m.render(), "Posting to GitHub") {
		t.Errorf("submit should show in flight; githubPosting=%v", m.githubPosting)
	}
	if m.submitReviewToGitHub() != nil {
		t.Error("a second submit while the first is in flight must be refused")
	}

	m = updateMsg(m, SubmitReviewMsg{})
	if !strings.Contains(m.chatViewport.View(), chatMarker) {
		t.Error("submit success must not overwrite the chat")
	}
	if !strings.Contains(m.flashMsg, "submitted") {
		t.Errorf("flash = %q, want a success message", m.flashMsg)
	}
}

// #21: repeat confirms while a write is in flight post nothing.
func TestConfirmAction_RefusedWhilePosting(t *testing.T) {
	m := newTestModel(t)
	f := state.ReviewFinding{Title: "bug", File: "cmd/main.go", Line: 2}
	m.confirmOverlay = &confirmModal{action: confirmPRComment, finding: &f}
	if m.executeConfirmAction() == nil {
		t.Fatal("precondition: first post should start")
	}
	m.confirmOverlay = nil // as Update does after Enter
	if !m.githubPosting || !strings.Contains(m.render(), "Posting to GitHub") {
		t.Errorf("post should show in flight; githubPosting=%v", m.githubPosting)
	}
	g := state.ReviewFinding{Title: "other", File: "cmd/main.go", Line: 1}
	m.confirmOverlay = &confirmModal{action: confirmPRComment, finding: &g}
	if m.executeConfirmAction() != nil {
		t.Error("a second post while one is in flight must be refused")
	}
}

// #21: a finding posted this session isn't offered again — neither on
// its own (c) nor in the batch review (C).
func TestPostedFindings_NotPostedTwice(t *testing.T) {
	m := newTestModel(t)
	posted := state.ReviewFinding{Severity: "high", Title: "posted", File: "cmd/main.go", Line: 2}
	other := state.ReviewFinding{Severity: "medium", Title: "other", File: "cmd/main.go", Line: 1}
	m.reviewState.Review = &state.AIReview{Summary: "done"} // the findings come from a review
	m.reviewFindings = []state.ReviewFinding{posted, other}
	m.focusedPane = PaneChat
	m.aiPanelTab = tabReview
	m.reviewCursor = 0

	m = key(m, 'c')
	if m.confirmOverlay == nil {
		t.Fatal("precondition: c opens the confirm modal")
	}
	m = skey(m, "enter")
	m = updateMsg(m, FindingPublishedMsg{Finding: state.ReviewFinding{Title: "posted", File: "cmd/main.go", Line: 3}}) // anchored line

	m = key(m, 'c')
	if m.confirmOverlay != nil {
		t.Error("c on an already posted finding must not open the modal")
	}
	if m.flashMsg != "Finding already posted" {
		t.Errorf("flash = %q, want %q", m.flashMsg, "Finding already posted")
	}

	if got := m.newBatchReviewModal().findings; len(got) != 1 || got[0].Title != "other" {
		t.Errorf("batch modal findings = %+v, want only the unposted one", got)
	}
	m = key(m, 'C')
	if m.confirmOverlay == nil {
		t.Fatal("C should still offer the unposted finding")
	}
	m = skey(m, "enter")
	m = updateMsg(m, FindingsBatchPublishedMsg{Count: 1})

	m = key(m, 'C')
	if m.confirmOverlay != nil {
		t.Error("C with every finding posted must not open the modal")
	}
	if m.flashMsg != "All findings already posted" {
		t.Errorf("flash = %q, want %q", m.flashMsg, "All findings already posted")
	}
}

// #15: opening the comment box on the bottom row must keep that row
// on screen (the box takes rows from the diff).
func TestComment_KeepsCursorRowVisible(t *testing.T) {
	m := fileDiffModel(t)
	m.diffViewport.SetYOffset(10)
	m.diffCursor = m.diffViewport.Height() - 1
	want := m.getDiffCursorInfo().line
	if want == 0 {
		t.Fatal("precondition: cursor on a numbered diff line")
	}

	m = key(m, 'c')
	if !m.commenting || m.commentLine != want {
		t.Fatalf("precondition: commenting on line %d; commenting=%v line=%d", want, m.commenting, m.commentLine)
	}
	if m.diffCursor >= m.diffViewport.Height() {
		t.Errorf("cursor row %d is hidden under the comment box (viewport height %d)", m.diffCursor, m.diffViewport.Height())
	}
	if got := m.getDiffCursorInfo().line; got != want {
		t.Errorf("cursor shows line %d, want the commented line %d", got, want)
	}
}

// #20: Esc on a non-empty draft asks first; a second Esc discards.
func TestCommentMode_EscConfirmsDiscard(t *testing.T) {
	m := commentDraftModel(t, "half-written thought")

	m = skey(m, "esc")
	if !m.commenting || m.commentInput.Value() != "half-written thought" {
		t.Fatal("first Esc on a draft must not discard it")
	}
	if m.flashMsg != "Esc again to discard draft" {
		t.Errorf("flash = %q", m.flashMsg)
	}

	// Any other key disarms: the next Esc asks again.
	m = key(m, '!')
	m = skey(m, "esc")
	if !m.commenting {
		t.Fatal("Esc after another key must ask again, not discard")
	}

	m = skey(m, "esc")
	if m.commenting || m.commentInput.Value() != "" {
		t.Errorf("second Esc discards the draft; commenting=%v value=%q", m.commenting, m.commentInput.Value())
	}
}

// "Posting to GitHub…" used to be a plain flash: the next key or an
// older flash's dismiss timer cleared it while gh still ran. It shows
// for the whole post.
func TestPostingStatus_StaysForWholePost(t *testing.T) {
	m := newTestModel(t)
	m.focusedPane = PaneFileList
	f := state.ReviewFinding{Title: "bug", File: "cmd/main.go", Line: 2}
	m.confirmOverlay = &confirmModal{action: confirmPRComment, finding: &f}
	m.setFlash("an earlier flash")
	if m.executeConfirmAction() == nil {
		t.Fatal("precondition: post should start")
	}
	m.confirmOverlay = nil // as Update does after Enter
	m = key(m, 'j')
	m = updateMsg(m, flashDismissMsg{seq: m.flashSeq})
	if !strings.Contains(m.render(), "Posting to GitHub") {
		t.Error("the posting status went away while posting")
	}
	m = updateMsg(m, PRCommentPostedMsg{Finding: f})
	if strings.Contains(m.render(), "Posting to GitHub") {
		t.Error("the posting status stayed after the post")
	}
}

// An older flash's timer must not clear a newer flash.
func TestFlash_OldTimerKeepsNewerFlash(t *testing.T) {
	m := newTestModel(t)
	m.setFlash("old")
	old := m.flashSeq
	m.setFlash("new")
	m = updateMsg(m, flashDismissMsg{seq: old})
	if m.flashMsg != "new" {
		t.Errorf("flash = %q, the old timer cleared the newer flash", m.flashMsg)
	}
	m = updateMsg(m, flashDismissMsg{seq: m.flashSeq})
	if m.flashMsg != "" {
		t.Errorf("flash = %q, its own timer should clear it", m.flashMsg)
	}
}

// While a line comment posts every key but F1 is refused: the footer
// used to still offer "Ctrl+S post" and "Esc cancel".
func TestCommentPost_FooterWhilePosting(t *testing.T) {
	m := commentDraftModel(t, "nit")
	m = skey(m, "ctrl+s")
	if !m.githubPosting {
		t.Fatal("precondition: the comment should be posting")
	}
	f := footerText(m)
	if strings.Contains(f, "Ctrl+S") || strings.Contains(f, "Esc") {
		t.Errorf("footer offers keys refused while posting: %q", f)
	}
}
