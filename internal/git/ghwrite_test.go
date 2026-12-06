package git

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeHungGH stands in for a gh that never answers. It sleeps in a
// child, which keeps gh's output pipes open after gh itself is killed.
const fakeHungGH = `#!/bin/sh
sleep 30
`

// A GitHub write whose gh hangs must fail with a timeout error, not
// block forever: the TUI holds its comment box and posting lock until
// the write returns.
func TestGHWrites_TimeOut(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(fakeHungGH), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	old := ghWriteTimeout
	ghWriteTimeout = 50 * time.Millisecond
	t.Cleanup(func() { ghWriteTimeout = old })

	writes := map[string]func() error{
		"CreateReviewComment": func() error {
			_, err := CreateReviewComment("1", "sha", "a.go", "body", 3, "RIGHT")
			return err
		},
		"SubmitReviewWithFindings": func() error {
			return SubmitReviewWithFindings("1", "sha", "body", nil)
		},
		"PostPRComment": func() error { return PostPRComment("1", "body") },
		"SubmitReview":  func() error { return SubmitReview("1", "COMMENT", "body") },
	}
	for name, write := range writes {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			err := write()
			if elapsed := time.Since(start); elapsed > 10*time.Second {
				t.Fatalf("returned after %s; the timeout is %s", elapsed, ghWriteTimeout)
			}
			if err == nil || !strings.Contains(err.Error(), "timed out after 50ms") {
				t.Errorf("err = %v, want a timeout error", err)
			}
		})
	}
}
