package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/andreujuanc/prr/internal/state"
)

// ── #24 the mouse is captured but clicks did nothing ────────────────────

func click(m Model, x, y int) Model {
	return updateMsg(m, tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
}

func wheel(m Model, x, y int, b tea.MouseButton) Model {
	return updateMsg(m, tea.MouseWheelMsg{X: x, Y: y, Button: b})
}

// paneLefts returns the screen columns of the panes' top-left corners
// as render draws them.
func paneLefts(t *testing.T, m Model) []int {
	t.Helper()
	row := []rune(ansi.Strip(strings.Split(m.render(), "\n")[paneTop]))
	var lefts []int
	for x, r := range row {
		if r == '╭' {
			lefts = append(lefts, x)
		}
	}
	return lefts
}

// Hit-testing must agree with what is drawn: each pane's top-left
// corner is in that pane, the gap before it in none.
func TestMouse_PaneAtMatchesRender(t *testing.T) {
	m := newTestModel(t)
	lefts := paneLefts(t, m)
	want := []Pane{PaneFileList, PaneDiff, PaneChat}
	if len(lefts) != len(want) {
		t.Fatalf("found %d pane corners, want %d", len(lefts), len(want))
	}
	for i, x := range lefts {
		if p, ok := m.paneAt(x, paneTop+1); !ok || p != want[i] {
			t.Errorf("x=%d: paneAt = %v,%v, want pane %d", x, p, ok, want[i])
		}
		if i > 0 {
			if _, ok := m.paneAt(x-1, paneTop+1); ok {
				t.Errorf("x=%d (gap) should be in no pane", x-1)
			}
		}
	}
	if _, ok := m.paneAt(lefts[1]+3, 0); ok {
		t.Error("the header is not a pane")
	}

	m.showFilePanel = false
	m.syncLayout()
	if lefts := paneLefts(t, m); len(lefts) != 2 {
		t.Fatalf("without the file panel: %d corners", len(lefts))
	} else if p, _ := m.paneAt(lefts[0], paneTop+1); p != PaneDiff {
		t.Errorf("without the file panel the first pane is %v, want the diff", p)
	}
}

// A click focuses the pane under it; on a file list row it also moves
// the cursor there and opens the file, as keyboard selection does.
func TestMouse_ClickFocusesAndSelects(t *testing.T) {
	m := newTestModel(t)
	lefts := paneLefts(t, m)
	m.focusedPane = PaneDiff

	idx := -1
	for i, e := range m.fileTree.flat {
		if e.node.path == "internal/ui/style.go" {
			idx = i
		}
	}
	m = click(m, 3, paneTop+1+idx-m.fileTree.offset)
	if m.focusedPane != PaneFileList || m.fileTree.selectedPath() != "internal/ui/style.go" {
		t.Fatalf("click on a file row: pane %v, cursor on %q", m.focusedPane, m.fileTree.selectedPath())
	}
	if m.selectedFile != "internal/ui/style.go" || m.viewMode != viewModeFile {
		t.Errorf("clicked file not opened: selectedFile %q", m.selectedFile)
	}

	// A folder row toggles it
	ui := dirEntry(t, &m, "ui")
	before := len(m.fileTree.flat)
	m = click(m, 3, paneTop+1+ui-m.fileTree.offset)
	if len(m.fileTree.flat) >= before {
		t.Error("click on an expanded folder should collapse it")
	}

	m = click(m, lefts[1]+5, paneTop+5)
	if m.focusedPane != PaneDiff {
		t.Errorf("click in the diff: pane %v", m.focusedPane)
	}

	m.aiPanelTab = tabChat
	m = click(m, lefts[2]+5, paneTop+5)
	if m.focusedPane != PaneChat || !m.chatInput.Focused() {
		t.Errorf("click in the AI panel: pane %v, chat input focused %v", m.focusedPane, m.chatInput.Focused())
	}

	// Under a modal the panes take no clicks
	m.showHelp = true
	m = click(m, 3, paneTop+3)
	if m.focusedPane != PaneChat {
		t.Error("a click went through the help modal")
	}
}

// The wheel scrolls the pane under the pointer, not the focused one.
func TestMouse_WheelScrollsPaneUnderPointer(t *testing.T) {
	m := newTestModel(t)
	showFile(&m, "internal/ui/model.go", longDiff())
	m.height = 14 // the file list no longer fits
	m.syncLayout()
	lefts := paneLefts(t, m)

	m.focusedPane = PaneFileList
	m = wheel(m, lefts[1]+5, paneTop+3, tea.MouseWheelDown)
	if m.diffViewport.YOffset() == 0 {
		t.Error("wheel over the diff did not scroll it")
	}
	if m.fileTree.offset != 0 {
		t.Error("wheel over the diff scrolled the focused file list")
	}

	m.focusedPane = PaneDiff
	diffOff := m.diffViewport.YOffset()
	treeCursor := m.fileTree.cursor
	m = wheel(m, 3, paneTop+3, tea.MouseWheelDown)
	if m.fileTree.cursor == treeCursor {
		t.Error("wheel over the file list did not move its cursor")
	}
	if m.diffViewport.YOffset() != diffOff {
		t.Error("wheel over the file list scrolled the focused diff")
	}

	m.reviewViewport.SetContent(longText())
	m.aiPanelTab = tabReview
	m = wheel(m, lefts[2]+5, paneTop+3, tea.MouseWheelDown)
	if m.reviewViewport.YOffset() == 0 {
		t.Error("wheel over the Review tab did not scroll it")
	}
}

// F2 turns mouse capture off so the terminal can select text, and back
// on; it works while typing and says which state it is in.
func TestMouse_F2TogglesCapture(t *testing.T) {
	m := chatTabModel(t, false)
	m.chatInput.SetValue("draft")
	f2 := tea.KeyPressMsg{Code: tea.KeyF2}

	m = updateMsg(m, f2)
	if m.View().MouseMode != tea.MouseModeNone || !strings.Contains(m.flashMsg, "off") {
		t.Fatalf("F2: mouse mode %v, flash %q; want capture off", m.View().MouseMode, m.flashMsg)
	}
	if m.chatInput.Value() != "draft" {
		t.Errorf("F2 changed the chat input: %q", m.chatInput.Value())
	}
	m = updateMsg(m, f2)
	if m.View().MouseMode != tea.MouseModeCellMotion || !strings.Contains(m.flashMsg, "on") {
		t.Errorf("F2 again: mouse mode %v, flash %q; want capture on", m.View().MouseMode, m.flashMsg)
	}
	if !helpKeys(m)["f2"] {
		t.Error("F2 is not in help")
	}
}

// Ctrl+K arms the clear of the chat on screen. Switching chats with the
// mouse used to keep it armed, so one Ctrl+K on the new chat wiped it.
func TestChatClear_ArmedOnlyForItsChat(t *testing.T) {
	const a, b = "cmd/main.go", "internal/ui/style.go"
	setup := func() Model {
		m := chatSendModel(t)
		m = openFile(t, m, a)
		m.reviewState.AppendChat(a, state.Message{Role: "user", Content: "A"})
		m.reviewState.AppendChat(b, state.Message{Role: "user", Content: "B"})
		m = skey(m, "ctrl+k")
		if !m.chatClearArmed {
			t.Fatal("first ctrl+k did not arm")
		}
		return m
	}

	// A click disarms, as any key does.
	m := setup()
	m = click(m, m.width-5, paneTop+3)
	if m.chatClearArmed {
		t.Error("a click left the chat clear armed")
	}

	// The chat on screen changed without a key or click: still armed,
	// but for A; Ctrl+K on B only asks.
	m = setup()
	m = openFile(t, m, b)
	m.focusedPane = PaneChat
	m = skey(m, "ctrl+k")
	if len(chatOf(m, b)) == 0 {
		t.Error("a single ctrl+k cleared B's chat, armed on A's")
	}
	m = skey(m, "ctrl+k")
	if len(chatOf(m, b)) != 0 {
		t.Error("a second ctrl+k on B should clear it")
	}
}

// The file pane is as wide as its visible rows: collapsing a folder
// narrows it and widens the diff. Hit-testing and the diff viewport
// used to keep the old widths until something else laid out again, so
// clicks near the border hit the wrong pane.
func TestTreeToggle_RelaysOutPanes(t *testing.T) {
	assertLaidOut := func(m Model, how string) {
		t.Helper()
		cols := m.columns()
		if m.filesWidths.pane != cols[0] || m.diffWidths.pane != cols[1] {
			t.Errorf("%s: hit-test widths %d/%d, drawn %d/%d", how,
				m.filesWidths.pane, m.diffWidths.pane, cols[0], cols[1])
		}
		if m.diffViewport.Width() != cols[1]-2 {
			t.Errorf("%s: diff viewport width %d, want %d", how, m.diffViewport.Width(), cols[1]-2)
		}
	}

	m := newTestModel(t)
	m.focusedPane = PaneFileList
	before := m.columns()[0]
	m.fileTree.cursor = dirEntry(t, &m, "internal")
	m = skey(m, "space") // collapse
	if m.columns()[0] == before {
		t.Fatal("precondition: collapsing internal/ should narrow the file pane")
	}
	assertLaidOut(m, "space")

	// A click on the folder row expands it back.
	m = click(m, 2, paneTop+1+dirEntry(t, &m, "internal")-m.fileTree.offset)
	if m.columns()[0] != before {
		t.Fatal("precondition: the click should expand internal/ again")
	}
	assertLaidOut(m, "click")
}
