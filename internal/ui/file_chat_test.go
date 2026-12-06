package ui

import (
	"strings"
	"testing"

	"github.com/andreujuanc/prr/internal/ai"
)

// A file chat is for questions about the file: typed questions get
// answers (ChatPrompt + ChatFilePrompt), and only `a` asks for a review
// (ReviewFilePrompt). Every turn gives the AI the PR context exactly
// once. The diff (or, for a large diff, the hint to fetch it) goes to
// the AI only once the user asked for a review, and then exactly once;
// questions fetch it with tools when they need it.

const fileChatFile = "cmd/main.go"

// fileChatModel has fileChatFile open and records the AI calls.
func fileChatModel(t *testing.T) (Model, *recordingClient) {
	t.Helper()
	m := chatSendModel(t)
	client := &recordingClient{}
	m.aiClient = client
	m = openFile(t, m, fileChatFile)
	m.focusedPane = PaneDiff
	return m, client
}

// fileChatTurn runs one turn in the open file's chat — "a" presses `a`,
// anything else is typed and sent — lets the AI call run, and saves a
// reply.
func fileChatTurn(t *testing.T, m Model, step string) Model {
	t.Helper()
	if step == "a" {
		m.focusedPane = PaneDiff
		u, c := m.Update(runeKey('a'))
		m = u.(Model)
		run := m.chatRuns[fileChatFile]
		if run == nil {
			t.Fatal("a on the file started no run")
		}
		runAICall(c)
		return finish(m, fileChatFile, run.reqID, "clean")
	}
	m.focusedPane = PaneChat
	m.aiPanelTab = tabChat
	m.chatInput.SetValue(step)
	u, c := m.Update(namedKey("enter"))
	m = u.(Model)
	run := m.chatRuns[fileChatFile]
	if run == nil {
		t.Fatalf("sending %q started no run", step)
	}
	runAICall(c)
	return finish(m, fileChatFile, run.reqID, "an answer")
}

// A plain question used to get the reviewer persona, which answers in
// findings or `clean`.
func TestFileChat_TypedQuestionUsesChatPrompt(t *testing.T) {
	m, client := fileChatModel(t)
	fileChatTurn(t, m, "what is this change about?")
	sys := client.lastSystem()
	if strings.Contains(sys, ai.ReviewFilePrompt) {
		t.Error("a typed question was sent with the review prompt")
	}
	if !strings.Contains(sys, ai.ChatPrompt) || !strings.Contains(sys, ai.ChatFilePrompt) {
		t.Errorf("a typed question should use the file chat prompt, got:\n%s", sys)
	}
}

// `a` keeps the review prompt; a question after it goes back to the
// chat prompt.
func TestFileChat_ReviewUsesReviewPromptQuestionAfterDoesNot(t *testing.T) {
	m, client := fileChatModel(t)
	m = fileChatTurn(t, m, "a")
	if !strings.Contains(client.lastSystem(), ai.ReviewFilePrompt) {
		t.Errorf("`a` should use ReviewFilePrompt, got:\n%s", client.lastSystem())
	}
	fileChatTurn(t, m, "why?")
	sys := client.lastSystem()
	if strings.Contains(sys, ai.ReviewFilePrompt) || !strings.Contains(sys, ai.ChatFilePrompt) {
		t.Errorf("a question after `a` should use the file chat prompt, got:\n%s", sys)
	}
}

const (
	fileChatBrief      = "brief-marker: CI is red on lint"
	fileChatDiffMarker = "+func uniqueDiffMarker() {}"
	fileChatHint       = "The diff is large"
)

var (
	fileChatSmallDiff = "+package main\n" + fileChatDiffMarker
	fileChatLargeDiff = fileChatDiffMarker + "\n" + strings.Repeat("+x\n", 4001)
)

// fileChatContextModel is fileChatModel with diff as the file's diff
// and a cached PR brief.
func fileChatContextModel(t *testing.T, diff string) (Model, *recordingClient) {
	t.Helper()
	m, client := fileChatModel(t)
	m.rawDiffs[fileChatFile] = diff
	m.reviewState.SetPRBrief("## PR Brief\n\n"+fileChatBrief+"\n", "hash")
	return m, client
}

