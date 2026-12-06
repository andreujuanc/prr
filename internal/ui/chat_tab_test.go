package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/andreujuanc/prr/internal/state"
)

// With no review and no tasks the AI panel is titled "Chat" and has no
// tabs to cycle to, so it must be the chat: history, input, typing. It
// used to stay on the (empty) Review tab, the zero value: the user
// focused the panel and had nothing to type into, on every new PR.
// These tests start the model the way a session does and never set the
// tab by hand.

// sessionModel starts a model the way prr does: NewModel, the window
// size, the PR, then the diff hashes with a state that has no review
// and no tasks. Commands are not run (they shell out to gh and git).
// Enter can send: an AI client and a program are set.
func sessionModel(t *testing.T) (Model, *recordingClient) {
	t.Helper()
	t.Chdir(t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", "")
	prev := program
	program = tea.NewProgram(nil)
	t.Cleanup(func() { program = prev })

	client := &recordingClient{}
	m := NewModel("999", client, nil, 1, 3, false)
	m = updateMsg(m, tea.WindowSizeMsg{Width: 160, Height: 50})
	m = updateMsg(m, PRFetchedMsg{PR: testPR()})
	m = updateMsg(m, DiffHashedMsg{State: testState(), RawDiffs: testDiffs()})
	if m.hasReview() || len(m.tasks) > 0 {
		t.Fatal("precondition: a fresh PR has no review and no tasks")
	}
	return m, client
}

// selectFile moves the file tree cursor down with j until path is
// selected, then delivers the debounced preview tick, as the user would.
func selectFile(t *testing.T, m Model, path string) Model {
	t.Helper()
	for i := 0; i < 30 && m.fileTree.selectedPath() != path; i++ {
		m = key(m, 'j')
	}
	m = updateMsg(m, previewTickMsg{seq: m.previewSeq})
	if m.selectedFile != path {
		t.Fatalf("j never opened %s (cursor at %q)", path, m.fileTree.selectedPath())
	}
	return m
}

// focusAIPane presses Tab until the AI pane has focus.
func focusAIPane(t *testing.T, m Model) Model {
	t.Helper()
	for i := 0; i < 3 && m.focusedPane != PaneChat; i++ {
		m = skey(m, "tab")
	}
	if m.focusedPane != PaneChat {
		t.Fatal("Tab never focused the AI pane")
	}
	return m
}

// screen is what the terminal shows, without colors.
func screen(m Model) string {
	return ansi.Strip(m.render())
}

// assertChatUsable checks the AI pane shows chatKey's chat (its
// empty-history hint) and its focused input, then types "hello",
// presses Enter, and checks it went to that chat and to the AI.
func assertChatUsable(t *testing.T, m Model, client *recordingClient, chatKey, hint string) {
	t.Helper()
	if s := screen(m); !strings.Contains(s, "Enter to send") || !strings.Contains(s, "Type a message to ask questions") {
		t.Fatalf("AI pane focused with no review: want the chat and its input (\"Enter to send\"), screen:\n%s", s)
	}
	if got := ansi.Strip(m.chatViewport.GetContent()); got != hint {
		t.Errorf("chat %q shows %q, want %q", chatKey, got, hint)
	}
	if !m.chatInput.Focused() {
		t.Error("AI pane focused but the chat input is not")
	}

	for _, r := range "hello" {
		m = key(m, r)
	}
	if got := m.chatInput.Value(); got != "hello" {
		t.Fatalf("typed hello, chat input = %q, screen:\n%s", got, screen(m))
	}
	if s := screen(m); !strings.Contains(s, "hello") {
		t.Fatalf("typed hello, not on screen:\n%s", s)
	}

	u, cmd := m.Update(namedKey("enter"))
	m = u.(Model)
	if m.chatRuns[chatKey] == nil {
		t.Fatalf("Enter started no run in chat %q", chatKey)
	}
	assertChat(t, m, chatKey, "user: hello")
	runAICall(cmd)
	if !strings.Contains(client.last(), "hello") {
		t.Errorf("the AI was not sent hello, got:\n%s", client.last())
	}
}

func TestChatTab_NoReview_FileChatUsable(t *testing.T) {
	m, client := sessionModel(t)
	m = selectFile(t, m, "cmd/main.go")
	m = focusAIPane(t, m)
	assertChatUsable(t, m, client, "cmd/main.go", "Type a message to ask questions about this file.")
}

func TestChatTab_NoReview_PRChatUsable(t *testing.T) {
	m, client := sessionModel(t)
	if m.viewMode != viewModeOverview {
		t.Fatal("precondition: a session opens on the overview")
	}
	m = focusAIPane(t, m)
	assertChatUsable(t, m, client, "", "Type a message to ask questions about this PR.")
}

// reviewDone delivers a finished PR review the way the pipeline does:
// it stamps LastReview on the state, then sends the done message.
func reviewDone(m Model) Model {
	m.reviewState.SetLastReview(&state.ReviewMeta{Verdict: "comment", Summary: "REVIEW-SUMMARY"})
	u, cmd := m.Update(AIReviewDoneMsg{
		Review:           &state.AIReview{Summary: "REVIEW-SUMMARY"},
		StructuredReview: &state.ReviewOutput{Verdict: "comment", Summary: "REVIEW-SUMMARY"},
	})
	return deliver(u.(Model), cmd)
}

// Before a review the panel is the chat; `a` streams the review on the
// Review tab; after it, `]` still reaches the Chat tab and its input.
func TestChatTab_AfterReview_BracketReachesChat(t *testing.T) {
	m, _ := sessionModel(t)
	if s := screen(focusAIPane(t, m)); !strings.Contains(s, "Enter to send") {
		t.Fatalf("before any review the AI pane must be the chat, screen:\n%s", s)
	}

	m = key(m, 'a')
	if !m.reviewRunning || m.aiPanelTab != tabReview {
		t.Fatalf("a should stream the PR review on the Review tab: running=%v tab=%d", m.reviewRunning, m.aiPanelTab)
	}
	m = reviewDone(m)
	m = focusAIPane(t, m)
	if s := screen(m); m.aiPanelTab != tabReview || !strings.Contains(s, "REVIEW-SUMMARY") {
		t.Fatalf("a finished review should show on the Review tab (tab %d), screen:\n%s", m.aiPanelTab, s)
	}

	for i := 0; i < 3 && m.aiPanelTab != tabChat; i++ {
		m = key(m, ']')
	}
	if s := screen(m); m.aiPanelTab != tabChat || !strings.Contains(s, "Enter to send") {
		t.Fatalf("] should reach the Chat tab and its input (tab %d), screen:\n%s", m.aiPanelTab, s)
	}
}

// `A` clears the review and starts a new one. While it runs the Review
// tab shows its progress; once it has ended without leaving a review,
// the panel must be the chat again, not an empty Review tab titled
// "Chat".
func TestChatTab_ReReviewClearsReview_BackOnChat(t *testing.T) {
	m, _ := sessionModel(t)
	m = key(m, 'a')
	m = reviewDone(m)
	if !m.hasReview() {
		t.Fatal("precondition: a review exists")
	}

	m = key(m, 'A')
	m = skey(m, "enter")
	if !m.reviewRunning || m.hasReview() || m.aiPanelTab != tabReview {
		t.Fatalf("confirming A should clear the review and stream a new one on the Review tab: running=%v review=%v tab=%d",
			m.reviewRunning, m.hasReview(), m.aiPanelTab)
	}

	u, cmd := m.Update(AIReviewDoneMsg{}) // ended, nothing left behind
	m = deliver(u.(Model), cmd)
	m = focusAIPane(t, m)
	if s := screen(m); m.aiPanelTab != tabChat || !strings.Contains(s, "Enter to send") {
		t.Fatalf("no review and nothing running: want the chat and its input (tab %d), screen:\n%s", m.aiPanelTab, s)
	}
}
