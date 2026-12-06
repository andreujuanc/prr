package ui

import (
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/andreujuanc/prr/internal/opencode"
	"github.com/andreujuanc/prr/internal/state"
)

// reviewTabModel shows a two-finding review on the Review tab, focused,
// with the findings rendered (m.reviewFindings set, cursor on the first).
func reviewTabModel(t *testing.T) Model {
	t.Helper()
	m := newTestModel(t)
	m.reviewState.Review = &state.AIReview{Structured: &state.ReviewOutput{
		Verdict: "comment",
		Findings: []state.ReviewFinding{
			{Severity: "high", File: "cmd/main.go", Line: 1, Title: "first", Detail: "d"},
			{Severity: "low", File: "README.md", Line: 1, Title: "second", Detail: "d"},
		},
	}}
	m.showAIPanel = true
	m.aiPanelTab = tabReview
	m.focusedPane = PaneChat
	m.syncLayout()
	m = deliver(m, m.renderActiveAIView())
	if len(m.reviewFindings) != 2 || m.reviewCursor != 0 {
		t.Fatalf("review not rendered: %d findings, cursor %d", len(m.reviewFindings), m.reviewCursor)
	}
	return m
}

// rerenderReview rebuilds the Review tab from m.reviewState, as a resize
// or a new render does.
func rerenderReview(m Model) Model {
	m.aiReviewRendered = ""
	return deliver(m, m.renderActiveAIView())
}

// ── #5 resolved findings persist ────────────────────────────────────────

// Space marks a finding resolved. The Review tab rebuilds its findings
// from the state on every render, so a mark kept only on the rendered
// copy vanished on the next render and never reached disk.
func TestResolvedFinding_SurvivesRerenderAndRestart(t *testing.T) {
	m := reviewTabModel(t)
	m = skey(m, "space")
	if !m.reviewFindings[0].Resolved {
		t.Fatal("Space should mark the selected finding resolved")
	}
	key := findingKey(m.reviewFindings[0])

	m = rerenderReview(m)
	if !m.reviewFindings[0].Resolved {
		t.Error("resolved mark lost when the Review tab re-rendered")
	}
	if m.reviewFindings[1].Resolved {
		t.Error("only the selected finding should be resolved")
	}

	saved, err := state.Load("999")
	if err != nil {
		t.Fatal(err)
	}
	if !saved.IsFindingResolved(key) {
		t.Error("resolved mark not saved: it would be gone after a restart")
	}

	m = skey(m, "space") // toggle back
	m = rerenderReview(m)
	if m.reviewFindings[0].Resolved {
		t.Error("Space again should unresolve, and stay so after a re-render")
	}
}

// A finished fix task resolves the finding it was started for, even
// after the cursor moved to another finding.
func TestTaskDone_ResolvesItsOwnFinding(t *testing.T) {
	m := reviewTabModel(t)
	task := &Task{ID: 7, Finding: m.reviewFindings[1], FindingKey: findingKey(m.reviewFindings[1])}
	task.setStatus(TaskCompleted, "")
	m.tasks = []*Task{task}
	m.reviewCursor = 0 // the user moved on

	m = updateMsg(m, TaskDoneMsg{ID: 7})
	m = rerenderReview(m)
	if !m.reviewFindings[1].Resolved {
		t.Error("the task's finding should be resolved")
	}
	if m.reviewFindings[0].Resolved {
		t.Error("the finding under the cursor was resolved instead of the task's")
	}
}

// ── #8 OpenCode prompt queue ────────────────────────────────────────────

func permMsg(task int, id string) TaskPermissionMsg {
	return TaskPermissionMsg{ID: task, Permission: opencode.Permission{ID: id, Tool: "edit"}}
}

// A second request used to replace the open one, which then could never
// be answered: the task hung on it.
func TestTaskPrompts_SecondWaitsForFirst(t *testing.T) {
	m := newTestModel(t)
	m = updateMsg(m, permMsg(1, "p1"))
	m = updateMsg(m, permMsg(2, "p2"))
	if m.permissionOverlay == nil || m.permissionOverlay.permission.ID != "p1" {
		t.Fatalf("open prompt = %+v, want p1 kept open", m.permissionOverlay)
	}
	m = skey(m, "esc") // deny p1
	if m.permissionOverlay == nil || m.permissionOverlay.permission.ID != "p2" {
		t.Fatalf("after answering p1, open prompt = %+v, want p2", m.permissionOverlay)
	}
	m = skey(m, "esc")
	if m.permissionOverlay != nil || len(m.taskPrompts) != 0 {
		t.Error("all prompts answered: nothing should be open or queued")
	}
}

