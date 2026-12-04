package git

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// GetLocalRefHash resolves a remote-tracking ref (e.g. "origin/main") to its
// commit hash, returning an empty string if the ref doesn't exist locally.
func GetLocalRefHash(ref string) string {
	cmd := exec.Command("git", "rev-parse", "--verify", "--quiet", ref)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return ""
	}
	return strings.TrimSpace(stdout.String())
}

// FetchRefs ensures that the local git repository has the latest
// commits for the base and head branches of the pull request.
// If headRefOid is provided and matches the local origin/<head> ref,
// the fetch is skipped since the local repo is already up-to-date.
func FetchRefs(base, head, headRefOid string) error {
	// Check if the local head ref already matches the latest remote commit.
	// If so, we also verify the base ref exists locally and skip the fetch.
	if headRefOid != "" {
		localHead := GetLocalRefHash("origin/" + head)
		localBase := GetLocalRefHash("origin/" + base)
		if localHead == headRefOid && localBase != "" {
			return nil
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "git", "fetch", "origin", base, head)

	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("git fetch timed out after 60s\n  Check your network connection and git remote")
		}
		errMsg := stderr.String()
		if strings.Contains(strings.ToLower(errMsg), "authenticity of host") {
			return fmt.Errorf("SSH host key not trusted\n  Run: ssh-keyscan github.com >> ~/.ssh/known_hosts\n  Then retry prr")
		}
		return fmt.Errorf("git fetch failed: %v\n%s", err, errMsg)
	}
	return nil
}

// GetRawDiff runs a git diff between the base and head branch for a specific file.
func GetRawDiff(base, head, file string) (string, error) {
	return GetRawDiffWithContext(base, head, file, 3)
}

// GetRawDiffWithContext runs a git diff with configurable context lines.
func GetRawDiffWithContext(base, head, file string, contextLines int) (string, error) {
	diffRange := fmt.Sprintf("origin/%s...origin/%s", base, head)
	cmd := exec.Command("git", "diff", fmt.Sprintf("-U%d", contextLines), diffRange, "--", file)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git diff failed: %v\n%s", err, stderr.String())
	}

	return stdout.String(), nil
}

// GetAnchorDiff returns f's diff as GitHub shows it on the PR: the
// lines an inline review comment can go on. rawDiff is f's GetRawDiff
// output, returned as is unless f was renamed: GetRawDiff has no old
// path to pair a renamed file with, so every line looks added, while
// GitHub only has the edited hunks (none for a pure rename) and rejects
// comments elsewhere. A renamed file is diffed again over both paths
// with rename detection; an error when git does not pair them.
func GetAnchorDiff(base, head string, f PRFile, rawDiff string) (string, error) {
	if f.PreviousPath == "" || f.PreviousPath == f.Path {
		return rawDiff, nil
	}
	diffRange := fmt.Sprintf("origin/%s...origin/%s", base, head)
	cmd := exec.Command("git", "diff", "-M", "-U3", diffRange, "--", f.PreviousPath, f.Path)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git diff failed: %v\n%s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "\nrename from ") {
		return "", fmt.Errorf("git does not pair %s -> %s as a rename", f.PreviousPath, f.Path)
	}
	return stdout.String(), nil
}

// GetStyledDiff runs a git diff and pipes it to delta to get ANSI-styled output.
func GetStyledDiff(base, head, file string, theme DiffTheme) (string, error) {
	return GetStyledDiffWithContext(base, head, file, 3, theme)
}

// DiffTheme holds colors for the styled diff renderer.
// Populated from the active UI theme so delta output matches.
type DiffTheme struct {
	SyntaxTheme       string // delta --syntax-theme value
	ChromaSyntaxStyle string // chroma style name (e.g. "monokai", "dracula")
	AddedBg           string // e.g. "#122f1c"
	AddedEmphBg       string
	RemovedBg         string
	RemovedEmphBg     string
	AccentMauve       string // hunk header text
	AccentBlue        string // file header text
	AccentGreen       string // line number plus
	AccentRed         string // line number minus
	AccentPeach       string // hunk line number, commit style
	SurfaceColor      string // hunk header box, line number zero
	SubtleColor       string // file decoration, overlay
}

// DefaultDiffTheme returns the Catppuccin Mocha theme colors (legacy default).
func DefaultDiffTheme() DiffTheme {
	return DiffTheme{
		SyntaxTheme:       "Nord",
		ChromaSyntaxStyle: "catppuccin-mocha",
		AddedBg:           "#122f1c",
		AddedEmphBg:       "#1a4028",
		RemovedBg:         "#361420",
		RemovedEmphBg:     "#4d1a2a",
		AccentMauve:       "#CBA6F7",
		AccentBlue:        "#89B4FA",
		AccentGreen:       "#A6E3A1",
		AccentRed:         "#F38BA8",
		AccentPeach:       "#FAB387",
		SurfaceColor:      "#45475A",
		SubtleColor:       "#6C7086",
	}
}

