package ui

import (
	"errors"
	"strings"
	"testing"

	"github.com/andreujuanc/prr/internal/git"
	"github.com/andreujuanc/prr/internal/state"
)

// ── helpers ─────────────────────────────────────────────────────────────

// setReviewed marks path reviewed in both the state and the tree.
func setReviewed(m *Model, path string) {
	m.reviewState.Files[path].Status = state.StatusReviewed
	m.fileTree.findNode(path).status = state.StatusReviewed
}

// cursorTo puts the tree cursor on the visible entry for path.
func cursorTo(t *testing.T, m *Model, path string) {
	t.Helper()
	for i, e := range m.fileTree.flat {
		if e.node.path == path && !e.node.isDir {
			m.fileTree.cursor = i
			return
		}
	}
	t.Fatalf("%s is not visible in the tree", path)
}

// dirEntry returns the flat index of the directory named name.
func dirEntry(t *testing.T, m *Model, name string) int {
	t.Helper()
	for i, e := range m.fileTree.flat {
		if e.node.isDir && e.node.name == name {
			return i
		}
	}
	t.Fatalf("dir %s is not visible", name)
	return -1
}

// showFile makes path the file shown in the diff pane, with content.
func showFile(m *Model, path, content string) {
	m.selectedFile = path
	m.viewMode = viewModeFile
	m.rawDiffContent = content
	m.diffContent = content
	m.setDiffContent(content)
	m.diffViewport.GotoTop()
	m.diffCursor = 0
}

// twoHunkDiff is a rendered diff in the "OLD│NEW│ code" shape both
// renderers produce: hunk 1 at new lines 1-4 (one deletion, one
// addition), a hunk header, an injected finding box, hunk 2 at 10-12.
const twoHunkDiff = "── model.go ──\n" + // row 0
	"@@ -1,3 +1,3 @@\n" + // row 1
	"  1│  1│ package ui\n" + // row 2: hunk 1
	"  2│   │ old line\n" + // row 3
	"   │  2│ new line\n" + // row 4
	"  3│  3│ type Model struct{}\n" + // row 5
	"  4│  4│ \n" + // row 6
	"@@ -10,3 +10,3 @@\n" + // row 7
	" 10│ 10│ func a() {}\n" + // row 8: hunk 2
	"╭─ finding ─╮\n" + // row 9: injected, no numbers
	"│ text      │\n" + // row 10
	" 11│ 11│ func b() {}\n" + // row 11
	" 12│ 12│ func c() {}" // row 12

// ── #11 refresh keeps the user's place ──────────────────────────────────

func TestRefresh_UpToDate_KeepsTreeStateAndSaysSo(t *testing.T) {
	m := newTestModel(t)
	setReviewed(&m, "README.md")
	m.fileTree.toggleHideReviewed() // hide README.md
	m.fileTree.cursor = dirEntry(t, &m, "cmd")
	m.fileTree.toggle() // collapse cmd/
	cursorTo(t, &m, "internal/ui/style.go")
	m.fileTree.actionStatus = git.ActionStatusFailed
	m.pr.HeadRefOid = strings.Repeat("a", 40) // real OIDs: the refresh log slices them

	m.focusedPane = PaneFileList
	m = key(m, 'o')
	if !m.refreshing {
		t.Fatal("o should start a background refresh")
	}
	if !strings.Contains(m.render(), "Refreshing…") {
		t.Error("a running refresh should show a Refreshing… status instead of the splash")
	}

	pr := testPR()
	pr.HeadRefOid = m.pr.HeadRefOid // same head: nothing new
	m = updateMsg(m, PRFetchedMsg{PR: pr})
	if m.refreshing || m.loading {
		t.Fatal("an up-to-date refresh should finish immediately")
	}
	if m.flashMsg != "Up to date" {
		t.Errorf("flash = %q, want \"Up to date\"", m.flashMsg)
	}
	if got := m.fileTree.selectedPath(); got != "internal/ui/style.go" {
		t.Errorf("cursor moved to %q; the rebuild must keep the user's place", got)
	}
	if !m.fileTree.hideReviewed {
		t.Error("hide-reviewed filter was reset by the refresh")
	}
	if m.fileTree.flat[dirEntry(t, &m, "cmd")].node.expanded {
		t.Error("collapsed folder was re-expanded by the refresh")
	}
	if m.fileTree.actionStatus != git.ActionStatusFailed {
		t.Error("Actions status dot was dropped by the refresh")
	}
}

