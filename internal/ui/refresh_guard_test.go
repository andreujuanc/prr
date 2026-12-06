package ui

import (
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/andreujuanc/prr/internal/git"
	"github.com/andreujuanc/prr/internal/state"
)

// While an `o` refresh runs in the background the UI stays usable, but
// its DiffHashedMsg syncs m.reviewState with the new diffs (clearing the
// chats of changed files) and replaces the diffs and head OID. A chat or
// review started meanwhile would lose its question or work on the old
// diff, and a comment would pair the new head OID with a line from the
// old diff. So those are refused until the refresh is done.

func assertRefreshRefused(t *testing.T, m Model, what string) {
	t.Helper()
	if m.flashMsg != refreshBusyMsg {
		t.Errorf("%s during a refresh: flash %q, want %q", what, m.flashMsg, refreshBusyMsg)
	}
}

func TestRefreshGuard_ChatSend(t *testing.T) {
	m := chatSendModel(t)
	m.refreshing = true
	m.chatInput.SetValue("why?")
	m = skey(m, "enter")
	if len(m.chatRuns) != 0 {
		t.Fatal("a chat started during a refresh")
	}
	if m.chatInput.Value() != "why?" {
		t.Error("the refused question should stay in the input")
	}
	assertRefreshRefused(t, m, "chat send")
}

func refreshingReviewModel(t *testing.T) Model {
	t.Helper()
	m := newTestModel(t)
	prev := program
	program = tea.NewProgram(nil)
	t.Cleanup(func() { program = prev })
	m.aiClient = &mockClient{}
	m.refreshing = true
	return m
}

func TestRefreshGuard_ReviewStart(t *testing.T) {
	m := key(refreshingReviewModel(t), 'a')
	if m.reviewRunning {
		t.Error("a started a review during a refresh")
	}
	assertRefreshRefused(t, m, "a")

	m = refreshingReviewModel(t)
	m.reviewState.Review = &state.AIReview{Summary: "kept"}
	m = key(m, 'A')
	if m.reviewRunning || m.reviewState.Review == nil {
		t.Error("A cleared the caches or started a review during a refresh")
	}
	assertRefreshRefused(t, m, "A")
}

func TestRefreshGuard_LineComment(t *testing.T) {
	m := fileDiffModel(t)
	m.refreshing = true
	m = key(m, 'c')
	if m.commenting {
		t.Error("c opened a comment during a refresh")
	}
	assertRefreshRefused(t, m, "c")

	m = commentDraftModel(t, "nit")
	m.refreshing = true
	m = skey(m, "ctrl+s")
	if m.githubPosting || !m.commenting || m.commentInput.Value() != "nit" {
		t.Error("ctrl+s posted (or dropped) the comment during a refresh")
	}
	assertRefreshRefused(t, m, "ctrl+s")
}

func TestRefreshGuard_PostFindings(t *testing.T) {
	for _, k := range []rune{'c', 'C', 'g'} {
		m := reviewTabModel(t)
		m.refreshing = true
		m = key(m, k)
		if m.confirmOverlay != nil {
			t.Errorf("%c offered to post during a refresh", k)
		}
		assertRefreshRefused(t, m, string(k))
	}
}

// The picker starts another PR's load; a refresh of the previous PR must
// not make that load look like a refresh (kept view, OID comparison).
func TestRefreshGuard_PickerResetsRefresh(t *testing.T) {
	m := newTestModel(t)
	m.showPRPicker = true
	m.prPickerItems = []git.PRListItem{{Number: 42}}
	m.refreshing = true
	m.refreshOldOid = "abc123"
	m = skey(m, "enter")
	if m.refreshing || m.refreshOldOid != "" {
		t.Errorf("refreshing=%v refreshOldOid=%q after opening another PR", m.refreshing, m.refreshOldOid)
	}
}

// refreshDone is the DiffHashedMsg of a refresh, which syncs the state
// in memory (State nil), with hashes: path -> diff hash.
func refreshDone(hashes map[string]string) DiffHashedMsg {
	prFiles := make(map[string]bool, len(hashes))
	for p := range hashes {
		prFiles[p] = true
	}
	return DiffHashedMsg{Hashes: hashes, PRFiles: prFiles, RawDiffs: testDiffs()}
}

