package ui

import (
	tea "charm.land/bubbletea/v2"
)

// paneTop is the screen row of the panes' top border: the header
// (viewHeader) takes the two rows above.
const paneTop = 2

// paneAt returns the pane drawn at screen cell (x, y), from the pane
// widths syncLayout computed and render lays out (one-cell gaps between
// panes); ok is false over the header, the footer and the gaps.
func (m Model) paneAt(x, y int) (pane Pane, ok bool) {
	if y < paneTop || y >= paneTop+m.contentHeight() || x < 0 {
		return 0, false
	}
	left := 0
	if m.showFilePanel {
		if x < m.filesWidths.pane {
			return PaneFileList, true
		}
		left = m.filesWidths.pane + 1
	}
	if x >= left && x < left+m.diffWidths.pane {
		return PaneDiff, true
	}
	left += m.diffWidths.pane + 1
	if m.showAIPanel && x >= left && x < left+m.aiWidths.pane {
		return PaneChat, true
	}
	return 0, false
}

// modalOpen reports whether a modal is up: it takes the keys, so the
// panes under it don't take clicks either.
func (m Model) modalOpen() bool {
	return m.showHelp || m.errorMsg != "" || m.showModelPicker || m.showSubmitReview ||
		m.showThemePicker || m.showPRPicker || m.confirmOverlay != nil ||
		m.actionMenuOverlay != nil || m.permissionOverlay != nil || m.questionOverlay != nil
}

// mouseClick focuses the pane under a left click. A click on a file
// list row also moves the cursor there and opens it as the keyboard
// does: a file or view previews in the diff, a folder expands or
// collapses.
func (m Model) mouseClick(msg tea.MouseClickMsg) (tea.Model, tea.Cmd) {
	m.chatClearArmed = false // as any key does
	// The comment box keeps focus until posted or cancelled, as with
	// the keyboard (Tab is typed into it).
	if msg.Button != tea.MouseLeft || !m.ready || m.loading || m.commenting || m.modalOpen() {
		return m, nil
	}
	pane, ok := m.paneAt(msg.X, msg.Y)
	if !ok {
		return m, nil
	}
	var cmds []tea.Cmd
	if pane != m.focusedPane {
		m.focusedPane = pane
		m.cameFromFinding = false // left the finding: Esc no longer returns
		cmds = append(cmds, m.syncFocus())
	}
	if pane == PaneFileList {
		row := msg.Y - paneTop - 1 // below the top border
		idx := m.fileTree.offset + row
		if row >= 0 && row < m.fileTree.height && idx < len(m.fileTree.flat) {
			m.fileTree.cursor = idx
			if m.fileTree.selectedIsDir() {
				m.fileTree.toggle()
			} else {
				cmds = append(cmds, m.previewCurrentFile())
			}
		}
	}
	return m, tea.Batch(cmds...)
}

// mouseWheel scrolls what is under the pointer: the help or error
// modal when one is up, else the pane under it, focused or not.
func (m Model) mouseWheel(msg tea.MouseWheelMsg) (tea.Model, tea.Cmd) {
	// 3 rows per tick is bubbles/viewport's default.
	delta := 0
	switch msg.Button {
	case tea.MouseWheelUp:
		delta = -3
	case tea.MouseWheelDown:
		delta = 3
	}
	switch {
	case m.showHelp:
		m.helpScroll = m.scrollHelp(delta)
		return m, nil
	case m.errorMsg != "":
		m.errorScroll = m.scrollError(delta)
		return m, nil
	case m.modalOpen():
		return m, nil
	}
	pane, ok := m.paneAt(msg.X, msg.Y)
	if !ok {
		return m, nil
	}
	var cmd tea.Cmd
	switch pane {
	case PaneFileList:
		// Moves the cursor as j/k do, previewing where it stops. Not
		// while commenting: that would swap the file under the box.
		if !m.commenting {
			m.fileTree.moveBy(delta)
			cmd = m.schedulePreview()
		}
	case PaneDiff:
		m.diffViewport, cmd = m.diffViewport.Update(msg)
	case PaneChat:
		// Tasks renders inline, without a viewport
		switch m.aiPanelTab {
		case tabReview:
			m.reviewViewport, cmd = m.reviewViewport.Update(msg)
		case tabChat:
			m.chatViewport, cmd = m.chatViewport.Update(msg)
		}
	}
	return m, cmd
}
