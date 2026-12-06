package ui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
)

// reopenViewAfterRefresh keeps the user where they were after a refresh
// that brought new commits: the same file, its diff reloaded in place, if
// it is still in the PR; otherwise the Overview. Actions and task output
// views refresh themselves.
func (m *Model) reopenViewAfterRefresh() tea.Cmd {
	switch m.viewMode {
	case viewModeFile:
		if m.fileTree.findNode(m.selectedFile) != nil {
			return m.reloadDiff()
		}
		// The file left the PR: fall back to the Overview, cursor included.
		m.fileTree.cursor = 0
		m.fileTree.ensureVisible()
	case viewModeOverview:
	default:
		return nil
	}
	m.selectedFile = ""
	m.rawDiffContent = ""
	m.viewMode = viewModeOverview
	m.setDiffContent(m.renderOverview())
	m.diffViewport.GotoTop()
	m.diffCursor = 0
	return nil
}

// diffRow is the content row under the diff cursor.
func (m *Model) diffRow() int {
	return m.diffViewport.YOffset() + m.diffCursor
}

// nextRow returns the first row in sorted rows after cur (dir > 0) or the
// last one before it (dir < 0).
func nextRow(rows []int, cur, dir int) (int, bool) {
	if dir > 0 {
		for _, r := range rows {
			if r > cur {
				return r, true
			}
		}
		return 0, false
	}
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i] < cur {
			return rows[i], true
		}
	}
	return 0, false
}

// hunkStarts returns the content rows where a hunk begins. Both diff
// renderers number every code row ("OLD│NEW│"); inside a hunk the numbers
// run on, so a row whose numbers jump starts a new hunk. Rows without
// numbers (hunk headers, comments, findings) are ignored.
func hunkStarts(content string) []int {
	var starts []int
	lastLeft, lastRight := 0, 0
	for i, line := range strings.Split(content, "\n") {
		info := parseDiffLine(line)
		if info.line == 0 {
			continue
		}
		continues := len(starts) > 0 &&
			(info.leftLine == 0 || info.leftLine == lastLeft+1) &&
			(info.rightLine == 0 || info.rightLine == lastRight+1)
		if !continues {
			starts = append(starts, i)
		}
		if info.leftLine > 0 {
			lastLeft = info.leftLine
		}
		if info.rightLine > 0 {
			lastRight = info.rightLine
		}
	}
	return starts
}

// jumpToHunk moves the diff cursor to the next (dir 1) or previous (-1)
// hunk of the shown file.
func (m *Model) jumpToHunk(dir int) tea.Cmd {
	if !m.hasFileSelected() {
		return nil
	}
	row, ok := nextRow(hunkStarts(m.diffContent), m.diffRow(), dir)
	if !ok {
		if dir > 0 {
			return m.setFlash("Last hunk")
		}
		return m.setFlash("First hunk")
	}
	m.focusDiffRow(row)
	return nil
}

// findingRows returns the sorted content rows of the diff lines that
// findings in file point at: new-side line numbers first, deleted lines
// for findings no new-side row matched. File-level findings (line 0) are
// drawn at the top, so they map to row 0.
func (m *Model) findingRows(content, file string) []int {
	lines := map[int]bool{}
	fileLevel := false
	for _, f := range m.reviewFindings {
		if f.File != file {
			continue
		}
		if f.Line <= 0 {
			fileLevel = true
		} else {
			lines[f.Line] = true
		}
	}
	if len(lines) == 0 && !fileLevel {
		return nil
	}
	diffLines := strings.Split(content, "\n")
	hit := map[int]bool{}
	matched := map[int]bool{}
	for i, l := range diffLines {
		if info := parseDiffLine(l); info.rightLine > 0 && lines[info.rightLine] {
			hit[i] = true
			matched[info.rightLine] = true
		}
	}
	for i, l := range diffLines {
		if info := parseDiffLine(l); info.rightLine == 0 && info.leftLine > 0 &&
			lines[info.leftLine] && !matched[info.leftLine] {
			hit[i] = true
		}
	}
	if fileLevel {
		hit[0] = true
	}
	var rows []int
	for i := range diffLines {
		if hit[i] {
			rows = append(rows, i)
		}
	}
	return rows
}

// jumpToNextFinding moves to the next (dir 1) or previous (-1) finding.
// While findings are shown inline it steps through the shown file's
// findings first; past the last one (or with inline findings hidden) it
// opens the next file in tree order that has findings, at its first (or,
// going back, last) finding.
func (m *Model) jumpToNextFinding(dir int) tea.Cmd {
	if m.pr == nil {
		return nil
	}
	if m.hasFileSelected() && m.showInlineFindings {
		if row, ok := nextRow(m.findingRows(m.diffContent, m.selectedFile), m.diffRow(), dir); ok {
			m.focusDiffRow(row)
			return nil
		}
	}

	// Line to open per file: the first finding going forward, the last
	// going back. File-level findings open at line 1.
	target := map[string]int{}
	for _, f := range m.reviewFindings {
		if f.File == "" {
			continue
		}
		line := max(f.Line, 1)
		if cur, ok := target[f.File]; !ok || (dir > 0 && line < cur) || (dir < 0 && line > cur) {
			target[f.File] = line
		}
	}
	files := m.fileTree.files()
	start := len(files) // before the first file when no file is shown
	for i, n := range files {
		if m.hasFileSelected() && n.path == m.selectedFile {
			start = i
		}
	}
	// Ring of len(files)+1 slots; the extra slot is "no file".
	size := len(files) + 1
	for i := 1; i < size; i++ {
		idx := ((start+i*dir)%size + size) % size
		if idx == len(files) {
			continue
		}
		if line, ok := target[files[idx].path]; ok {
			cmd := m.openFileAtLine(files[idx].path, line)
			// Stepping through findings is diff navigation, not a jump
			// from the Review panel: Esc must not send the user there.
			m.cameFromFinding = false
			return cmd
		}
	}
	return m.setFlash("No more findings")
}
