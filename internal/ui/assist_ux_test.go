package ui

import (
	"context"
	"strings"
	"sync"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/andreujuanc/prr/internal/ai"
	"github.com/andreujuanc/prr/internal/state"
)

// ── #1 `A` re-runs the whole PR review, after a confirm ─────────────────

// reReviewModel has a file open in the diff pane and a finished PR
// review with per-file caches: what `A` would throw away.
func reReviewModel(t *testing.T) Model {
	t.Helper()
	const file = "cmd/main.go"
	m := chatSendModel(t)
	m = openFile(t, m, file)
	m.focusedPane = PaneDiff
	m.reviewState.Review = &state.AIReview{Summary: "the current review"}
	m.reviewState.SetBatchFindings(file, "entrypoint", "[]")
	return m
}

// `A` used to wipe the whole PR review without asking, and then, with
// a file selected, review only that file: the PR review was gone and
// nothing replaced it.
func TestForceReReview_AsksThenRunsFullPRReview(t *testing.T) {
	const file = "cmd/main.go"
	m := reReviewModel(t)

	m = key(m, 'A')
	if m.confirmOverlay == nil || m.confirmOverlay.action != confirmReReview {
		t.Fatal("A should ask before discarding the review")
	}
	if m.reviewState.Review == nil || m.reviewState.Files[file].BatchFindings == "" {
		t.Fatal("A cleared the review before the user confirmed")
	}
	if view, _ := m.renderConfirmModal(); !strings.Contains(view, "re-run the full PR review") {
		t.Errorf("confirm should say the full PR review re-runs:\n%s", view)
	}

	m = skey(m, "esc")
	if m.confirmOverlay != nil || m.reviewState.Review == nil || m.reviewRunning {
		t.Fatal("Esc on the confirm must keep the review and start nothing")
	}

	m = key(m, 'A')
	m = skey(m, "enter")
	if !m.reviewRunning {
		t.Fatal("confirming A should start the PR review")
	}
	if m.chatRuns[file] != nil {
		t.Error("A with a file selected started a single-file review instead of the PR review")
	}
	if m.reviewState.Review != nil || m.reviewState.Files[file].BatchFindings != "" {
		t.Error("confirming A should clear the caches so everything re-runs")
	}
	if m.aiPanelTab != tabReview {
		t.Errorf("tab %d, want the Review tab where the PR review streams", m.aiPanelTab)
	}
}

// ── #18 `a` says what it does; a file review shows a short message ──────

func footerText(m Model) string {
	return stripANSI(m.viewFooter())
}

func TestAKey_FooterNamesWhatItReviews(t *testing.T) {
	m := chatSendModel(t)
	m.focusedPane = PaneFileList
	if m.reviewTarget() != "" {
		t.Fatalf("test needs the overview selected, target %q", m.reviewTarget())
	}
	if f := footerText(m); !strings.Contains(f, "a review PR") {
		t.Errorf("on the overview `a` runs the PR review; footer: %q", f)
	}

	m = openFile(t, m, "cmd/main.go")
	if f := footerText(m); !strings.Contains(f, "a review file") {
		t.Errorf("on a file `a` reviews that file; footer: %q", f)
	}
}

// recordingClient records the system prompt and messages of each AI
// call.
type recordingClient struct {
	mu      sync.Mutex
	calls   [][]ai.Message
	systems []string
}

func (c *recordingClient) ChatStream(_ context.Context, system string, msgs []ai.Message, _ func(string)) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, msgs)
	c.systems = append(c.systems, system)
	return "", nil
}

// lastSystem returns the system prompt of the last AI call.
func (c *recordingClient) lastSystem() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.systems[len(c.systems)-1]
}

func (c *recordingClient) last() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var b strings.Builder
	for _, msg := range c.calls[len(c.calls)-1] {
		b.WriteString(msg.Content + "\n")
	}
	return b.String()
}

// runAICall runs the AI call in cmd (a batch holding streamAIChat), so
// the client sees the messages the run sends.
func runAICall(cmd tea.Cmd) {
	batch, _ := runCmd(cmd).(tea.BatchMsg)
	for _, c := range batch {
		if c != nil {
			c()
		}
	}
}

