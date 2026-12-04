package ui

import (
	"context"
	"log"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/andreujuanc/prr/internal/update"
	"github.com/andreujuanc/prr/internal/version"
)

// updateCheckTimeout bounds the startup check for a newer release; it
// runs in the background, so it never delays the TUI.
const updateCheckTimeout = 10 * time.Second

// updateCheckMsg carries the background check's result: a newer release's
// tag, or "" (none, or the check failed).
type updateCheckMsg struct{ version string }

// newUpdateCheck returns the TUI's check for a newer release, or nil when
// prr does not check (update.CheckEnabled).
func newUpdateCheck() func(context.Context) (string, error) {
	if !update.CheckEnabled() {
		return nil
	}
	return update.New().Available
}

// updateCheckCmd asks, once at startup, whether a newer release exists.
// Failures (offline, GitHub down) are only logged.
func (m Model) updateCheckCmd() tea.Cmd {
	check := m.updateCheck
	if check == nil {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), updateCheckTimeout)
		defer cancel()
		v, err := check(ctx)
		if err != nil {
			log.Printf("update check: %v", err)
			return updateCheckMsg{}
		}
		return updateCheckMsg{version: v}
	}
}

// updateNotice is the header's note of a newer release:
// "v1.16.0 → v1.17.0 available: prr update".
func (m Model) updateNotice() string {
	if m.updateAvailable == "" {
		return ""
	}
	return styleTextMuted.Render(version.Current()+" → ") +
		styleAccentYellow.Render(m.updateAvailable) +
		styleTextMuted.Render(" available: prr update")
}
