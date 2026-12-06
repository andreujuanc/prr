package ui

import (
	"fmt"
	"sort"
	"strings"

	"github.com/andreujuanc/prr/internal/git"
	"github.com/andreujuanc/prr/internal/state"
)

// ── File tree types ─────────────────────────────────────────────────────

// treeNode represents a directory or file in the tree.
type treeNode struct {
	name       string // just the segment name (e.g., "model.go")
	path       string // full path (e.g., "internal/ui/model.go"), empty for dirs
	isDir      bool
	isOverview bool // special PR overview item
	isActions  bool // special GitHub Actions status item
	children   []*treeNode
	additions  int
	deletions  int
	status     state.ReviewStatus
	expanded   bool
	skipReason string // non-empty if skipped from AI review (e.g. "binary", "generated", "large")
}

// fileTree is a navigable file tree component.
type fileTree struct {
	root         *treeNode
	flat         []flatEntry // flattened visible entries for navigation
	cursor       int
	width        int
	height       int
	offset       int              // scroll offset
	hideReviewed bool             // when true, reviewed files are hidden
	actionStatus git.ActionStatus // aggregate actions status for sidebar icon
	revealed     string           // reviewed file shown despite hideReviewed (a jump target)
}

// flatEntry is a single visible row in the tree.
type flatEntry struct {
	node  *treeNode
	depth int
}

// ── Build tree from file list ───────────────────────────────────────────

func newFileTree(files []fileInfo) fileTree {
	root := &treeNode{name: "", isDir: true, expanded: true}

	for _, f := range files {
		parts := strings.Split(f.path, "/")
		current := root
		for i, part := range parts {
			isLast := i == len(parts)-1
			if isLast {
				// File node
				current.children = append(current.children, &treeNode{
					name:       part,
					path:       f.path,
					isDir:      false,
					additions:  f.additions,
					deletions:  f.deletions,
					status:     f.status,
					skipReason: f.skipReason,
				})
			} else {
				// Find or create directory node
				found := false
				for _, child := range current.children {
					if child.isDir && child.name == part {
						current = child
						found = true
						break
					}
				}
				if !found {
					dir := &treeNode{name: part, isDir: true, expanded: true}
					current.children = append(current.children, dir)
					current = dir
				}
			}
		}
	}

	// Sort: dirs first, then alphabetical
	sortTree(root)

	// Collapse single-child directories (e.g., internal/ui -> internal/ui)
	collapseTree(root)

	ft := fileTree{root: root, cursor: 0}
	ft.flatten()
	return ft
}

// fileInfo holds data needed to build the tree.
type fileInfo struct {
	path       string
	additions  int
	deletions  int
	status     state.ReviewStatus
	skipReason string // non-empty if file is skipped from AI review
}

func sortTree(node *treeNode) {
	sort.Slice(node.children, func(i, j int) bool {
		a, b := node.children[i], node.children[j]
		if a.isDir != b.isDir {
			return a.isDir // dirs first
		}
		return a.name < b.name
	})
	for _, child := range node.children {
		if child.isDir {
			sortTree(child)
		}
	}
}

// collapseTree merges single-child directory chains: a/b/c -> a/b/c
func collapseTree(node *treeNode) {
	for i, child := range node.children {
		if child.isDir {
			collapseTree(child)
			// If this dir has exactly one child and it's also a dir, merge
			for len(child.children) == 1 && child.children[0].isDir {
				grandchild := child.children[0]
				child.name = child.name + "/" + grandchild.name
				child.children = grandchild.children
			}
			node.children[i] = child
		}
	}
}

// ── Flatten visible entries ─────────────────────────────────────────────

func (ft *fileTree) flatten() {
	ft.flat = ft.flat[:0]
	// Insert PR Overview as the first item
	ft.flat = append(ft.flat, flatEntry{
		node:  &treeNode{name: "PR Overview", isOverview: true},
		depth: 0,
	})
	// Insert Actions status as the second item
	ft.flat = append(ft.flat, flatEntry{
		node:  &treeNode{name: "Actions", isActions: true},
		depth: 0,
	})
	ft.flattenNode(ft.root, -1) // root is invisible, children start at depth 0
}