// What the user and tasks change while a refresh runs (review marks,
// resolved findings, chats) used to be lost: the refresh swapped in the
// state it had loaded from disk when it started. The refresh syncs the
// state in memory instead, so only the files whose diff changed lose
// their chat and mark (as on any refresh), and the result is saved.
func TestRefresh_KeepsChangesMadeMeanwhile(t *testing.T) {
	const kept, changed = "cmd/main.go", "README.md"
	m := newTestModel(t)
	m.refreshing = true
	m.focusedPane = PaneFileList
	cursorTo(t, &m, kept)
	m = skey(m, "space") // mark reviewed
	setReviewed(&m, changed)
	m.reviewState.SetFindingResolved("finding-1", true)
	m.reviewState.AppendChat(kept, state.Message{Role: "user", Content: "kept chat"})
	m.reviewState.AppendChat(changed, state.Message{Role: "user", Content: "old diff chat"})
	m.reviewState.AppendChat("", state.Message{Role: "user", Content: "PR chat"})

	hashes := make(map[string]string)
	for p, fs := range m.reviewState.Files {
		hashes[p] = fs.DiffHash
	}
	hashes[changed] = "new-hash"
	m = updateMsg(m, refreshDone(hashes))

	for _, st := range []*state.State{m.reviewState, loadState(t)} {
		if got := st.Files[kept].Status; got != state.StatusReviewed {
			t.Errorf("%s status %q, want the reviewed mark made during the refresh", kept, got)
		}
		if len(st.Files[kept].Chat) != 1 {
			t.Errorf("%s chat %v, want the message sent during the refresh", kept, st.Files[kept].Chat)
		}
		if !st.IsFindingResolved("finding-1") {
			t.Error("the finding resolved during the refresh is no longer resolved")
		}
		if got := st.Files[changed].Status; got != state.StatusModified {
			t.Errorf("%s status %q, want modified: its diff changed", changed, got)
		}
		if len(st.Files[changed].Chat) != 0 {
			t.Errorf("%s chat %v, want cleared: its diff changed", changed, st.Files[changed].Chat)
		}
	}
}

func loadState(t *testing.T) *state.State {
	t.Helper()
	st, err := state.Load("999")
	if err != nil {
		t.Fatalf("load saved state: %v", err)
	}
	return st
}

// A refresh that finds the state file corrupt keeps the state shown and
// says so; it used to open the corrupt-state modal, where Esc quits.
func TestRefresh_CorruptStateFlashes(t *testing.T) {
	m := newTestModel(t)
	m.refreshing = true
	before := m.reviewState
	m = updateMsg(m, DiffHashedMsg{Err: &state.CorruptStateError{Path: "/x/999.json", Cause: errors.New("bad json")}})
	if m.confirmOverlay != nil {
		t.Error("a refresh opened the corrupt-state modal (Esc there quits)")
	}
	if !strings.Contains(m.flashErr, "Refresh failed") {
		t.Errorf("flashErr = %q, want the refresh failure", m.flashErr)
	}
	if m.reviewState != before {
		t.Error("the state shown was replaced")
	}
}

// A refresh hashes the new diffs without loading the state from disk:
// it syncs the state in memory (above), and a corrupt state file can't
// stop it.
func TestRefresh_DoesNotLoadState(t *testing.T) {
	m := newTestModel(t)
	m.refreshing = true
	updated, cmd := m.Update(RefsFetchedMsg{})
	if !updated.(Model).refreshing {
		t.Fatal("refresh ended early")
	}
	msg, ok := runCmd(cmd).(DiffHashedMsg)
	if !ok {
		t.Fatalf("got %T, want DiffHashedMsg", runCmd(cmd))
	}
	if msg.State != nil || msg.Err != nil {
		t.Errorf("refresh loaded the state from disk (state %v, err %v)", msg.State != nil, msg.Err)
	}
}

// `o` is refused while AI runs (the refresh would change the state and
// diffs under it); it used to do nothing without saying why.
func TestRefresh_RefusedWhileAIRunsSaysWhy(t *testing.T) {
	m := newTestModel(t)
	m.focusedPane = PaneFileList
	m.chatRuns["cmd/main.go"] = &chatRun{reqID: 1, cancel: func() {}}
	m = key(m, 'o')
	if m.refreshing {
		t.Fatal("o refreshed while a chat runs")
	}
	if m.flashMsg == "" {
		t.Error("o refused without saying why")
	}
}

// Chat send is refused during a refresh: the footer must not offer it.
func TestRefreshGuard_FooterHidesChatSend(t *testing.T) {
	m := chatSendModel(t)
	m.chatInput.SetValue("why?")
	if !strings.Contains(footerText(m), "Enter") {
		t.Fatal("precondition: the footer offers Enter send")
	}
	m.refreshing = true
	if f := footerText(m); strings.Contains(f, "Enter") {
		t.Errorf("footer offers Enter send during a refresh: %q", f)
	}
}
