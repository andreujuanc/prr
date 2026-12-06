package ui

import (
	"context"
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/andreujuanc/prr/internal/state"
)

// Chat runs are per chat (file path, "" = PR chat): the user asks one
// file something and, while it thinks, asks another file something
// else. Each reply must land in the chat it was asked in, and a chat
// must only ever show its own conversation.

// chatSendModel returns a model on the Chat tab that can start chat
// runs: an AI client and a program are set so Enter sends. The runs'
// commands are never executed; tests deliver the AI's messages by hand.
func chatSendModel(t *testing.T) Model {
	t.Helper()
	m := chatTabModel(t, false)
	prev := program
	program = tea.NewProgram(nil)
	t.Cleanup(func() { program = prev })
	m.aiClient = &mockClient{}
	return m
}

// openFile moves the tree cursor to path as the user would and
// delivers the chat render that starts (the diff fetch is not run: it
// needs git).
func openFile(t *testing.T, m Model, path string) Model {
	t.Helper()
	if !m.fileTree.selectByPath(path) {
		t.Fatalf("file %s not in tree", path)
	}
	_ = m.previewCurrentFile()
	if m.chatKey() != path {
		t.Fatalf("chat key %q after opening %s", m.chatKey(), path)
	}
	return deliver(m, m.renderActiveAIView())
}

// deliver runs cmd and feeds the message it produces back to the model.
func deliver(m Model, cmd tea.Cmd) Model {
	if msg := runCmd(cmd); msg != nil {
		m = updateMsg(m, msg)
	}
	return m
}

// send types text into the chat input and presses Enter, returning the
// started run's request ID.
func send(t *testing.T, m Model, text string) (Model, int) {
	t.Helper()
	m.chatInput.SetValue(text)
	m = skey(m, "enter")
	run := m.chatRuns[m.chatKey()]
	if run == nil {
		t.Fatalf("sending %q in chat %q started no run", text, m.chatKey())
	}
	return m, run.reqID
}

// stream delivers a token of key's run and the tick that draws it.
func stream(m Model, key string, reqID int, token string) Model {
	m = updateMsg(m, AIChatDeltaMsg{ChatKey: key, ReqID: reqID, Token: token})
	return updateMsg(m, aiStreamTickMsg{key: key})
}

// finish delivers key's done message and the chat render it starts.
func finish(m Model, key string, reqID int, reply string) Model {
	updated, cmd := m.Update(AIChatDoneMsg{ChatKey: key, ReqID: reqID, FullResponse: reply})
	return deliver(updated.(Model), cmd)
}

func chatOf(m Model, key string) []state.Message {
	if key == "" {
		return m.reviewState.GlobalChat
	}
	if fs := m.reviewState.Files[key]; fs != nil {
		return fs.Chat
	}
	return nil
}

func assertChat(t *testing.T, m Model, key string, want ...string) {
	t.Helper()
	got := chatOf(m, key)
	var contents []string
	for _, msg := range got {
		contents = append(contents, msg.Role+": "+msg.Content)
	}
	if len(got) != len(want) {
		t.Fatalf("chat %q = %q, want %q", key, contents, want)
	}
	for i := range want {
		if contents[i] != want[i] {
			t.Fatalf("chat %q = %q, want %q", key, contents, want)
		}
	}
}