func TestRefresh_PRUpdated_StaysOnSameFile(t *testing.T) {
	m := newTestModel(t)
	cursorTo(t, &m, "internal/ui/style.go")
	showFile(&m, "internal/ui/style.go", twoHunkDiff)
	m.refreshing = true

	updated, cmd := m.Update(DiffHashedMsg{State: testState(), RawDiffs: testDiffs()})
	m = updated.(Model)
	if m.refreshing {
		t.Error("refresh should be over once the new diffs are in")
	}
	if m.viewMode != viewModeFile || m.selectedFile != "internal/ui/style.go" {
		t.Errorf("view = %v %q; a refresh with new commits must not jump to the Overview",
			m.viewMode, m.selectedFile)
	}
	if got := m.fileTree.selectedPath(); got != "internal/ui/style.go" {
		t.Errorf("tree cursor = %q, want the shown file", got)
	}
	if m.flashMsg != "PR updated" {
		t.Errorf("flash = %q, want \"PR updated\"", m.flashMsg)
	}
	if cmd == nil {
		t.Error("the shown file's diff should be reloaded")
	}
}

func TestRefresh_PRUpdated_FileGoneFallsBackToOverview(t *testing.T) {
	m := newTestModel(t)
	cursorTo(t, &m, "internal/ui/style.go")
	showFile(&m, "internal/ui/style.go", twoHunkDiff)
	m.refreshing = true
	pr := testPR()
	pr.Files = pr.Files[:2] // style.go no longer in the PR
	m.pr = pr

	m = updateMsg(m, DiffHashedMsg{State: testState(), RawDiffs: testDiffs()})
	if m.viewMode != viewModeOverview || m.selectedFile != "" {
		t.Errorf("view = %v %q, want the Overview", m.viewMode, m.selectedFile)
	}
	if !m.fileTree.selectedIsOverview() {
		t.Error("tree cursor should follow the view to the Overview")
	}
}

func TestRefresh_InitialLoadStillOpensOverview(t *testing.T) {
	m := newTestModel(t)
	showFile(&m, "internal/ui/style.go", twoHunkDiff)
	// Not a refresh: the first load (or a reload) lands on the Overview.
	m = updateMsg(m, DiffHashedMsg{State: testState(), RawDiffs: testDiffs()})
	if m.viewMode != viewModeOverview {
		t.Errorf("viewMode = %v, want the Overview on initial load", m.viewMode)
	}
}

func TestRefresh_FailureFlashesAndKeepsView(t *testing.T) {
	m := newTestModel(t)
	showFile(&m, "internal/ui/style.go", twoHunkDiff)
	m.refreshing = true
	m.refreshOldOid = m.pr.HeadRefOid

	m = updateMsg(m, PRFetchedMsg{Err: errors.New("offline")})
	if m.refreshing {
		t.Error("a failed refresh must not stay in flight")
	}
	if !strings.Contains(m.flashErr, "Refresh failed") {
		t.Errorf("error flash = %q, want a refresh failure", m.flashErr)
	}
	if m.selectedFile != "internal/ui/style.go" || m.diffContent != twoHunkDiff {
		t.Error("a failed refresh replaced the diff the user was reading")
	}
}

// ── #12 reviewed toggle and tree/diff sync ──────────────────────────────

func TestSpaceInDiff_TogglesShownFileNotTreeCursor(t *testing.T) {
	m := newTestModel(t)
	cursorTo(t, &m, "cmd/main.go")
	showFile(&m, "internal/ui/model.go", twoHunkDiff)
	m.focusedPane = PaneDiff

	m = skey(m, "space")
	if got := m.reviewState.Files["internal/ui/model.go"].Status; got != state.StatusReviewed {
		t.Errorf("shown file status = %s, want reviewed", got)
	}
	if got := m.reviewState.Files["cmd/main.go"].Status; got != state.StatusUnreviewed {
		t.Errorf("tree-cursor file status = %s; Space in the diff must not touch it", got)
	}
	if m.fileTree.findNode("internal/ui/model.go").status != state.StatusReviewed {
		t.Error("tree icon for the shown file was not updated")
	}
}