// A request arriving while the user types in the chat must not pop up
// and take the next key ("y" approves): it waits, the footer says so,
// and ctrl+o opens it.
func TestTaskPrompts_WaitWhileTypingInChat(t *testing.T) {
	m := chatTabModel(t, false)
	m = updateMsg(m, TaskQuestionMsg{ID: 1, Question: opencode.Question{ID: "q1"}})
	if m.questionOverlay != nil {
		t.Fatal("a prompt opened over the chat input")
	}
	if !strings.Contains(m.viewFooter(), "Ctrl+O") {
		t.Error("footer should say a prompt waits (Ctrl+O)")
	}
	m = key(m, 'y')
	if m.chatInput.Value() != "y" {
		t.Errorf("chat input = %q, the key should have been typed", m.chatInput.Value())
	}
	m = skey(m, "ctrl+o")
	if m.questionOverlay == nil || m.questionOverlay.question.ID != "q1" {
		t.Fatal("ctrl+o should open the waiting prompt")
	}
	if strings.Contains(m.viewFooter(), "Ctrl+O") {
		t.Error("footer still says a prompt waits while it is open")
	}
}

// Closing the comment box ends the typing: the waiting prompt opens.
func TestTaskPrompts_OpenWhenCommentCloses(t *testing.T) {
	m := commentDraftModel(t, "")
	m = updateMsg(m, permMsg(1, "p1"))
	if m.permissionOverlay != nil {
		t.Fatal("a prompt opened over the comment box")
	}
	m = skey(m, "esc") // close the empty draft
	if m.permissionOverlay == nil {
		t.Error("the waiting prompt should open once the comment box closes")
	}
}

// Leaving the chat input (Tab to another pane) ends the typing too.
func TestTaskPrompts_OpenWhenLeavingChatInput(t *testing.T) {
	m := chatTabModel(t, false)
	m = updateMsg(m, permMsg(1, "p1"))
	m = skey(m, "tab")
	if m.permissionOverlay == nil {
		t.Error("the waiting prompt should open once focus leaves the chat input")
	}
}

// A finished task's waiting prompts can no longer be answered.
func TestTaskPrompts_DroppedWhenTaskEnds(t *testing.T) {
	m := chatTabModel(t, false)
	m = updateMsg(m, permMsg(1, "p1"))
	m = updateMsg(m, permMsg(2, "p2"))
	m = updateMsg(m, TaskDoneMsg{ID: 1})
	if len(m.taskPrompts) != 1 || m.taskPrompts[0].permission.permission.ID != "p2" {
		t.Errorf("queue = %+v, want only task 2's prompt", m.taskPrompts)
	}
}

// The open prompt of a finished task closes too (an answer would go to
// a dead session); the next waiting prompt takes its place.
func TestTaskPrompts_OpenOneClosedWhenTaskEnds(t *testing.T) {
	m := newTestModel(t)
	m.focusedPane = PaneFileList
	m = updateMsg(m, permMsg(1, "p1"))
	m = updateMsg(m, TaskQuestionMsg{ID: 2, Question: opencode.Question{ID: "q2"}})
	if m.permissionOverlay == nil {
		t.Fatal("precondition: task 1's prompt is open")
	}
	m = updateMsg(m, TaskDoneMsg{ID: 1})
	if m.permissionOverlay != nil {
		t.Error("the finished task's prompt is still open")
	}
	if m.questionOverlay == nil || m.questionOverlay.question.ID != "q2" {
		t.Error("task 2's waiting prompt should open next")
	}
}

// A request arriving while another modal is up used to open under it
// (or over it, taking its keys): Enter meant for the error approved a
// permission the user never saw. It waits until the modal closes.
func TestTaskPrompts_WaitWhileOtherModalOpen(t *testing.T) {
	modals := map[string]func(m *Model){
		"error":         func(m *Model) { m.errorMsg = "boom" },
		"submit review": func(m *Model) { m.showSubmitReview = true },
		"model picker":  func(m *Model) { m.showModelPicker = true },
		"theme picker":  func(m *Model) { m.showThemePicker = true },
		"help":          func(m *Model) { m.showHelp = true },
		"quit confirm":  func(m *Model) { m.confirmOverlay = &confirmModal{action: confirmQuit} },
		"action menu":   func(m *Model) { m.actionMenuOverlay = &actionMenu{} },
	}
	for name, open := range modals {
		m := newTestModel(t)
		m.focusedPane = PaneFileList
		open(&m)
		m = updateMsg(m, permMsg(1, "p1"))
		if m.permissionOverlay != nil {
			t.Errorf("%s: a prompt opened while the %s was up", name, name)
		}
	}

	m := newTestModel(t)
	m.focusedPane = PaneFileList
	m.errorMsg = "boom"
	m = updateMsg(m, permMsg(1, "p1"))
	m = skey(m, "enter")
	if m.errorMsg != "" {
		t.Fatal("Enter should dismiss the error shown on top")
	}
	if m.permissionOverlay == nil || m.permissionOverlay.permission.ID != "p1" {
		t.Error("the waiting prompt should open, unanswered, once the error closes")
	}
}

// A modal drawn over an open prompt (an error arriving while it is up)
// takes the keys, not the prompt hidden under it.
func TestTaskPrompts_ModalDrawnOverPromptGetsKeys(t *testing.T) {
	m := newTestModel(t)
	m.focusedPane = PaneFileList
	m = updateMsg(m, permMsg(1, "p1"))
	if m.permissionOverlay == nil {
		t.Fatal("prompt not opened")
	}
	m.errorMsg = "boom"
	m = skey(m, "enter")
	if m.errorMsg != "" {
		t.Error("Enter should dismiss the error drawn over the prompt")
	}
	if m.permissionOverlay == nil {
		t.Error("Enter answered the prompt hidden under the error")
	}
}

