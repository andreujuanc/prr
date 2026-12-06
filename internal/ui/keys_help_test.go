package ui

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	bkey "charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"

	"github.com/andreujuanc/prr/internal/git"
	"github.com/andreujuanc/prr/internal/pipe"
	"github.com/andreujuanc/prr/internal/state"
)

// ── #14 / #23 help and footer match the keys that work ─────────────────
//
// The help and the footer are written by hand next to Update's key
// switch, so they drift from it: keys left out of help, footer keys
// that are disabled or typed as text where they are shown. These tests
// probe Update with every key in each context and compare.

// keysModel is newTestModel able to start AI runs (an AI client and a
// program), so `a` and Enter in the chat act as for the user.
func keysModel(t *testing.T) Model {
	t.Helper()
	m := newTestModel(t)
	prev := program
	program = tea.NewProgram(nil)
	t.Cleanup(func() { program = prev })
	m.aiClient = &mockClient{}
	return m
}

// longDiff is twoHunkDiff followed by enough lines to page through.
func longDiff() string {
	var b strings.Builder
	b.WriteString(twoHunkDiff)
	for i := 13; i < 120; i++ {
		fmt.Fprintf(&b, "\n%3d│%3d│ line %d", i, i, i)
	}
	return b.String()
}

func longText() string {
	var b strings.Builder
	for i := range 120 {
		fmt.Fprintf(&b, "row %d\n", i)
	}
	return b.String()
}

type keyContext struct {
	name  string
	build func(t *testing.T) Model
	// text: a text input has the keys; printable keys and the
	// textarea's own editing keys are typing there, not bindings.
	text bool
}

func keyContexts() []keyContext {
	diff := func(t *testing.T) Model {
		m := keysModel(t)
		m.reviewFindings = []state.ReviewFinding{
			{File: "README.md", Line: 1, Title: "readme"},
			{File: "internal/ui/model.go", Line: 11, Title: "b"},
		}
		showFile(&m, "internal/ui/model.go", longDiff())
		m.focusedPane = PaneDiff
		m.diffViewport.SetYOffset(20) // room to scroll both ways
		m.diffCursor = 2              // a file line
		return m
	}
	panel := func(t *testing.T, tab int) Model {
		m := keysModel(t)
		m.reviewState.Review = &state.AIReview{Summary: "done"}
		m.aiPanelTab = tab
		m.focusedPane = PaneChat
		m.syncFocus()
		m.syncLayout()
		return m
	}
	return []keyContext{
		{name: "file list", build: func(t *testing.T) Model {
			m := keysModel(t)
			cursorTo(t, &m, "internal/ui/style.go")
			return m
		}},
		{name: "diff", build: diff},
		{name: "diff, actions view", build: func(t *testing.T) Model {
			m := keysModel(t)
			m.actionsRuns = []git.WorkflowRun{
				{ID: 1, Name: "ci", Status: "completed", Conclusion: "success"},
				{ID: 2, Name: "lint", Status: "completed", Conclusion: "failure"},
				{ID: 3, Name: "test", Status: "completed", Conclusion: "success"},
			}
			m.actionsCursor = 1
			m.viewMode = viewModeActions
			m.setDiffContent(m.renderActionsView())
			m.focusedPane = PaneDiff
			return m
		}},
		{name: "review tab", build: func(t *testing.T) Model {
			m := panel(t, tabReview)
			m.reviewFindings = []state.ReviewFinding{
				{Severity: "high", Category: "bug", File: "README.md", Line: 1, Title: "a"},
				{Severity: "high", Category: "bug", File: "cmd/main.go", Line: 1, Title: "b"},
				{Severity: "high", Category: "bug", File: "internal/ui/model.go", Line: 1, Title: "c"},
			}
			m.reviewState.Review.Structured = &state.ReviewOutput{Findings: m.reviewFindings}
			m.pipeTargets = []pipe.Target{{Name: "notes", Command: "cat"}}
			m.reviewCursor = 1
			m.rerenderReviewWithCursor()
			return m
		}},
		{name: "tasks tab", build: func(t *testing.T) Model {
			m := panel(t, tabTasks)
			for i := range 3 {
				task := &Task{ID: i, Title: fmt.Sprintf("Fix: %d", i)}
				task.setStatus(TaskCompleted, "")
				m.tasks = append(m.tasks, task)
			}
			m.taskCursor = 1
			return m
		}},
		{name: "tasks tab, task running", build: func(t *testing.T) Model {
			m := panel(t, tabTasks)
			for i := range 3 {
				task := &Task{ID: i, Title: fmt.Sprintf("Fix: %d", i)}
				task.setStatus(TaskRunning, "") // no StartedAt: no ticking clock
				m.tasks = append(m.tasks, task)
			}
			m.taskCursor = 1
			return m
		}},
		{name: "chat tab", text: true, build: func(t *testing.T) Model {
			m := panel(t, tabChat)
			m.reviewState.GlobalChat = []state.Message{{Role: "user", Content: "hi"}}
			m.chatViewport.SetContent(longText())
			return m
		}},
		{name: "comment box", text: true, build: func(t *testing.T) Model {
			m := diff(t)
			m = key(m, 'c')
			if !m.commenting {
				t.Fatal("c did not open the comment box")
			}
			return m
		}},
	}
}