func TestHideReviewed_CursorStaysOnVisibleFile(t *testing.T) {
	m := newTestModel(t)
	setReviewed(&m, "cmd/main.go") // above the cursor: its rows disappear
	cursorTo(t, &m, "internal/ui/model.go")
	m.focusedPane = PaneFileList

	m = key(m, 'r')
	if got := m.fileTree.selectedPath(); got != "internal/ui/model.go" {
		t.Errorf("cursor = %q; hiding rows above must not move it to another file", got)
	}
}

func TestHideReviewed_HiddenCursorFileSyncsDiff(t *testing.T) {
	m := newTestModel(t)
	setReviewed(&m, "internal/ui/model.go")
	cursorTo(t, &m, "internal/ui/model.go")
	showFile(&m, "internal/ui/model.go", twoHunkDiff)
	m.focusedPane = PaneFileList

	m = key(m, 'r') // hides the shown file; the cursor lands on the next row
	if got := m.fileTree.selectedPath(); got == "" || got != m.selectedFile {
		t.Errorf("tree cursor %q and shown file %q out of sync after r", got, m.selectedFile)
	}

	// The repro from the bug: Tab to the diff, Space toggles what is shown.
	m.focusedPane = PaneDiff
	shown := m.selectedFile
	m = skey(m, "space")
	if m.reviewState.Files[shown].Status != state.StatusReviewed {
		t.Errorf("Space marked something other than the shown file %q", shown)
	}
}

func TestFindingJump_RevealsFileHiddenByFilter(t *testing.T) {
	m := newTestModel(t)
	setReviewed(&m, "internal/ui/model.go")
	m.fileTree.toggleHideReviewed()
	m.reviewFindings = []state.ReviewFinding{{File: "internal/ui/model.go", Line: 2, Title: "x"}}

	m.jumpToFinding(0)
	if got := m.fileTree.selectedPath(); got != "internal/ui/model.go" {
		t.Errorf("tree cursor = %q; jumping into a hidden reviewed file must select it", got)
	}
	if !m.fileTree.hideReviewed {
		t.Error("the filter should stay on; only the jump target is revealed")
	}

	// Turning the filter off and on again ends the reveal.
	m.fileTree.toggleHideReviewed()
	m.fileTree.toggleHideReviewed()
	for _, p := range fileTreePaths(m) {
		if p == "internal/ui/model.go" {
			t.Error("reveal should not outlive a filter toggle")
		}
	}
}

func TestFindingJump_ExpandsOnlyTheTargetsFolders(t *testing.T) {
	m := newTestModel(t)
	m.fileTree.cursor = dirEntry(t, &m, "cmd")
	m.fileTree.toggle()
	m.fileTree.cursor = dirEntry(t, &m, "internal")
	m.fileTree.toggle()
	m.reviewFindings = []state.ReviewFinding{{File: "internal/ui/model.go", Line: 2}}

	m.jumpToFinding(0)
	if got := m.fileTree.selectedPath(); got != "internal/ui/model.go" {
		t.Fatalf("tree cursor = %q, want the finding's file", got)
	}
	if m.fileTree.flat[dirEntry(t, &m, "cmd")].node.expanded {
		t.Error("unrelated collapsed folder was expanded by the jump")
	}
}

// ── #13 review placeholder ──────────────────────────────────────────────

func TestReviewPlaceholder_NamesTheReviewKey(t *testing.T) {
	m := newTestModel(t)
	m.aiPanelTab = tabReview
	m.renderActiveAIView()
	out := m.reviewViewport.View()
	if !strings.Contains(out, "press a to start") { // the viewport cuts the tail
		t.Errorf("placeholder should name a, the key that starts a review; got %q", out)
	}
}

// ── #19 hunk and finding navigation in the diff ─────────────────────────

func TestHunkStarts(t *testing.T) {
	got := hunkStarts(twoHunkDiff)
	if len(got) != 2 || got[0] != 2 || got[1] != 8 {
		t.Errorf("hunkStarts = %v, want [2 8]: a deletion/addition pair and an injected box stay in one hunk", got)
	}
}