// checkPRContextOnce fails unless the AI call sent the PR context
// (metadata, description, cached brief) exactly once.
func checkPRContextOnce(t *testing.T, sent string, turn int, step string) {
	t.Helper()
	once := map[string]string{
		"PR context heading": "## PR Context",
		"PR number/title":    "PR #999: Test PR",
		"PR description":     "Test description",
		"base → head":        "Base: origin/main → Head: origin/feature/test",
		"PR brief":           fileChatBrief,
	}
	for what, s := range once {
		if n := strings.Count(sent, s); n != 1 {
			t.Errorf("turn %d (%q): %s sent %d times, want once", turn, step, what, n)
		}
	}
	if strings.Contains(sent, "I've reviewed") {
		t.Errorf("turn %d (%q): the context turn claims a review was done", turn, step)
	}
}

// Questions typed in a file chat must not send the file's diff: it
// costs tokens on every turn whether the question needs it or not,
// and the AI can fetch it with its tools. The AI still learns which
// file the questions are about, and the PR context, once.
func TestFileChat_TypedQuestionsNeverSendDiff(t *testing.T) {
	for _, tt := range []struct{ name, diff string }{
		{"small diff", fileChatSmallDiff},
		{"large diff", fileChatLargeDiff},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, client := fileChatContextModel(t, tt.diff)
			steps := []string{"what does this do?", "and this?", "why?"}
			for i, step := range steps {
				m = fileChatTurn(t, m, step)
				sent := client.last()
				checkPRContextOnce(t, sent, i+1, step)
				if strings.Contains(sent, fileChatDiffMarker) || strings.Contains(sent, "```diff") {
					t.Errorf("turn %d (%q): a typed question sent the diff", i+1, step)
				}
				if strings.Contains(sent, fileChatHint) {
					t.Errorf("turn %d (%q): a typed question sent the large-diff hint", i+1, step)
				}
				if !strings.Contains(sent, "`"+fileChatFile+"`") {
					t.Errorf("turn %d (%q): the AI is not told which file the questions are about", i+1, step)
				}
			}
		})
	}
}

// A review request (`a`) must give the AI the diff, or for a large diff
// the hint to fetch it, whether it opens the chat or follows typed
// questions (whose context has no diff), and later turns re-send the
// history: from the first `a` on, every AI call carries it exactly
// once, along with the PR context. Before it, none does.
func TestFileChat_ReviewSendsDiffOnce(t *testing.T) {
	tests := []struct {
		name  string
		diff  string
		steps []string
		// hint: the diff is too large to inline, so `a` sends the hint
		// to fetch it instead.
		hint bool
	}{
		{"a first", fileChatSmallDiff, []string{"a", "why?", "and this?"}, false},
		{"a after typed", fileChatSmallDiff, []string{"what does this do?", "a", "why?"}, false},
		{"a twice", fileChatSmallDiff, []string{"what does this do?", "a", "why?", "a"}, false},
		{"large diff, a first", fileChatLargeDiff, []string{"a", "why?"}, true},
		{"large diff, a after typed", fileChatLargeDiff, []string{"what does this do?", "a", "why?"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, client := fileChatContextModel(t, tt.diff)
			reviewed := false
			for i, step := range tt.steps {
				m = fileChatTurn(t, m, step)
				reviewed = reviewed || step == "a"
				sent := client.last()
				checkPRContextOnce(t, sent, i+1, step)

				want := 0
				if reviewed {
					want = 1
				}
				diffs, hints := strings.Count(sent, fileChatDiffMarker), strings.Count(sent, fileChatHint)
				if tt.hint {
					if hints != want {
						t.Errorf("turn %d (%q): large-diff hint sent %d times, want %d", i+1, step, hints, want)
					}
					if diffs != 0 {
						t.Errorf("turn %d (%q): the large diff was inlined", i+1, step)
					}
				} else if diffs != want {
					t.Errorf("turn %d (%q): diff sent %d times, want %d", i+1, step, diffs, want)
				}
			}
		})
	}
}