// The user's scenario: ask file A, switch to B while A thinks, ask B.
// A's reply arrives while B is on screen. Each file's chat must get its
// own question and answer, and B's view must never show A's reply.
func TestChatRuns_ParallelFilesDoNotMix(t *testing.T) {
	const fileA, fileB = "cmd/main.go", "internal/ui/style.go"
	m := chatSendModel(t)

	m = openFile(t, m, fileA)
	m, reqA := send(t, m, "what is A about?")

	m = openFile(t, m, fileB)
	if m.chatStreaming() {
		t.Fatal("B shows as streaming while only A has a run")
	}
	if !strings.Contains(m.render(), "Enter to send") {
		t.Error("B has no run in flight: its input must be visible after switching from streaming A")
	}
	m, reqB := send(t, m, "what is B about?")

	// A's reply streams and completes while B is on screen.
	m = stream(m, fileA, reqA, "ALPHA-REPLY")
	if strings.Contains(m.chatViewport.View(), "ALPHA") || strings.Contains(m.render(), "ALPHA") {
		t.Fatalf("A's stream drawn in B's chat:\n%s", m.chatViewport.View())
	}
	m = finish(m, fileA, reqA, "ALPHA-REPLY")
	if strings.Contains(m.render(), "ALPHA") {
		t.Fatalf("A's reply drawn in B's chat:\n%s", m.chatViewport.View())
	}
	if !m.chatStreaming() {
		t.Fatal("A finishing ended B's run")
	}

	// B's own reply shows in B.
	m = stream(m, fileB, reqB, "BRAVO-REPLY")
	if !strings.Contains(m.chatViewport.View(), "BRAVO-REPLY") {
		t.Fatalf("B's stream not drawn in B's chat:\n%s", m.chatViewport.View())
	}
	m = finish(m, fileB, reqB, "BRAVO-REPLY")
	view := m.chatViewport.View()
	if !strings.Contains(view, "BRAVO-REPLY") || strings.Contains(view, "ALPHA") {
		t.Fatalf("B's chat after its reply should hold B's answer only:\n%s", view)
	}

	assertChat(t, m, fileA, "user: what is A about?", "assistant: ALPHA-REPLY")
	assertChat(t, m, fileB, "user: what is B about?", "assistant: BRAVO-REPLY")
	assertChat(t, m, "") // the PR chat got nothing

	// Back on A, the user sees A's answer.
	m = openFile(t, m, fileA)
	view = m.chatViewport.View()
	if !strings.Contains(view, "ALPHA-REPLY") || strings.Contains(view, "BRAVO") {
		t.Fatalf("A's chat should show A's answer only:\n%s", view)
	}
}

// Switching back to a file whose reply is still streaming shows its
// history and its own live reply.
func TestChatRuns_SwitchBackShowsLiveStream(t *testing.T) {
	const fileA, fileB = "cmd/main.go", "internal/ui/style.go"
	m := chatSendModel(t)
	m = openFile(t, m, fileA)
	m, reqA := send(t, m, "what is A about?")
	m = openFile(t, m, fileB)
	m = stream(m, fileA, reqA, "PARTIAL-ALPHA")

	m = openFile(t, m, fileA)
	view := m.chatViewport.View()
	if !strings.Contains(view, "what is A about?") || !strings.Contains(view, "PARTIAL-ALPHA") {
		t.Fatalf("A should show its question and live reply:\n%s", view)
	}
	if strings.Contains(m.render(), "Enter to send") {
		t.Error("A is streaming: its input must be hidden")
	}
}

// A cancelled run's late messages must not touch the next run of the
// same chat: its done used to clear the new run's streaming state.
func TestChatRuns_StaleDoneAfterCancelIgnored(t *testing.T) {
	const file = "cmd/main.go"
	m := chatSendModel(t)
	m = openFile(t, m, file)

	m, req1 := send(t, m, "first question")
	m = stream(m, file, req1, "partial first")
	m = skey(m, "esc")
	if m.chatStreaming() {
		t.Fatal("esc should end the run")
	}
	assertChat(t, m, file, "user: first question", "assistant: partial first\n\n[cancelled]")

	m, req2 := send(t, m, "second question")
	if req2 == req1 {
		t.Fatal("new run reuses the cancelled run's request ID")
	}

	// The cancelled run winds down: a late token and its done arrive.
	m = stream(m, file, req1, "STALE-TOKEN")
	updated, _ := m.Update(AIChatDoneMsg{ChatKey: file, ReqID: req1, Err: context.Canceled})
	m = updated.(Model)

	if run := m.chatRuns[file]; run == nil || run.reqID != req2 {
		t.Fatal("stale done ended the new run")
	}
	if strings.Contains(m.chatViewport.View(), "STALE-TOKEN") {
		t.Fatal("stale token drawn in the new run")
	}
	if strings.Contains(m.render(), "Enter to send") {
		t.Fatal("stale done made the input reappear while the new run streams")
	}
	assertChat(t, m, file, "user: first question", "assistant: partial first\n\n[cancelled]", "user: second question")

	m = finish(m, file, req2, "second answer")
	assertChat(t, m, file, "user: first question", "assistant: partial first\n\n[cancelled]",
		"user: second question", "assistant: second answer")
}