func TestDiffKeys_NextPrevHunk(t *testing.T) {
	m := newTestModel(t)
	showFile(&m, "internal/ui/model.go", twoHunkDiff)
	m.focusedPane = PaneDiff
	tab := m.aiPanelTab

	m = key(m, ']')
	if got := m.diffRow(); got != 2 {
		t.Fatalf("] from the top: row %d, want 2 (first hunk)", got)
	}
	m = key(m, ']')
	if got := m.diffRow(); got != 8 {
		t.Fatalf("] again: row %d, want 8 (second hunk)", got)
	}
	m = key(m, ']')
	if got := m.diffRow(); got != 8 || m.flashMsg != "Last hunk" {
		t.Errorf("] at the last hunk: row %d flash %q, want to stay and say so", got, m.flashMsg)
	}
	m = key(m, '[')
	if got := m.diffRow(); got != 2 {
		t.Errorf("[: row %d, want 2", got)
	}
	if m.aiPanelTab != tab {
		t.Error("[ / ] in the diff pane must not cycle the AI panel tabs")
	}
}

func findingsModel(t *testing.T) Model {
	m := newTestModel(t)
	m.reviewFindings = []state.ReviewFinding{
		{File: "README.md", Line: 1, Title: "readme"},
		{File: "internal/ui/model.go", Line: 11, Title: "b"},
		{File: "internal/ui/model.go", Line: 2, Title: "new line"},
	}
	showFile(&m, "internal/ui/model.go", twoHunkDiff)
	m.focusedPane = PaneDiff
	return m
}

func TestDiffKeys_NextFinding_InFileThenNextFile(t *testing.T) {
	m := findingsModel(t)

	m = key(m, '}')
	if got := m.diffRow(); got != 4 {
		t.Fatalf("} : row %d, want 4 (new line 2)", got)
	}
	m = key(m, '}')
	if got := m.diffRow(); got != 11 {
		t.Fatalf("} : row %d, want 11 (line 11)", got)
	}
	m = key(m, '}') // past the file's last finding: next file in tree order
	if m.selectedFile != "README.md" || m.pendingScrollLine != 1 {
		t.Fatalf("} past the last finding: file %q line %d, want README.md:1",
			m.selectedFile, m.pendingScrollLine)
	}
	if m.cameFromFinding {
		t.Error("stepping findings in the diff must not arm Esc-to-review")
	}
	if m.fileTree.selectedPath() != "README.md" {
		t.Error("tree cursor should follow to the finding's file")
	}

	m = key(m, '{') // back: previous file with findings, at its last finding
	if m.selectedFile != "internal/ui/model.go" || m.pendingScrollLine != 11 {
		t.Errorf("{ : file %q line %d, want internal/ui/model.go:11",
			m.selectedFile, m.pendingScrollLine)
	}
}

func TestDiffKeys_NextFinding_InlineHiddenGoesAcrossFiles(t *testing.T) {
	m := findingsModel(t)
	m.showInlineFindings = false

	m = key(m, '}')
	if m.selectedFile != "README.md" {
		t.Errorf("with inline findings hidden, } should open the next file's finding; at %q", m.selectedFile)
	}
}

func TestDiffKeys_NextFinding_NoneLeft(t *testing.T) {
	m := findingsModel(t)
	m.reviewFindings = m.reviewFindings[1:] // only model.go has findings
	m.diffViewport.SetYOffset(0)
	m.diffCursor = 12

	m = key(m, '}')
	if m.selectedFile != "internal/ui/model.go" || m.flashMsg != "No more findings" {
		t.Errorf("file %q flash %q, want to stay and say no more findings", m.selectedFile, m.flashMsg)
	}
}

// ── #25 navigation dead ends ────────────────────────────────────────────

func TestEsc_StaleFindingReturnIsCleared(t *testing.T) {
	m := newTestModel(t)
	m.reviewFindings = []state.ReviewFinding{{File: "internal/ui/model.go", Line: 2}}
	m.jumpToFinding(0)
	if !m.cameFromFinding {
		t.Fatal("precondition: a finding jump arms Esc-to-review")
	}

	// The user moves to another file: Esc must stay in the diff.
	cursorTo(t, &m, "README.md")
	m.previewCurrentFile()
	m = skey(m, "esc")
	if m.focusedPane != PaneDiff {
		t.Error("Esc jumped back to the review after the user had moved to another file")
	}

	// Tabbing away and back also ends it.
	m.jumpToFinding(0)
	m = skey(m, "tab")
	m = skey(m, "shift+tab")
	m = skey(m, "esc")
	if m.focusedPane != PaneDiff {
		t.Error("Esc jumped back to the review after the user had left the diff pane")
	}

	// Right after a jump it still works.
	m.jumpToFinding(0)
	m = skey(m, "esc")
	if m.focusedPane != PaneChat {
		t.Error("Esc right after a finding jump should return to the review")
	}
}