// The file review prompt carries the whole diff; the chat used to echo
// it as the user's message. The chat shows a short line, while the AI
// still gets the diff on this turn and on later ones.
func TestFileReview_ChatShowsShortMessageAIGetsDiff(t *testing.T) {
	const file = "cmd/main.go"
	const diffLine = "+func main() {}"
	m := chatSendModel(t)
	client := &recordingClient{}
	m.aiClient = client
	m = openFile(t, m, file)
	m.focusedPane = PaneDiff

	updated, cmd := m.Update(runeKey('a'))
	m = updated.(Model)
	run := m.chatRuns[file]
	if run == nil {
		t.Fatal("a on a file should start its review")
	}
	if v := m.chatViewport.View(); !strings.Contains(v, "Review this file") || strings.Contains(v, diffLine) {
		t.Errorf("while streaming the chat should show \"Review this file\", not the diff:\n%s", v)
	}
	runAICall(cmd)
	if !strings.Contains(client.last(), diffLine) {
		t.Fatalf("the review sent to the AI lacks the diff:\n%s", client.last())
	}

	m = finish(m, file, run.reqID, "LGTM")
	if v := m.chatViewport.View(); !strings.Contains(v, "Review this file") || strings.Contains(v, diffLine) {
		t.Errorf("the saved chat should show \"Review this file\", not the diff:\n%s", v)
	}

	// A follow-up turn still gives the AI the diff.
	m.focusedPane = PaneChat
	m.aiPanelTab = tabChat
	m.chatInput.SetValue("why?")
	updated, cmd = m.Update(namedKey("enter"))
	m = updated.(Model)
	if m.chatRuns[file] == nil {
		t.Fatal("follow-up started no run")
	}
	runAICall(cmd)
	if !strings.Contains(client.last(), diffLine) {
		t.Errorf("a follow-up turn lost the diff context:\n%s", client.last())
	}
}

// ── #2 Esc does the contextual thing before cancelling a run ────────────

// Esc in the comment box used to cancel a running chat instead of
// closing the box (or asking to discard the draft).
func TestEsc_CommentBoxBeforeCancel(t *testing.T) {
	cancelled := false
	m := commentDraftModel(t, "draft")
	m.chatRuns[m.chatKey()] = &chatRun{reqID: 1, cancel: func() { cancelled = true }}

	m = skey(m, "esc")
	if cancelled || m.flashMsg != "Esc again to discard draft" {
		t.Fatalf("first Esc should ask to discard the draft, not cancel the run (cancelled=%v flash=%q)", cancelled, m.flashMsg)
	}
	m = skey(m, "ctrl+c")
	if cancelled || !m.commenting {
		t.Fatal("ctrl+c in the comment box cancelled the run")
	}
	m = skey(m, "esc")
	m = skey(m, "esc")
	if cancelled || m.commenting {
		t.Fatalf("Esc, Esc should discard the draft and keep the run (cancelled=%v commenting=%v)", cancelled, m.commenting)
	}
	// Now Esc has no other meaning: it cancels.
	m = skey(m, "esc")
	if !cancelled {
		t.Error("Esc with nothing else to do should cancel the shown chat's run")
	}
}

// Esc after a finding jump returns to the review, even while the
// review runs; only then does Esc cancel it.
func TestEsc_FindingReturnBeforeCancelReview(t *testing.T) {
	cancelled := false
	m := newTestModel(t)
	m.showAIPanel = true
	m.reviewFindings = []state.ReviewFinding{{File: "internal/ui/model.go", Line: 2}}
	m.jumpToFinding(0)
	m.reviewRunning = true
	m.reviewCancelFn = func() { cancelled = true }

	m = skey(m, "esc")
	if cancelled {
		t.Fatal("Esc after a finding jump cancelled the review")
	}
	assertPane(t, m, PaneChat)

	m = skey(m, "esc")
	if !cancelled {
		t.Error("Esc back on the review should cancel it")
	}
}

// Esc on a task's output returns to the Tasks tab while a chat runs.
func TestEsc_TaskOutputReturnBeforeCancel(t *testing.T) {
	cancelled := false
	m, _ := tasksTabModel(t)
	m = skey(m, "enter")
	m.chatRuns[m.chatKey()] = &chatRun{reqID: 1, cancel: func() { cancelled = true }}

	m = skey(m, "esc")
	if cancelled {
		t.Fatal("Esc on a task's output cancelled the chat run")
	}
	assertPane(t, m, PaneChat)
	if m.aiPanelTab != tabTasks {
		t.Errorf("tab %d, want back on Tasks", m.aiPanelTab)
	}
}

// ── #16 quit asks while work is running ─────────────────────────────────

func isQuit(cmd tea.Cmd) bool {
	_, ok := runCmd(cmd).(tea.QuitMsg)
	return ok
}