// GetStyledDiffWithContext runs a styled git diff with configurable context lines.
// The theme parameter controls all colors used by the delta subprocess.
func GetStyledDiffWithContext(base, head, file string, contextLines int, theme DiffTheme) (string, error) {
	diffRange := fmt.Sprintf("origin/%s...origin/%s", base, head)

	// Prepare the git command
	gitCmd := exec.Command("git", "diff", fmt.Sprintf("-U%d", contextLines), diffRange, "--", file)

	t := theme

	// Prepare the delta command styled to match the active theme
	deltaCmd := exec.Command("delta",
		"--paging=never",
		"--dark",
		"--syntax-theme="+t.SyntaxTheme,

		// Added lines: green-tinted background
		"--plus-style", "syntax "+t.AddedBg,
		"--plus-emph-style", "syntax "+t.AddedEmphBg,
		"--plus-empty-line-marker-style", "syntax "+t.AddedBg,

		// Removed lines: red-tinted background
		"--minus-style", "syntax "+t.RemovedBg,
		"--minus-emph-style", "syntax "+t.RemovedEmphBg,
		"--minus-empty-line-marker-style", "syntax "+t.RemovedBg,

		// Hunk headers: mauve text, boxed in surface color
		"--hunk-header-style", "file line-number "+t.AccentMauve,
		"--hunk-header-decoration-style", t.SurfaceColor+" box",
		"--hunk-header-file-style", t.AccentBlue+" bold",
		"--hunk-header-line-number-style", t.AccentPeach,

		// Line numbers
		"--line-numbers",
		"--line-numbers-minus-style", t.AccentRed,
		"--line-numbers-plus-style", t.AccentGreen,
		"--line-numbers-zero-style", t.SubtleColor,
		"--line-numbers-left-format", "{nm:>3}│",
		"--line-numbers-right-format", "{np:>3}│ ",

		// File headers: blue accent with overline
		"--file-style", "bold "+t.AccentBlue,
		"--file-decoration-style", t.SubtleColor+" ol",
		"--file-modified-label", "modified:",
		"--file-added-label", "added:",
		"--file-removed-label", "removed:",

		// Context lines
		"--zero-style", "syntax",

		// Commit/meta styles
		"--commit-style", t.AccentPeach+" bold",
		"--commit-decoration-style", "none",

		// Whitespace: don't highlight trailing whitespace
		"--whitespace-error-style", "normal",

		// Inline hints: show which words changed within a line
		"--inline-hint-style", "syntax",
	)

	// Setup pipes
	gitStdout, err := gitCmd.StdoutPipe()
	if err != nil {
		return "", fmt.Errorf("error piping git diff stdout: %v", err)
	}

	deltaCmd.Stdin = gitStdout

	var deltaStdout, deltaStderr bytes.Buffer
	deltaCmd.Stdout = &deltaStdout
	deltaCmd.Stderr = &deltaStderr

	// Start git diff
	if err := gitCmd.Start(); err != nil {
		return "", fmt.Errorf("error starting git diff: %v", err)
	}

	// Start delta
	if err := deltaCmd.Start(); err != nil {
		return "", fmt.Errorf("error starting delta: %v\n%s", err, deltaStderr.String())
	}

	// Wait for commands to finish
	if err := gitCmd.Wait(); err != nil {
		return "", fmt.Errorf("git diff execution failed: %v", err)
	}

	if err := deltaCmd.Wait(); err != nil {
		return "", fmt.Errorf("delta execution failed: %v\n%s", err, deltaStderr.String())
	}

	return sanitizeANSI(deltaStdout.String()), nil
}

// sanitizeANSI strips terminal sequences that interfere with Bubble Tea's renderer:
// cursor movement, screen mode changes, and window title sequences.
// Preserves SGR (color/style) sequences which are \x1b[...m
var reProblematicANSI = regexp.MustCompile(
	`\x1b\[\d*[ABCDEFGHJKST]` + // cursor movement & clear
		`|\x1b\[\d*;\d*[Hf]` + // cursor positioning
		`|\x1b\[\?(?:25|47|1049)[hl]` + // show/hide cursor, alt screen
		`|\x1b\][^\x07]*\x07`, // OSC sequences (window title etc)
)

func sanitizeANSI(s string) string {
	return reProblematicANSI.ReplaceAllString(s, "")
}