func (ft *fileTree) flattenNode(node *treeNode, depth int) {
	if depth >= 0 {
		// Skip reviewed files when hideReviewed is on
		if ft.hideReviewed && !node.isDir && !node.isOverview && !node.isActions && node.status == state.StatusReviewed && node.path != ft.revealed {
			return
		}
		// Skip dirs that have no visible descendants
		if ft.hideReviewed && node.isDir && !ft.hasVisibleDescendants(node) {
			return
		}
		ft.flat = append(ft.flat, flatEntry{node: node, depth: depth})
	}
	if node.isDir && node.expanded {
		for _, child := range node.children {
			ft.flattenNode(child, depth+1)
		}
	}
}

// hasVisibleDescendants returns true if a dir node contains at least one
// non-reviewed file (recursively).
func (ft *fileTree) hasVisibleDescendants(node *treeNode) bool {
	for _, child := range node.children {
		if child.isDir {
			if ft.hasVisibleDescendants(child) {
				return true
			}
		} else if child.status != state.StatusReviewed || child.path == ft.revealed {
			return true
		}
	}
	return false
}

// folderStatus computes the aggregate review status for a directory node
// by examining all descendant files (recursively).
//
// Returns StatusReviewed if every file is reviewed, StatusModified if any
// file has been modified since its last review, and StatusUnreviewed otherwise.
// Returns StatusUnreviewed for empty directories (no file descendants).
func folderStatus(node *treeNode) state.ReviewStatus {
	if !node.isDir {
		return node.status
	}

	hasFiles := false
	allReviewed := true
	hasModified := false

	var walk func(n *treeNode)
	walk = func(n *treeNode) {
		for _, child := range n.children {
			if child.isDir {
				walk(child)
			} else {
				hasFiles = true
				switch child.status {
				case state.StatusReviewed:
					// ok
				case state.StatusModified:
					allReviewed = false
					hasModified = true
				default:
					allReviewed = false
				}
			}
		}
	}
	walk(node)

	if !hasFiles {
		return state.StatusUnreviewed
	}
	if allReviewed {
		return state.StatusReviewed
	}
	if hasModified {
		return state.StatusModified
	}
	return state.StatusUnreviewed
}

// ── Navigation ──────────────────────────────────────────────────────────

func (ft *fileTree) toggleHideReviewed() {
	ft.hideReviewed = !ft.hideReviewed
	ft.revealed = ""
	ft.refilter()
}

// refilter re-flattens after the visible set changed (filter toggle or a
// status change). The cursor stays on the same entry while it is still
// visible, so the row under it does not silently change; if the entry
// was hidden, the cursor stays at the same index (the next row).
func (ft *fileTree) refilter() {
	var cur *treeNode
	if ft.cursor >= 0 && ft.cursor < len(ft.flat) {
		cur = ft.flat[ft.cursor].node
	}
	ft.flatten()
	for i, e := range ft.flat {
		if cur != nil && e.node == cur {
			ft.cursor = i
			ft.ensureVisible()
			return
		}
	}
	if ft.cursor >= len(ft.flat) {
		ft.cursor = len(ft.flat) - 1
	}
	if ft.cursor < 0 {
		ft.cursor = 0
	}
	ft.ensureVisible()
}

func (ft *fileTree) moveUp() {
	if ft.cursor > 0 {
		ft.cursor--
		ft.ensureVisible()
	}
}

func (ft *fileTree) moveDown() {
	if ft.cursor < len(ft.flat)-1 {
		ft.cursor++
		ft.ensureVisible()
	}
}