func TestQuit_AsksWhileWorkRuns(t *testing.T) {
	setups := map[string]func(m *Model){
		"another chat's run": func(m *Model) {
			m.chatRuns["cmd/main.go"] = &chatRun{reqID: 1, cancel: func() {}}
		},
		"PR review": func(m *Model) { m.reviewRunning = true },
		"OpenCode task": func(m *Model) {
			task := &Task{ID: 1, Title: "Fix: x"}
			task.setStatus(TaskRunning, "")
			m.tasks = []*Task{task}
		},
		"GitHub write": func(m *Model) { m.githubPosting = true },
	}
	for name, setup := range setups {
		for _, k := range []string{"q", "ctrl+c"} {
			m := newTestModel(t)
			m.focusedPane = PaneFileList
			setup(&m)

			updated, cmd := m.Update(namedKey(k))
			m = updated.(Model)
			if isQuit(cmd) {
				t.Errorf("%s: %s quit with work running", name, k)
				continue
			}
			if m.confirmOverlay == nil || m.confirmOverlay.action != confirmQuit {
				t.Errorf("%s: %s should ask before quitting", name, k)
				continue
			}
			if view, _ := m.renderConfirmModal(); !strings.Contains(view, "1 thing still running — quit anyway?") {
				t.Errorf("%s: confirm should say what runs:\n%s", name, view)
			}

			updated, cmd = m.Update(namedKey("esc"))
			if isQuit(cmd) || updated.(Model).confirmOverlay != nil {
				t.Errorf("%s: Esc on the quit confirm should keep working", name)
			}
			_, cmd = m.Update(namedKey("enter"))
			if !isQuit(cmd) {
				t.Errorf("%s: Enter on the quit confirm should quit", name)
			}
			// It used to be ignored: the user pressing Ctrl+C again
			// means quit.
			_, cmd = m.Update(namedKey("ctrl+c"))
			if !isQuit(cmd) {
				t.Errorf("%s: Ctrl+C on the quit confirm should quit", name)
			}
		}
	}
}

func TestQuit_CountsEverythingRunning(t *testing.T) {
	m := newTestModel(t)
	m.focusedPane = PaneFileList
	m.chatRuns["cmd/main.go"] = &chatRun{reqID: 1, cancel: func() {}}
	m.chatRuns["README.md"] = &chatRun{reqID: 2, cancel: func() {}}
	m.githubPosting = true
	m = key(m, 'q')
	if view, _ := m.renderConfirmModal(); !strings.Contains(view, "3 things still running") {
		t.Errorf("confirm should count every running thing:\n%s", view)
	}
}

// ── #20 ctrl+k clears the chat only on the Chat tab, on a second press ──

func chatWithHistory(t *testing.T, tab int) Model {
	t.Helper()
	m := chatTabModel(t, true)
	m.reviewState.AppendChat("", state.Message{Role: "user", Content: "q1"})
	m.reviewState.AppendChat("", state.Message{Role: "assistant", Content: "a1"})
	m.aiPanelTab = tab
	m.syncLayout()
	return m
}

func TestCtrlK_OnlyOnChatTab(t *testing.T) {
	for _, tab := range []int{tabReview, tabTasks} {
		m := chatWithHistory(t, tab)
		m = skey(m, "ctrl+k")
		m = skey(m, "ctrl+k")
		if len(chatOf(m, "")) != 2 {
			t.Errorf("ctrl+k on tab %d cleared a chat that isn't on screen", tab)
		}
	}
}

func TestCtrlK_SecondPressClears(t *testing.T) {
	m := chatWithHistory(t, tabChat)

	m = skey(m, "ctrl+k")
	if len(chatOf(m, "")) != 2 {
		t.Fatal("the first ctrl+k cleared the chat without asking")
	}
	if m.flashMsg != "Ctrl+K again to clear chat" {
		t.Errorf("flash = %q", m.flashMsg)
	}

	// Any other key disarms: the next ctrl+k asks again.
	m = key(m, 'x')
	m = skey(m, "ctrl+k")
	if len(chatOf(m, "")) != 2 {
		t.Fatal("ctrl+k after another key must ask again, not clear")
	}

	m = skey(m, "ctrl+k")
	if len(chatOf(m, "")) != 0 {
		t.Error("the second ctrl+k in a row should clear the chat")
	}
}

func TestCtrlK_RefusedWhileChatStreams(t *testing.T) {
	m := chatWithHistory(t, tabChat)
	m.chatRuns[""] = &chatRun{reqID: 1, cancel: func() {}}
	m = skey(m, "ctrl+k")
	m = skey(m, "ctrl+k")
	if len(chatOf(m, "")) != 2 {
		t.Error("ctrl+k cleared a chat whose reply is streaming")
	}
}