// probeKeys is every key a user can press that Update might bind:
// printable ASCII, the named keys, F1-F12 and Ctrl+letter.
func probeKeys() []tea.KeyPressMsg {
	var keys []tea.KeyPressMsg
	for r := rune('!'); r <= '~'; r++ {
		keys = append(keys, runeKey(r))
	}
	keys = append(keys, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	for _, code := range []rune{
		tea.KeyEnter, tea.KeyEsc, tea.KeyTab, tea.KeyBackspace, tea.KeyDelete,
		tea.KeyUp, tea.KeyDown, tea.KeyLeft, tea.KeyRight,
		tea.KeyHome, tea.KeyEnd, tea.KeyPgUp, tea.KeyPgDown, tea.KeyInsert,
		tea.KeyF1, tea.KeyF2, tea.KeyF3, tea.KeyF4, tea.KeyF5, tea.KeyF6,
		tea.KeyF7, tea.KeyF8, tea.KeyF9, tea.KeyF10, tea.KeyF11, tea.KeyF12,
	} {
		keys = append(keys, tea.KeyPressMsg{Code: code})
	}
	keys = append(keys, tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	for r := rune('a'); r <= 'z'; r++ {
		keys = append(keys, tea.KeyPressMsg{Code: r, Mod: tea.ModCtrl})
	}
	return keys
}

// textareaKeys are the keys the bubbles textarea edits with.
func textareaKeys() map[string]bool {
	keys := map[string]bool{}
	km := reflect.ValueOf(textarea.DefaultKeyMap())
	for i := range km.NumField() {
		if b, ok := km.Field(i).Interface().(bkey.Binding); ok {
			for _, k := range b.Keys() {
				keys[k] = true
			}
		}
	}
	return keys
}

// acts reports whether Update does something with k in m: changes the
// screen or the mouse mode, or starts a command.
func acts(m Model, k tea.KeyPressMsg) bool {
	before := m.render()
	updated, cmd := m.Update(k)
	nm := updated.(Model)
	return cmd != nil || nm.render() != before || nm.View().MouseMode != m.View().MouseMode
}

func helpKeys(m Model) map[string]bool {
	keys := map[string]bool{}
	for _, s := range m.helpSections() {
		for _, b := range s.bindings {
			for _, k := range b.keys {
				keys[k] = true
			}
		}
	}
	return keys
}

// Every key Update acts on in a context must be in that context's help.
// Fails when a binding is added (or found) without a help row.
func TestHelp_ListsEveryHandledKey(t *testing.T) {
	editing := textareaKeys()
	for _, ctx := range keyContexts() {
		t.Run(ctx.name, func(t *testing.T) {
			help := helpKeys(ctx.build(t))
			var missing []string
			for _, k := range probeKeys() {
				ks := k.String()
				if ctx.text && (k.Text != "" || editing[ks]) {
					continue
				}
				if acts(ctx.build(t), k) && !help[ks] {
					missing = append(missing, ks)
				}
			}
			if len(missing) > 0 {
				t.Errorf("keys handled here but missing from help: %q", missing)
			}
		})
	}
}

// Every footer entry must be a key that acts where it is shown, and be
// in that context's help.
func TestFooter_OnlyKeysThatWork(t *testing.T) {
	ctxs := keyContexts()
	ctxs = append(ctxs,
		keyContext{name: "review running", build: func(t *testing.T) Model {
			m := keysModel(t)
			m.reviewRunning = true
			m.reviewCancelFn = func() {}
			return m
		}},
		keyContext{name: "chat tab, prompt waiting", build: func(t *testing.T) Model {
			m := chatTabModel(t, false)
			m.taskPrompts = []taskPrompt{{question: &questionModal{taskID: 1}}}
			return m
		}},
		keyContext{name: "chat tab, message typed", build: func(t *testing.T) Model {
			m := chatSendModel(t)
			m.chatInput.SetValue("why?")
			return m
		}},
	)
	for _, ctx := range ctxs {
		t.Run(ctx.name, func(t *testing.T) {
			m := ctx.build(t)
			help := helpKeys(m)
			for _, b := range m.footerBindings() {
				for _, ks := range b.keys {
					if !help[ks] {
						t.Errorf("footer %q: %q is not in help here", b.key, ks)
					}
					k := namedKey(ks)
					if ks == "space" {
						k = tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}
					} else if ks == "f1" {
						k = tea.KeyPressMsg{Code: tea.KeyF1}
					}
					if !acts(ctx.build(t), k) {
						t.Errorf("footer shows %q (%s) but the key does nothing here", b.key, b.desc)
					}
				}
			}
		})
	}
}

func footerKeys(m Model) []string {
	var keys []string
	for _, b := range m.footerBindings() {
		keys = append(keys, b.key)
	}
	return keys
}

// The review's examples: on the Chat tab `a` and `q` are disabled and
// `?` is typed, so the footer must not offer them; F1 is the help key
// there. In the comment box only its own keys work.
func TestFooter_NoDeadKeys(t *testing.T) {
	m := chatTabModel(t, true)
	got := footerKeys(m)
	for _, dead := range []string{"a", "?", "q"} {
		if slices.Contains(got, dead) {
			t.Errorf("Chat tab footer %q offers %q, which doesn't work there", got, dead)
		}
	}
	if !slices.Contains(got, "F1") {
		t.Errorf("Chat tab footer %q has no help key", got)
	}

	m.aiPanelTab = tabTasks
	if got := footerKeys(m); slices.Contains(got, "a") || slices.Contains(got, "q") {
		t.Errorf("Tasks tab footer %q offers a key disabled in the AI panel", got)
	}

	c := keyContexts()[1].build(t) // diff, on a file line
	c = key(c, 'c')
	if got := footerKeys(c); !slices.Equal(got, []string{"Ctrl+S", "Esc", "F1"}) {
		t.Errorf("comment box footer = %q, want only its own keys", got)
	}

	d := keyContexts()[1].build(t)
	d.diffViewport.GotoTop()
	d.diffCursor = 0 // the file header row: nothing to comment on
	if got := footerKeys(d); slices.Contains(got, "c") {
		t.Errorf("footer %q offers c on a row c can't comment on", got)
	}
}

// Help on the Tasks tab used to show the Chat tab's section.
func TestHelp_SectionsMatchTab(t *testing.T) {
	m := chatTabModel(t, true)
	titles := func() []string {
		var out []string
		for _, s := range m.helpSections() {
			out = append(out, s.title)
		}
		return out
	}
	m.aiPanelTab = tabTasks
	if got := titles(); !slices.Contains(got, "TASKS TAB") || slices.Contains(got, "CHAT TAB") {
		t.Errorf("Tasks tab help sections = %q", got)
	}
	m.aiPanelTab = tabChat
	if got := titles(); !slices.Contains(got, "CHAT TAB") || slices.Contains(got, "TASKS TAB") {
		t.Errorf("Chat tab help sections = %q", got)
	}
	if helpKeys(m)["?"] || helpKeys(m)["q"] {
		t.Error("Chat tab help lists ? or q, which are typed there")
	}
}

// F1 opens help from anywhere, even while typing a chat message or a
// comment (where ? is text); ? keeps working outside text inputs.
func TestHelp_F1Everywhere(t *testing.T) {
	f1 := tea.KeyPressMsg{Code: tea.KeyF1}

	m := chatTabModel(t, false)
	m.chatInput.SetValue("draft")
	m = updateMsg(m, f1)
	if !m.showHelp || m.chatInput.Value() != "draft" {
		t.Errorf("F1 in the chat: help=%v input=%q", m.showHelp, m.chatInput.Value())
	}
	m = updateMsg(m, f1)
	if m.showHelp {
		t.Error("F1 again should close help")
	}

	c := keyContexts()[1].build(t)
	c = key(c, 'c')
	c = updateMsg(c, f1)
	if !c.showHelp || c.commentInput.Value() != "" {
		t.Errorf("F1 in the comment box: help=%v input=%q", c.showHelp, c.commentInput.Value())
	}
	if titles := c.helpSections(); len(titles) != 1 || titles[0].title != "COMMENT" {
		t.Errorf("help in the comment box should list only its keys, got %d sections", len(titles))
	}

	f := newTestModel(t)
	if f = key(f, '?'); !f.showHelp {
		t.Error("? should still open help in the file list")
	}
}