// Ctrl+O over the action menu opens the prompt on top of it, and the
// prompt then takes the keys.
func TestTaskPrompts_CtrlOOverModalOpensOnTop(t *testing.T) {
	m := chatTabModel(t, false)
	m = updateMsg(m, permMsg(1, "p1"))
	m.actionMenuOverlay = &actionMenu{items: []actionMenuItem{{}}}
	m = skey(m, "ctrl+o")
	if m.permissionOverlay == nil {
		t.Fatal("ctrl+o should open the waiting prompt")
	}
	if !strings.Contains(m.render(), "Permission Required") {
		t.Error("the opened prompt is not drawn")
	}
	m = skey(m, "esc") // deny the prompt
	if m.permissionOverlay != nil {
		t.Error("Esc should go to the prompt on top")
	}
	if m.actionMenuOverlay == nil {
		t.Error("Esc closed the action menu under the prompt")
	}
}

// Ctrl+O under a modal drawn over prompts (the error) goes to that
// modal; no prompt opens hidden under it.
func TestTaskPrompts_CtrlOUnderErrorKeepsPromptQueued(t *testing.T) {
	m := chatTabModel(t, false)
	m = updateMsg(m, permMsg(1, "p1"))
	m.errorMsg = "boom"
	m = skey(m, "ctrl+o")
	if m.permissionOverlay != nil {
		t.Error("ctrl+o opened a prompt under the error modal")
	}
}

// ── #9 server start failure ─────────────────────────────────────────────

// The failure comes as TaskDoneMsg{ID: -1}; no task has that ID, so the
// error used to be dropped and the user left at "Starting OpenCode
// server...".
func TestOpenCodeServerStartFailure_ShowsError(t *testing.T) {
	m := newTestModel(t)
	m.flashMsg = "Starting OpenCode server..."
	m = updateMsg(m, TaskDoneMsg{ID: -1, Err: errors.New("opencode: executable not found")})
	if !strings.Contains(m.errorMsg, "OpenCode server failed to start") ||
		!strings.Contains(m.errorMsg, "executable not found") {
		t.Errorf("errorMsg = %q, want the start failure and its cause", m.errorMsg)
	}
	if m.flashMsg != "" {
		t.Errorf("flash %q still claims the server is starting", m.flashMsg)
	}
}

// ── #10 corrupt state: Esc quits ────────────────────────────────────────

// The modal offers "[Esc] Quit"; Esc used to just close it, leaving an
// empty UI with no state loaded.
func TestCorruptStateModal_EscQuits(t *testing.T) {
	for _, k := range []string{"esc", "q"} {
		m := newTestModel(t)
		m.confirmOverlay = &confirmModal{action: confirmDeleteCorruptState, statePath: "/x/999.json"}
		_, cmd := m.Update(namedKey(k))
		if _, ok := runCmd(cmd).(tea.QuitMsg); !ok {
			t.Errorf("%s on the corrupt-state modal should quit", k)
		}
	}
}

// ── #20 confirm before cancelling a task ────────────────────────────────

func tasksTabModel(t *testing.T) (Model, *bool) {
	t.Helper()
	m := newTestModel(t)
	cancelled := false
	task := &Task{ID: 1, Title: "Fix: first", cancel: func() { cancelled = true }}
	task.setStatus(TaskRunning, "")
	m.tasks = []*Task{task}
	m.showAIPanel = true
	m.aiPanelTab = tabTasks
	m.focusedPane = PaneChat
	m.syncLayout()
	return m, &cancelled
}

// `d` sits next to keys used all the time; it used to cancel a running
// task (losing its work) with no way back.
func TestTaskCancel_AsksFirst(t *testing.T) {
	m, cancelled := tasksTabModel(t)
	m = key(m, 'd')
	if *cancelled {
		t.Fatal("d cancelled the task without asking")
	}
	if m.confirmOverlay == nil || m.confirmOverlay.action != confirmCancelTask {
		t.Fatal("d should ask to confirm the cancel")
	}
	m = skey(m, "esc")
	if *cancelled || m.confirmOverlay != nil {
		t.Fatal("Esc should keep the task running")
	}
	m = key(m, 'd')
	m = skey(m, "enter")
	if !*cancelled {
		t.Error("Enter on the confirm should cancel the task")
	}
}

// ── #25 Tasks Enter focuses the output, Esc returns ─────────────────────

func TestTaskOutput_EnterFocusesEscReturns(t *testing.T) {
	m, _ := tasksTabModel(t)
	m = skey(m, "enter")
	if m.viewMode != viewModeTaskOutput || m.viewingTaskID != 1 {
		t.Fatal("Enter should show the task's output")
	}
	assertPane(t, m, PaneDiff) // so j/k scroll the output
	m = skey(m, "esc")
	assertPane(t, m, PaneChat)
	if m.aiPanelTab != tabTasks {
		t.Errorf("Esc: tab %d, want back on Tasks", m.aiPanelTab)
	}
}