// moveToParent moves the cursor to the parent directory of the current entry.
// It scans backwards for the nearest directory entry at a shallower depth.
func (ft *fileTree) moveToParent() {
	if ft.cursor <= 0 || ft.cursor >= len(ft.flat) {
		return
	}
	currentDepth := ft.flat[ft.cursor].depth
	for i := ft.cursor - 1; i >= 0; i-- {
		e := ft.flat[i]
		if e.node.isDir && e.depth < currentDepth {
			ft.cursor = i
			ft.ensureVisible()
			return
		}
	}
}

func (ft *fileTree) toggle() {
	if ft.cursor >= 0 && ft.cursor < len(ft.flat) {
		entry := ft.flat[ft.cursor]
		if entry.node.isDir {
			entry.node.expanded = !entry.node.expanded
			ft.flatten()
			// Clamp cursor
			if ft.cursor >= len(ft.flat) {
				ft.cursor = len(ft.flat) - 1
			}
		}
	}
}

func (ft *fileTree) selectedPath() string {
	if ft.cursor >= 0 && ft.cursor < len(ft.flat) {
		return ft.flat[ft.cursor].node.path
	}
	return ""
}

func (ft *fileTree) selectedIsDir() bool {
	if ft.cursor >= 0 && ft.cursor < len(ft.flat) {
		n := ft.flat[ft.cursor].node
		return n.isDir && !n.isOverview && !n.isActions
	}
	return false
}

func (ft *fileTree) selectedIsOverview() bool {
	if ft.cursor >= 0 && ft.cursor < len(ft.flat) {
		return ft.flat[ft.cursor].node.isOverview
	}
	return false
}

func (ft *fileTree) selectedIsActions() bool {
	if ft.cursor >= 0 && ft.cursor < len(ft.flat) {
		return ft.flat[ft.cursor].node.isActions
	}
	return false
}

func (ft *fileTree) ensureVisible() {
	if ft.cursor < ft.offset {
		ft.offset = ft.cursor
	}
	if ft.cursor >= ft.offset+ft.height {
		ft.offset = ft.cursor - ft.height + 1
	}
}

// moveBy moves the cursor delta rows, clamped to the first and last
// row, and scrolls it into view: the wheel moves it a few rows,
// PgUp/PgDn a page, Home/End to the ends.
func (ft *fileTree) moveBy(delta int) {
	if len(ft.flat) == 0 {
		return
	}
	ft.cursor = min(max(ft.cursor+delta, 0), len(ft.flat)-1)
	ft.ensureVisible()
}

// ── Render ──────────────────────────────────────────────────────────────

