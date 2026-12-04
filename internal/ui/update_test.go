package ui

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/andreujuanc/prr/internal/version"
)

// runUpdateCheck runs the model's startup update check and feeds its
// result back, as Bubble Tea would.
func runUpdateCheck(t *testing.T, m Model, check func(context.Context) (string, error)) Model {
	t.Helper()
	m.updateCheck = check
	cmd := m.updateCheckCmd()
	if cmd == nil {
		t.Fatal("no update check command with a check set")
	}
	updated, _ := m.Update(cmd())
	return updated.(Model)
}

// TestUpdateNotice: a newer release shows in the header next to the
// running version with the command that installs it.
func TestUpdateNotice(t *testing.T) {
	defer func(v string) { version.Version = v }(version.Version)
	version.Version = "v1.16.0"
	m := runUpdateCheck(t, newTestModel(t), func(context.Context) (string, error) { return "v1.17.0", nil })
	header := ansi.Strip(m.viewHeader())
	if !strings.Contains(header, "v1.16.0 → v1.17.0 available: prr update") {
		t.Errorf("header does not offer the update:\n%s", header)
	}
}

// TestNoUpdateNotice: nothing newer, or a failed check (offline), shows
// nothing.
func TestNoUpdateNotice(t *testing.T) {
	for _, check := range []func(context.Context) (string, error){
		func(context.Context) (string, error) { return "", nil },
		func(context.Context) (string, error) { return "", errors.New("offline") },
	} {
		m := runUpdateCheck(t, newTestModel(t), check)
		if header := ansi.Strip(m.viewHeader()); strings.Contains(header, "available") {
			t.Errorf("header offers an update:\n%s", header)
		}
	}
}

// TestNoUpdateCheckInDevBuild: a dev build (as in tests) never checks.
func TestNoUpdateCheckInDevBuild(t *testing.T) {
	m := newTestModel(t)
	if m.updateCheck != nil || m.updateCheckCmd() != nil {
		t.Error("a dev build checks for updates")
	}
}