// When a reply ends — done, error or cancel — the input must come back
// on its own; it used to stay clipped until something else re-ran the
// layout.
func TestChatRuns_InputReturnsAfterRunEnds(t *testing.T) {
	const enter = "Enter to send"
	cases := []struct {
		name string
		end  func(m Model, reqID int) Model
	}{
		{"done", func(m Model, reqID int) Model { return finish(m, "", reqID, "answer") }},
		{"error", func(m Model, reqID int) Model {
			return updateMsg(m, AIChatDoneMsg{ChatKey: "", ReqID: reqID, Err: fmt.Errorf("boom")})
		}},
		{"cancel", func(m Model, _ int) Model { return skey(m, "esc") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := chatSendModel(t)
			m, reqID := send(t, m, "question")
			if strings.Contains(m.render(), enter) {
				t.Fatal("input visible while streaming")
			}
			m = tc.end(m, reqID)
			if !strings.Contains(m.render(), enter) {
				t.Fatalf("input not visible after the run ended (%s):\n%s", tc.name, m.render())
			}
			if len(chatOf(m, "")) != 2 {
				t.Fatalf("reply not saved on %s: %v", tc.name, chatOf(m, ""))
			}
		})
	}
}

// A long chat opens at its latest messages and stays pinned to the
// bottom through a streamed reply and its completion. If the user has
// scrolled up to read, redraws leave them there.
func TestChatRuns_LongChatPinnedToBottom(t *testing.T) {
	const file = "cmd/main.go"
	m := chatSendModel(t)
	var history []state.Message
	for i := range 60 {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		content := fmt.Sprintf("message %d", i)
		switch i {
		case 0:
			content = "FIRST-MESSAGE"
		case 59:
			content = "LAST-MESSAGE"
		}
		history = append(history, state.Message{Role: role, Content: content})
	}
	m.reviewState.Files[file].Chat = history

	m = openFile(t, m, file)
	if !m.chatViewport.AtBottom() || !strings.Contains(m.chatViewport.View(), "LAST-MESSAGE") {
		t.Fatalf("long chat should open at the bottom:\n%s", m.chatViewport.View())
	}
	if strings.Contains(m.chatViewport.View(), "FIRST-MESSAGE") {
		t.Fatal("test needs a chat taller than the viewport")
	}

	m, reqID := send(t, m, "new question")
	m = stream(m, file, reqID, "STREAMED-ANSWER")
	if !m.chatViewport.AtBottom() || !strings.Contains(m.chatViewport.View(), "STREAMED-ANSWER") {
		t.Fatalf("streaming reply should keep the chat at the bottom:\n%s", m.chatViewport.View())
	}

	m = finish(m, file, reqID, "STREAMED-ANSWER")
	if !m.chatViewport.AtBottom() || !strings.Contains(m.chatViewport.View(), "STREAMED-ANSWER") {
		t.Fatalf("chat should stay at the bottom after the reply:\n%s", m.chatViewport.View())
	}

	// Scrolled up to read: a redraw of the same chat keeps the spot
	// and doesn't flash the loading placeholder.
	m.chatViewport.SetYOffset(0)
	cmd := m.renderActiveAIView()
	if strings.Contains(m.chatViewport.View(), "Loading chat") {
		t.Fatal("redrawing the same chat flashed the placeholder")
	}
	m = deliver(m, cmd)
	if m.chatViewport.YOffset() != 0 || !strings.Contains(m.chatViewport.View(), "FIRST-MESSAGE") {
		t.Fatalf("redraw moved a user who had scrolled up (offset %d)", m.chatViewport.YOffset())
	}
}

