package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// The file list is navigated like the diff: the wheel over it moves
// the cursor as j/k do (previewing where it stops), PgDn/PgUp move a
// page, Home/End go to the ends. The wheel used to only shift the
// window, so it did nothing on a list that fits and left the cursor
// off screen on one that doesn't.

// tallTreeModel has a file list taller than its pane.
func tallTreeModel(t *testing.T) Model {
	t.Helper()
	m := newTestModel(t)
	m.height = 13
	m.syncLayout()
	if len(m.fileTree.flat) <= m.fileTree.height+1 {
		t.Fatalf("test needs a tree taller than the pane: %d rows, pane %d", len(m.fileTree.flat), m.fileTree.height)
	}
	m.fileTree.cursor, m.fileTree.offset = 0, 0
	return m
}

// assertTreeCursorShown checks the cursor's row is drawn in the file
// pane, where the screen shows the selected entry.
func assertTreeCursorShown(t *testing.T, m Model, when string) {
	t.Helper()
	ft := m.fileTree
	if ft.cursor < ft.offset || ft.cursor >= ft.offset+ft.height {
		t.Fatalf("%s: cursor %d outside the visible rows %d..%d", when, ft.cursor, ft.offset, ft.offset+ft.height-1)
	}
	lines := strings.Split(m.render(), "\n")
	row := ansi.Strip(lines[paneTop+1+ft.cursor-ft.offset])
	if name := ft.flat[ft.cursor].node.name; !strings.Contains(row, name) {
		t.Errorf("%s: selected %q is not on its screen row %q", when, name, row)
	}
}

func TestFileTree_WheelMovesCursor(t *testing.T) {
	m := tallTreeModel(t)
	last := len(m.fileTree.flat) - 1
	m.focusedPane = PaneDiff // the wheel acts on the pane under the pointer

	updated, cmd := m.Update(tea.MouseWheelMsg{X: 3, Y: paneTop + 3, Button: tea.MouseWheelDown})
	m = updated.(Model)
	if m.fileTree.cursor != 3 {
		t.Fatalf("one wheel tick down: cursor %d, want 3", m.fileTree.cursor)
	}
	// Like j/k: a debounced preview of the row it lands on.
	if tick, ok := runCmd(cmd).(previewTickMsg); !ok || tick.seq != m.previewSeq {
		t.Errorf("the wheel should schedule the debounced preview, got %#v", runCmd(cmd))
	}
	assertTreeCursorShown(t, m, "wheel down")

	for range last {
		m = wheel(m, 3, paneTop+3, tea.MouseWheelDown)
	}
	if m.fileTree.cursor != last {
		t.Errorf("wheel past the end: cursor %d, want the last row %d", m.fileTree.cursor, last)
	}
	assertTreeCursorShown(t, m, "wheel to the end")

	for range last {
		m = wheel(m, 3, paneTop+3, tea.MouseWheelUp)
	}
	if m.fileTree.cursor != 0 || m.fileTree.offset != 0 {
		t.Errorf("wheel past the top: cursor %d offset %d, want 0 0", m.fileTree.cursor, m.fileTree.offset)
	}

	// The comment box keeps the file it is on.
	m.commenting = true
	m = wheel(m, 3, paneTop+3, tea.MouseWheelDown)
	if m.fileTree.cursor != 0 {
		t.Error("the wheel moved the file list under the comment box")
	}
}

func TestFileTree_PageHomeEndKeys(t *testing.T) {
	m := tallTreeModel(t)
	m.focusedPane = PaneFileList
	page := m.fileTree.height
	last := len(m.fileTree.flat) - 1

	steps := []struct {
		key  string
		want int
	}{
		{"pgdown", page},
		{"pgdown", min(2*page, last)},
		{"end", last},
		{"pgdown", last}, // clamped at the end
		{"pgup", last - page},
		{"home", 0},
		{"pgup", 0}, // clamped at the top
	}
	for _, s := range steps {
		updated, cmd := m.Update(namedKey(s.key))
		m = updated.(Model)
		if m.fileTree.cursor != s.want {
			t.Fatalf("%s: cursor %d, want %d", s.key, m.fileTree.cursor, s.want)
		}
		if _, ok := runCmd(cmd).(previewTickMsg); !ok {
			t.Errorf("%s should schedule the debounced preview, as j/k do", s.key)
		}
		assertTreeCursorShown(t, m, s.key)
	}
}