func (ft *fileTree) View() string {
	if len(ft.flat) == 0 {
		return styleTextMuted.Render("  No files")
	}

	var lines []string
	end := min(ft.offset+ft.height, len(ft.flat))

	for i := ft.offset; i < end; i++ {
		entry := ft.flat[i]
		isSelected := i == ft.cursor

		var line string
		if entry.node.isOverview {
			icon := styleAccentMauveBold.Render("◆ ")
			if isSelected {
				line = icon + styleAccentBlueBold.Render(entry.node.name)
			} else {
				line = icon + styleAccentMauveBold.Render(entry.node.name)
			}
		} else if entry.node.isActions {
			// Status dot colored by aggregate action status
			var statusDot string
			switch ft.actionStatus {
			case git.ActionStatusPassed:
				statusDot = ftIconReviewedSt.Render("●")
			case git.ActionStatusFailed:
				statusDot = ftIconModifiedSt.Render("●")
			case git.ActionStatusInProgress:
				statusDot = styleAccentYellow.Render("●")
			default:
				statusDot = styleTextMuted.Render("●")
			}
			icon := styleTextMuted.Render("⚙ ")
			if isSelected {
				line = icon + styleAccentBlueBold.Render(entry.node.name) + " " + statusDot
			} else {
				line = icon + styleTextSecondary.Render(entry.node.name) + " " + statusDot
			}
		} else if entry.node.isDir {
			indent := strings.Repeat("  ", entry.depth)
			icon := "▸ "
			if entry.node.expanded {
				icon = "▾ "
			}
			name := entry.node.name + "/"

			// Folder status indicator
			var statusIcon string
			switch folderStatus(entry.node) {
			case state.StatusReviewed:
				statusIcon = " " + ftIconReviewedSt.Render("✓")
			case state.StatusModified:
				statusIcon = " " + ftIconModifiedSt.Render("⟳")
			default:
				statusIcon = ""
			}

			if isSelected {
				line = indent + styleAccentBlue.Render(icon) + styleAccentBlueBold.Render(name) + statusIcon
			} else {
				if entry.node.expanded {
					line = indent + styleAccentBlue.Render(icon) + ftDimDirName.Render(name) + statusIcon
				} else {
					line = indent + styleAccentBlue.Render(icon) + ftDirNameStyle.Render(name) + statusIcon
				}
			}
		} else {
			indent := strings.Repeat("  ", entry.depth)
			// Status icon
			var icon string
			switch entry.node.status {
			case state.StatusReviewed:
				icon = ftIconReviewedSt.Render("✓ ")
			case state.StatusModified:
				icon = ftIconModifiedSt.Render("⟳ ")
			default:
				icon = ftIconUnreviewSt.Render("○ ")
			}

			stats := ftAddClr.Render(fmt.Sprintf("+%d", entry.node.additions)) +
				" " + ftDelClr.Render(fmt.Sprintf("−%d", entry.node.deletions))

			// Skip reason tag for files excluded from AI review
			skipTag := ""
			if entry.node.skipReason != "" {
				skipTag = " " + styleTextMuted.Render("["+entry.node.skipReason+"]")
			}

			name := entry.node.name
			if isSelected {
				line = indent + icon + styleAccentBlueBold.Render(name) + "  " + stats + skipTag
			} else {
				line = indent + icon + styleTextSecondary.Render(name) + "  " + stats + skipTag
			}
		}

		// Selection affordance: left bar + tinted background via the
		// shared SelectableRow primitive.
		rowW := max(ft.width-1, 3)
		line = SelectableRow(line, rowW, isSelected)

		lines = append(lines, line)
	}

	// Pad remaining lines
	for len(lines) < ft.height {
		lines = append(lines, "")
	}

	return strings.Join(lines, "\n")
}

// selectByPath moves the cursor to the file entry matching path.
// If the file is inside a collapsed directory, its parent dirs are
// expanded; if hideReviewed hides it, it is revealed until the filter is
// toggled or another file is revealed. Returns true if the path was found.
func (ft *fileTree) selectByPath(path string) bool {
	// First try finding it in the current flat list.
	for i, entry := range ft.flat {
		if entry.node.path == path {
			ft.cursor = i
			ft.ensureVisible()
			return true
		}
	}

	// Not visible — expand its parent dirs, reveal it, re-flatten, search.
	n := ft.findNode(path)
	if n == nil {
		return false
	}
	expandTo(ft.root, path)
	if ft.hideReviewed && n.status == state.StatusReviewed {
		ft.revealed = path
	}
	ft.flatten()

	for i, entry := range ft.flat {
		if entry.node.path == path {
			ft.cursor = i
			ft.ensureVisible()
			return true
		}
	}

	return false
}

// expandTo expands every directory on the way to the file at path and
// reports whether that file is under node.
func expandTo(node *treeNode, path string) bool {
	for _, child := range node.children {
		if child.isDir {
			if expandTo(child, path) {
				child.expanded = true
				return true
			}
		} else if child.path == path {
			return true
		}
	}
	return false
}

// walk visits every node under the root in display order, whether or not
// it is visible. key is a stable identity across rebuilds: the path for a
// file, "dir:" plus the full directory path for a directory.
func (ft *fileTree) walk(fn func(n *treeNode, key string)) {
	var visit func(n *treeNode, prefix string)
	visit = func(n *treeNode, prefix string) {
		for _, child := range n.children {
			if child.isDir {
				dir := prefix + child.name + "/"
				fn(child, "dir:"+dir)
				visit(child, dir)
			} else {
				fn(child, child.path)
			}
		}
	}
	if ft.root != nil {
		visit(ft.root, "")
	}
}

