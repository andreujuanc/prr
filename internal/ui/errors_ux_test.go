package ui

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/andreujuanc/prr/internal/pipe"
	"github.com/andreujuanc/prr/internal/state"
)

// ── #22 errors are easy to miss ─────────────────────────────────────────

// An error flash used to look like a success (green) and vanish on the
// next key: a failed post read as done. It must be drawn in the error
// color, outlive key presses, and go on Esc (doing nothing else) or
// its own timeout.
func TestErrorFlash_RedPersistentEscDismisses(t *testing.T) {
	m := newTestModel(t)
	m.refreshing = true
	m.refreshOldOid = m.pr.HeadRefOid
	m = updateMsg(m, PRFetchedMsg{Err: errors.New("offline")})

	const text = "Refresh failed: offline"
	if !strings.Contains(m.render(), styleAccentRed.Render(text)) {
		t.Fatal("error flash is not drawn in the error color")
	}
	if strings.Contains(m.render(), styleAccentGreen.Render(text)) {
		t.Error("error flash drawn in the success color")
	}

	m = key(m, 'j')
	if m.flashErr != text {
		t.Fatalf("a key press cleared the error flash (flashErr = %q)", m.flashErr)
	}

	// A running review: Esc that dismisses the flash must not stop it
	cancelled := false
	m.reviewRunning = true
	m.reviewCancelFn = func() { cancelled = true }
	m = skey(m, "esc")
	if m.flashErr != "" || cancelled {
		t.Errorf("Esc: flashErr = %q, review cancelled = %v; want dismissed only", m.flashErr, cancelled)
	}

	// Its timeout clears it
	_ = m.setErrorFlash(text)
	m = updateMsg(m, flashErrDismissMsg{seq: m.flashErrSeq})
	if m.flashErr != "" {
		t.Error("the error flash's timeout did not clear it")
	}
}

// The timer of an earlier error flash must not cut a later one short.
func TestErrorFlash_OldTimerKeepsNewer(t *testing.T) {
	m := newTestModel(t)
	_ = m.setErrorFlash("first")
	first := m.flashErrSeq
	_ = m.setErrorFlash("second")
	m = updateMsg(m, flashErrDismissMsg{seq: first})
	if m.flashErr != "second" {
		t.Errorf("first flash's timer cleared the second: flashErr = %q", m.flashErr)
	}
}

// Info flashes and refusals keep the normal style and clear on a key.
func TestFlash_InfoStaysNormal(t *testing.T) {
	m := newTestModel(t)
	m.refreshing = true
	m = key(m, 'a') // refused while refreshing
	if m.flashMsg != refreshBusyMsg || m.flashErr != "" {
		t.Fatalf("refusal: flashMsg %q flashErr %q, want a normal flash", m.flashMsg, m.flashErr)
	}
	if !strings.Contains(m.render(), styleAccentGreen.Render(refreshBusyMsg)) {
		t.Error("info flash not in the normal style")
	}
	m.refreshing = false
	m = key(m, 'j')
	if m.flashMsg != "" {
		t.Error("an info flash should still clear on the next key")
	}
}

// Failed GitHub writes, a failed pipe: error flashes.
func TestErrorFlash_FailedWritesAreErrors(t *testing.T) {
	f := state.ReviewFinding{File: "a.go", Line: 1, Title: "x"}
	boom := errors.New("boom")
	for name, msg := range map[string]any{
		"line comment": FindingPublishedMsg{Finding: f, Err: boom},
		"batch review": FindingsBatchPublishedMsg{Err: boom},
		"PR comment":   PRCommentPostedMsg{Finding: f, Err: boom},
		"pipe":         PipeResultMsg{Finding: f, Target: pipe.Target{Name: "p"}, Err: boom},
	} {
		m := newTestModel(t)
		m = updateMsg(m, msg)
		if !strings.Contains(m.flashErr, "boom") || m.flashMsg != "" {
			t.Errorf("%s failed: flashErr %q flashMsg %q, want an error flash", name, m.flashErr, m.flashMsg)
		}
	}
}

func longError(n int) string {
	var b strings.Builder
	b.WriteString("gh: request failed")
	for i := range n {
		fmt.Fprintf(&b, "\nline %02d of output", i)
	}
	return b.String()
}

// The error modal said "scrollable" but any key closed it. Scroll keys
// now scroll; only Esc / Enter / q dismiss; a long error fits the
// screen instead of running off it.
func TestErrorModal_ScrollsAndFits(t *testing.T) {
	m := newTestModel(t)
	m.height = 20
	m.errorMsg = longError(60)

	out := m.render()
	if rows := strings.Count(out, "\n") + 1; rows > m.height {
		t.Fatalf("error modal is %d rows on a %d-row screen", rows, m.height)
	}
	if !strings.Contains(out, "line 00") || strings.Contains(out, "line 59") {
		t.Fatal("error modal should start at the top")
	}

	for _, k := range []tea.KeyPressMsg{runeKey('j'), namedKey("down"), {Code: tea.KeyPgDown}} {
		m = updateMsg(m, k)
		if m.errorMsg == "" {
			t.Fatalf("%s dismissed the error modal", k)
		}
	}
	if m.errorScroll == 0 || strings.Contains(m.render(), "line 00") {
		t.Errorf("scroll keys did not scroll (errorScroll %d)", m.errorScroll)
	}
	for range 100 {
		m = updateMsg(m, tea.KeyPressMsg{Code: tea.KeyPgDown})
	}
	if !strings.Contains(m.render(), "line 59") {
		t.Error("scrolling down never reaches the end of the error")
	}
	m = skey(m, "k")
	if m.errorMsg == "" {
		t.Fatal("k dismissed the error modal")
	}

	for _, k := range []string{"esc", "enter", "q"} {
		e := m
		e = skey(e, k)
		if e.errorMsg != "" {
			t.Errorf("%s should dismiss the error modal", k)
		}
	}
}

// centerOverlay never clipped: a box taller than the screen ran off it.
func TestCenterOverlay_ClipsToScreen(t *testing.T) {
	out := centerOverlay(strings.Repeat("x\n", 50)+"x", 60, 15)
	lines := strings.Split(out, "\n")
	if len(lines) > 15 {
		t.Fatalf("overlay is %d rows on a 15-row screen", len(lines))
	}
	if last := ansi.Strip(lines[len(lines)-1]); !strings.Contains(last, "╰") {
		t.Errorf("clipped box lost its bottom border: %q", last)
	}
}

// Long help on a short terminal scrolls instead of overflowing.
func TestHelpModal_ScrollsOnShortScreen(t *testing.T) {
	m := newTestModel(t)
	m.height = 16
	m = key(m, '?')
	out := m.render()
	if rows := strings.Count(out, "\n") + 1; rows > m.height {
		t.Fatalf("help is %d rows on a %d-row screen", rows, m.height)
	}
	if !strings.Contains(out, "GLOBAL") {
		t.Fatal("help should start at the top")
	}
	for range 100 {
		m = key(m, 'j')
	}
	if !m.showHelp || m.helpScroll == 0 {
		t.Fatalf("j should scroll help (open=%v scroll=%d)", m.showHelp, m.helpScroll)
	}
	out = m.render()
	if strings.Contains(out, "GLOBAL") || !strings.Contains(out, "Quit (asks while work runs)") {
		t.Error("scrolled to the end, help should show its last rows")
	}
}