// The PR-wide review and file chats run at the same time without
// sharing state: chat tokens never reach the review, review progress
// never reaches the chat, each one's end leaves the other running, and
// Esc in a file's chat cancels that chat, not the review.
func TestChatRuns_ReviewAndChatConcurrent(t *testing.T) {
	const file = "cmd/main.go"
	m := chatSendModel(t)

	// `a` on the overview starts the PR review.
	if m.reviewTarget() != "" {
		t.Fatalf("test needs the overview selected, target %q", m.reviewTarget())
	}
	if cmd := m.triggerAIReview(); cmd == nil || !m.reviewRunning {
		t.Fatal("PR review did not start")
	}
	reviewCancelled := false
	m.reviewCancelFn = func() { reviewCancelled = true }
	if cmd := m.triggerAIReview(); cmd != nil {
		t.Fatal("a second PR review started while one runs")
	}

	// A file chat starts while the review runs.
	m = openFile(t, m, file)
	m.aiPanelTab = tabChat
	m, reqID := send(t, m, "chat question")

	m = updateMsg(m, AIReviewPhaseMsg{Phase: "discovery", Status: "REVIEW-STATUS"})
	m = stream(m, file, reqID, "CHAT-TOKEN")
	if strings.Contains(m.chatViewport.View(), "REVIEW-STATUS") {
		t.Fatal("review progress drawn in the chat")
	}
	if !strings.Contains(m.chatViewport.View(), "CHAT-TOKEN") {
		t.Fatalf("chat token missing while a review runs:\n%s", m.chatViewport.View())
	}
	if strings.Contains(m.reviewViewport.View(), "CHAT-TOKEN") {
		t.Fatal("chat token drawn in the review")
	}

	m = finish(m, file, reqID, "CHAT-ANSWER")
	if !m.reviewRunning || !m.reviewProgress.IsActive() {
		t.Fatal("chat finishing ended the review")
	}
	assertChat(t, m, file, "user: chat question", "assistant: CHAT-ANSWER")

	// Esc in the file's chat cancels its run only.
	m, _ = send(t, m, "another question")
	m = skey(m, "esc")
	if m.chatStreaming() {
		t.Fatal("esc did not cancel the file's chat")
	}
	if reviewCancelled || !m.reviewRunning {
		t.Fatal("esc in a file's chat cancelled the PR review")
	}

	// The review ends; the chat is untouched.
	m = updateMsg(m, AIReviewDoneMsg{})
	if m.reviewRunning {
		t.Fatal("review still running after its done message")
	}
	assertChat(t, m, file, "user: chat question", "assistant: CHAT-ANSWER",
		"user: another question", "assistant: [cancelled]")
}

// `a` reviews what the diff pane shows. Under the Task Output view the
// last file stays selected but hidden: `a` used to start that file's
// review in a chat not on screen, while the footer said "review PR".
func TestReviewTarget_TaskOutputReviewsPR(t *testing.T) {
	const file = "cmd/main.go"
	m := chatSendModel(t)
	m = openFile(t, m, file)
	m.tasks = []*Task{{ID: 1, Title: "t"}}
	m.viewTaskOutput(1)
	m.focusedPane = PaneDiff
	m.syncFocus()
	if !strings.Contains(footerText(m), "review PR") {
		t.Errorf("footer should offer the PR review:\n%s", footerText(m))
	}
	m = key(m, 'a')
	if m.chatRuns[file] != nil {
		t.Error("a under Task Output started the hidden file's review")
	}
	if !m.reviewRunning {
		t.Error("a under Task Output should start the PR review")
	}
}

// `a` right after moving the tree cursor, before the preview debounce
// fires, reviews what is shown (the overview: the PR). It used to set
// the cursor's file as selected without opening it, so its diff never
// loaded and its review ran in a chat not on screen.
func TestReviewTarget_BeforePreviewReviewsShown(t *testing.T) {
	m := chatSendModel(t)
	m.focusedPane = PaneFileList
	m.syncFocus()
	// The cursor is on a file whose preview (debounced) has not run yet
	if !m.fileTree.selectByPath("cmd/main.go") {
		t.Fatal("file not in tree")
	}
	if m.viewMode != viewModeOverview {
		t.Fatalf("view %v, want the overview still shown", m.viewMode)
	}
	m = key(m, 'a')
	if m.selectedFile != "" || len(m.chatRuns) != 0 {
		t.Errorf("selected %q, chat runs %d: a reviewed a file not shown", m.selectedFile, len(m.chatRuns))
	}
	if !m.reviewRunning {
		t.Error("a on the overview should start the PR review")
	}
}
