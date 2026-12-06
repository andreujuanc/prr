package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"
)

// ghWriteTimeout bounds a gh command that writes to GitHub (comments,
// reviews), so a hung gh can't leave the TUI posting forever. A var so
// tests can shorten it.
var ghWriteTimeout = 30 * time.Second

// runGHWrite runs gh with args, feeding it stdin when non-nil, and
// returns its stdout. The error holds gh's stderr, or says the command
// timed out after ghWriteTimeout.
func runGHWrite(stdin []byte, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), ghWriteTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "gh", args...)
	// Don't wait on output pipes a killed gh's children still hold.
	cmd.WaitDelay = time.Second
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("gh %s timed out after %s", args[0], ghWriteTimeout)
		}
		return nil, fmt.Errorf("%v\n%s", err, stderr.String())
	}
	return stdout.Bytes(), nil
}