// findNode returns the file node for path, visible or not.
func (ft *fileTree) findNode(path string) *treeNode {
	var found *treeNode
	ft.walk(func(n *treeNode, _ string) {
		if found == nil && !n.isDir && n.path == path {
			found = n
		}
	})
	return found
}

// files returns every file node in display order, including files in
// collapsed directories and files hidden by hideReviewed.
func (ft *fileTree) files() []*treeNode {
	var out []*treeNode
	ft.walk(func(n *treeNode, _ string) {
		if !n.isDir {
			out = append(out, n)
		}
	})
	return out
}

// treeView is the part of a fileTree the user shaped (cursor, scroll,
// collapsed dirs, filter) plus the Actions status: everything a rebuild
// from the file list would otherwise reset.
type treeView struct {
	cursorKey    string
	cursor       int
	offset       int
	collapsed    map[string]bool
	hideReviewed bool
	revealed     string
	actionStatus git.ActionStatus
}

// entryKey is the stable identity of a flat entry (see walk).
func entryKey(e flatEntry, keys map[*treeNode]string) string {
	switch {
	case e.node.isOverview:
		return "overview"
	case e.node.isActions:
		return "actions"
	}
	return keys[e.node]
}

func (ft *fileTree) saveView() treeView {
	v := treeView{
		cursor:       ft.cursor,
		offset:       ft.offset,
		collapsed:    map[string]bool{},
		hideReviewed: ft.hideReviewed,
		revealed:     ft.revealed,
		actionStatus: ft.actionStatus,
	}
	keys := map[*treeNode]string{}
	ft.walk(func(n *treeNode, key string) {
		keys[n] = key
		if n.isDir && !n.expanded {
			v.collapsed[key] = true
		}
	})
	if ft.cursor >= 0 && ft.cursor < len(ft.flat) {
		v.cursorKey = entryKey(ft.flat[ft.cursor], keys)
	}
	return v
}

// restoreView applies v to a freshly built tree. The cursor goes back to
// the same entry if it still exists, else to the same row index.
func (ft *fileTree) restoreView(v treeView) {
	ft.hideReviewed = v.hideReviewed
	ft.revealed = v.revealed
	ft.actionStatus = v.actionStatus
	keys := map[*treeNode]string{}
	ft.walk(func(n *treeNode, key string) {
		keys[n] = key
		if n.isDir && v.collapsed[key] {
			n.expanded = false
		}
	})
	ft.flatten()
	ft.cursor = max(min(v.cursor, len(ft.flat)-1), 0)
	for i, e := range ft.flat {
		if v.cursorKey != "" && entryKey(e, keys) == v.cursorKey {
			ft.cursor = i
			break
		}
	}
	ft.offset = v.offset
	ft.ensureVisible()
}

// maxContentWidth returns the widest line needed to display all entries
// without truncation. Counts: marker(1) + indent + icon(2) + name + gap(2) + stats.
func (ft *fileTree) maxContentWidth() int {
	maxW := 0
	for _, entry := range ft.flat {
		w := 1 // left marker/space
		if entry.node.isOverview {
			w += 2 + len(entry.node.name) // "◆ " + name
		} else if entry.node.isActions {
			w += 2 + len(entry.node.name) + 2 // "⚙ " + name + " ●"
		} else if entry.node.isDir {
			w += entry.depth*2 + 2 + len(entry.node.name) + 1 // indent + icon + name + "/"
		} else {
			// indent + icon(2) + name + "  " + "+N -N"
			stats := fmt.Sprintf("+%d -%d", entry.node.additions, entry.node.deletions)
			w += entry.depth*2 + 2 + len(entry.node.name) + 2 + len(stats)
		}
		if w > maxW {
			maxW = w
		}
	}
	return maxW
}