func TestNextUnreviewed_FlashesWhenAllReviewed(t *testing.T) {
	m := newTestModel(t)
	for _, f := range testPR().Files {
		setReviewed(&m, f.Path)
	}
	m = key(m, 'n')
	if m.flashMsg != "All files reviewed" {
		t.Errorf("flash = %q, want \"All files reviewed\"", m.flashMsg)
	}
}

func TestNextUnreviewed_OnlyCurrentLeft(t *testing.T) {
	m := newTestModel(t)
	for _, f := range testPR().Files {
		if f.Path != "README.md" {
			setReviewed(&m, f.Path)
		}
	}
	cursorTo(t, &m, "README.md")
	m = key(m, 'n')
	if m.flashMsg != "No other unreviewed files" || m.fileTree.selectedPath() != "README.md" {
		t.Errorf("flash %q cursor %q", m.flashMsg, m.fileTree.selectedPath())
	}
}

func TestNextPrevUnreviewed_EntersCollapsedFolders(t *testing.T) {
	m := newTestModel(t)
	m.fileTree.cursor = dirEntry(t, &m, "internal")
	m.fileTree.toggle() // collapse internal/: agent.go, model.go, style.go
	cursorTo(t, &m, "cmd/main.go")

	m = key(m, 'n')
	if got := m.fileTree.selectedPath(); got != "internal/ai/agent.go" {
		t.Fatalf("n = %q; files in collapsed folders must not be skipped", got)
	}

	m.fileTree.cursor = dirEntry(t, &m, "internal")
	m.fileTree.toggle()
	cursorTo(t, &m, "README.md")
	m = key(m, 'p')
	if got := m.fileTree.selectedPath(); got != "internal/ui/style.go" {
		t.Errorf("p = %q, want internal/ui/style.go from the collapsed folder", got)
	}
}

// ── AI panel follows the shown file ─────────────────────────────────────

// chatHeight returns the chat viewport height syncLayout gives m's
// current view: shorter when the chat input shows, full while the
// chat on screen streams (the input hides).
func chatHeight(m Model) int {
	m.syncLayout()
	return m.chatViewport.Height()
}

// } past the last finding opens the next file with findings. The chat
// pane must switch to that file's chat with it: it used to keep showing
// the previous file's chat while Enter sent to the new one.
func TestNextFinding_OtherFile_ShowsItsChat(t *testing.T) {
	const a, b = "cmd/main.go", "internal/ui/style.go"
	m := chatSendModel(t)
	m = openFile(t, m, a)
	m.reviewState.AppendChat(a, state.Message{Role: "user", Content: "about A"})
	m = deliver(m, m.renderActiveAIView())
	m.chatRuns[b] = &chatRun{reqID: 1, cancel: func() {}} // B's chat streams: its input hides
	m.reviewFindings = []state.ReviewFinding{{File: b, Line: 1, Title: "x"}}
	m.focusedPane = PaneDiff
	m.syncFocus()

	m = key(m, '}')
	if m.chatKey() != b {
		t.Fatalf("chat key %q after } , want %s", m.chatKey(), b)
	}
	if m.chatViewKey != b {
		t.Errorf("chat pane shows chat %q, want %s's", m.chatViewKey, b)
	}
	if got, want := m.chatViewport.Height(), chatHeight(m); got != want {
		t.Errorf("chat viewport height %d, want %d (B streams: no input)", got, want)
	}
}

// The Actions view has no file: the chat pane shows the PR chat, where
// Enter sends.
func TestActionsView_ShowsPRChat(t *testing.T) {
	const a = "cmd/main.go"
	m := chatSendModel(t)
	m = openFile(t, m, a)
	m.fileTree.cursor = 1 // Actions, second row
	if !m.fileTree.selectedIsActions() {
		t.Fatal("row 1 is not Actions")
	}
	m = deliver(m, m.previewCurrentFile())
	if m.chatKey() != "" || m.chatViewKey != "" {
		t.Errorf("chat key %q, pane shows %q: both should be the PR chat", m.chatKey(), m.chatViewKey)
	}
}
