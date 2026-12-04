package ai

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/andreujuanc/prr/internal/config"
)

func init() {
	// Register the keyless-availability detector so config.ConfiguredProviders
	// surfaces "copilot-cli" automatically when the CLI is on PATH.
	config.KeylessProviderAvailable["copilot-cli"] = DetectCopilotCLI
}

// ── Detection ───────────────────────────────────────────────────────────

// copilotCLIBinaryName is the GitHub Copilot CLI executable
// (`npm i -g @github/copilot`).
const copilotCLIBinaryName = "copilot"

// copilotCLIEfforts is the set of levels `copilot --reasoning-effort`
// accepts (from `copilot --help`, v1.0.121). Which of them a given model
// supports is up to the model; an unsupported level fails the CLI call.
var copilotCLIEfforts = map[string]bool{
	"none": true, "minimal": true, "low": true, "medium": true, "high": true, "xhigh": true, "max": true,
}

// ValidCopilotCLIEffort reports whether s is an accepted --reasoning-effort level.
func ValidCopilotCLIEffort(s string) bool { return copilotCLIEfforts[s] }

// CopilotCLIMinAICredits is the smallest --max-ai-credits the CLI accepts
// ("Use at least 30 AI credits"); lower values make every call fail.
const CopilotCLIMinAICredits = 30

var (
	copilotCLIDetectOnce sync.Once
	copilotCLIBinaryPath string
)

// DetectCopilotCLI returns true if the `copilot` CLI is on PATH.
// The result is cached for the process lifetime.
func DetectCopilotCLI() bool {
	copilotCLIDetectOnce.Do(func() {
		if path, err := exec.LookPath(copilotCLIBinaryName); err == nil {
			copilotCLIBinaryPath = path
		}
	})
	return copilotCLIBinaryPath != ""
}

// ── Tool restrictions ───────────────────────────────────────────────────
//
// Every tool definition the model can see is resent (and billed) on
// every model call, so the visible set is kept to the read-only minimum
// a reviewer needs — the copilot-cli equivalent of claude-code's curated
// Read/Grep/Glob + read-only git set. Everything else (file writes,
// web fetch, sub-agents, skills, todo lists, MCP tools) is simply not
// offered. "rg" is listed next to "grep" because the CLI names its
// search tool either way depending on build.

var copilotCLIAvailableTools = []string{"view", "grep", "rg", "glob", "bash"}

// copilotCLIAllowedShell approves read-only git subcommands without a
// prompt. In -p mode a request no rule approves is denied, so anything
// not listed here (and not recognised by the CLI as read-only) fails.
// Shell rules match the first subcommand only: "shell(git log)" covers
// "git log --oneline -5".
var copilotCLIAllowedShell = []string{
	"shell(git log)",
	"shell(git show)",
	"shell(git diff)",
	"shell(git blame)",
	"shell(git grep)",
	"shell(git ls-files)",
	"shell(git ls-tree)",
	"shell(git cat-file)",
	"shell(git rev-parse)",
	"shell(git status)",
}

// copilotCLIDenied wins over every allow rule: no file writes even if the
// CLI or an org policy would otherwise allow them.
var copilotCLIDenied = []string{"write"}

// copilotCLISecretEnv are removed from the agent's shell environment so a
// prompt-injected command cannot read the token the CLI authenticates
// with (in Actions it is the job's GITHUB_TOKEN).
var copilotCLISecretEnv = []string{"COPILOT_GITHUB_TOKEN", "GH_TOKEN", "GITHUB_TOKEN"}

// ── Provider ────────────────────────────────────────────────────────────

// CopilotCLIProvider implements Provider by shelling out to the GitHub
// Copilot CLI (`copilot`) in non-interactive prompt mode, one process per
// StreamChat. Like claude-code it runs its own tool loop with a curated
// read-only toolset; prr only sees the final answer.
//
// Auth is entirely the CLI's: it reads COPILOT_GITHUB_TOKEN / GH_TOKEN /
// GITHUB_TOKEN (in GitHub Actions, the job token with
// `copilot-requests: write`, which bills the organization). prr passes
// the environment through untouched.
type CopilotCLIProvider struct {
	// Model is a Copilot model ID ("gpt-6.2-sol", "claude-sonnet-5", …),
	// passed verbatim to --model.
	Model string

	// Effort is the --reasoning-effort level. Empty means the model's
	// default.
	Effort string

	// MaxAICredits caps one call (one CLI session) via --max-ai-credits.
	// Zero means no cap. The CLI rejects values below
	// CopilotCLIMinAICredits; NewProvider validates that.
	MaxAICredits int

	// BinaryPath optionally overrides the resolved copilot binary path
	// (tests point it at a fake). Empty means "use DetectCopilotCLI".
	BinaryPath string
}

func (c *CopilotCLIProvider) Name() string    { return "copilot-cli" }
func (c *CopilotCLIProvider) ModelID() string { return c.Model }

func (c *CopilotCLIProvider) Capabilities() Capabilities {
	return Capabilities{
		PromptCaching:     true, // the Copilot service caches prompt prefixes itself
		StructuredOutput:  false,
		ParallelToolCalls: false,
		MaxContextTokens:  200_000,
		RunsOwnToolLoop:   true, // view/grep/glob/bash run inside the CLI
	}
}

func (c *CopilotCLIProvider) resolveBinary() (string, error) {
	if c.BinaryPath != "" {
		return c.BinaryPath, nil
	}
	if DetectCopilotCLI() {
		return copilotCLIBinaryPath, nil
	}
	return "", fmt.Errorf("copilot-cli: %q not found on PATH", copilotCLIBinaryName)
}

// buildArgs returns the CLI args (excluding the binary itself).
//
// The prompt is NOT an argument: it goes to stdin (see StreamChat).
// Linux caps a single argv string at 128 KiB (MAX_ARG_STRLEN) and a
// PR diff easily exceeds that; the CLI treats piped stdin as the prompt
// when -p is absent.
//
// Every flag here is identical across calls of the same slot, so the
// CLI's system prompt and tool definitions form a stable, cacheable
// prefix; only the prompt varies.
func (c *CopilotCLIProvider) buildArgs(usageFile string) []string {
	args := []string{
		"--output-format", "json",
		"--no-color",
		"--no-auto-update",
		"--no-custom-instructions", // no AGENTS.md / copilot-instructions.md from the PR branch
		"--disable-builtin-mcps",   // no GitHub MCP server: its tool definitions cost tokens on every call
		"--no-ask-user",
		"--available-tools",
	}
	args = append(args, copilotCLIAvailableTools...)
	args = append(args, "--allow-tool")
	args = append(args, copilotCLIAllowedShell...)
	args = append(args, "--deny-tool")
	args = append(args, copilotCLIDenied...)
	args = append(args, "--secret-env-vars")
	args = append(args, copilotCLISecretEnv...)
	args = append(args, "--usage-output-file", usageFile)
	if c.Model != "" {
		args = append(args, "--model", c.Model)
	}
	if c.Effort != "" {
		args = append(args, "--reasoning-effort", c.Effort)
	}
	if c.MaxAICredits > 0 {
		args = append(args, "--max-ai-credits", strconv.Itoa(c.MaxAICredits))
	}
	return args
}

// Chat performs a non-streaming request by collecting StreamChat events.
func (c *CopilotCLIProvider) Chat(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	ch, err := c.StreamChat(ctx, req)
	if err != nil {
		return nil, err
	}
	var resp *ChatResponse
	var streamErr error
	for event := range ch {
		switch event.Type {
		case EventError:
			streamErr = event.Err
		case EventDone:
			resp = event.Response
		}
	}
	if streamErr != nil {
		return nil, streamErr
	}
	if resp == nil {
		return nil, fmt.Errorf("copilot-cli: no response received")
	}
	return resp, nil
}

// StreamChat runs one `copilot` session with the flattened request on
// stdin and translates its JSONL events into ChatEvents.
//
// Unlike claude-code, the terminal event is emitted only after the
// process has exited: the usage file is written at session end, and a
// non-zero exit (auth, quota, policy, AI-credit cap) must surface as an
// error rather than as a possibly-empty answer — a review that silently
// came back empty would read as "no findings".
func (c *CopilotCLIProvider) StreamChat(ctx context.Context, req ChatRequest) (<-chan ChatEvent, error) {
	bin, err := c.resolveBinary()
	if err != nil {
		return nil, err
	}
	tmpDir, err := os.MkdirTemp("", "prr-copilot-*")
	if err != nil {
		return nil, fmt.Errorf("copilot-cli: temp dir: %w", err)
	}
	usageFile := filepath.Join(tmpDir, "usage.json")

	cmd := exec.CommandContext(ctx, bin, c.buildArgs(usageFile)...)
	// Inherit the environment (auth tokens, HOME, PATH); never let the
	// CLI swap itself for a newer downloaded build mid-run.
	cmd.Env = append(os.Environ(), "COPILOT_AUTO_UPDATE=false")
	cmd.Stdin = strings.NewReader(flattenChatRequest(req))
	stderrBuf := &strings.Builder{}
	cmd.Stderr = newCappedWriter(stderrBuf, 16*1024)
	// stdout goes through an io.Pipe rather than StdoutPipe so Wait can
	// run alongside the parser: with WaitDelay, a cancelled run returns
	// even if a helper process the CLI spawned still holds stdout open,
	// and closing the pipe then ends the parse.
	stdout, stdoutW := io.Pipe()
	cmd.Stdout = stdoutW
	cmd.WaitDelay = 10 * time.Second
	if err := cmd.Start(); err != nil {
		os.RemoveAll(tmpDir)
		return nil, fmt.Errorf("copilot-cli: start: %w", err)
	}
	waited := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		stdoutW.Close()
		waited <- err
	}()

	ch := make(chan ChatEvent, 64)
	go func() {
		defer close(ch)
		defer os.RemoveAll(tmpDir)

		out := parseCopilotCLIStream(stdout, ch)
		waitErr := <-waited

		if ctx.Err() != nil {
			ch <- ChatEvent{Type: EventError, Err: ctx.Err()}
			return
		}
		if err := out.failure(waitErr, strings.TrimSpace(stderrBuf.String())); err != nil {
			ch <- ChatEvent{Type: EventError, Err: err}
			return
		}

		usage, err := readCopilotCLIUsage(usageFile)
		if err != nil {
			// Accounting only: the answer is still good.
			log.Printf("copilot-cli: usage not recorded: %v", err)
		}
		ch <- ChatEvent{
			Type: EventDone,
			Response: &ChatResponse{
				Content:    out.blocks,
				StopReason: StopEndTurn,
				Usage:      usage,
			},
		}
	}()
	return ch, nil
}

// ── Stream parsing ──────────────────────────────────────────────────────

// copilotCLIEvent is one JSONL line of `--output-format json`. Session
// events carry {type, data, agentId?}; the final line is
// {"type":"result","exitCode":N,...}. Only the fields prr uses are
// decoded; unknown event types are ignored.
type copilotCLIEvent struct {
	Type     string `json:"type"`
	AgentID  string `json:"agentId,omitempty"`
	ExitCode *int   `json:"exitCode,omitempty"`
	Data     struct {
		Content       string            `json:"content"`
		ReasoningText string            `json:"reasoningText"`
		ToolRequests  []json.RawMessage `json:"toolRequests"`
		// session.error
		ErrorType string `json:"errorType"`
		Message   string `json:"message"`
	} `json:"data"`
}

// copilotCLIStreamResult is what parseCopilotCLIStream collected.
type copilotCLIStreamResult struct {
	blocks       []ContentBlock
	sessionError string // first session.error message, if any
	exitCode     *int   // from the result line, if seen
	readErr      error
	stray        string // non-JSON stdout, kept for error messages
}

// failure decides whether the run failed, given the process exit and
// its stderr. Returns nil for a usable answer.
func (r copilotCLIStreamResult) failure(waitErr error, stderr string) error {
	detail := stderr
	if detail == "" {
		detail = strings.TrimSpace(r.stray)
	}
	switch {
	case r.readErr != nil:
		return fmt.Errorf("copilot-cli: stream read: %w", r.readErr)
	case r.sessionError != "":
		return fmt.Errorf("copilot-cli: %s", r.sessionError)
	case waitErr != nil:
		return fmt.Errorf("copilot-cli: %w (stderr: %s)", waitErr, detail)
	case r.exitCode != nil && *r.exitCode != 0:
		return fmt.Errorf("copilot-cli: session exited with code %d (stderr: %s)", *r.exitCode, detail)
	case len(r.blocks) == 0:
		return fmt.Errorf("copilot-cli: no answer in output (stderr: %s)", detail)
	}
	return nil
}

// parseCopilotCLIStream reads JSONL events from r, emitting text and
// reasoning as they arrive. It reads to EOF so the process never blocks
// on a full pipe.
//
// Only main-agent assistant messages without tool requests count as
// the answer: a message that requests tools is the model narrating
// between tool calls ("let me look at X"), and sub-agent messages
// (agentId set) are internal to the CLI.
func parseCopilotCLIStream(r io.Reader, ch chan<- ChatEvent) copilotCLIStreamResult {
	var res copilotCLIStreamResult
	stray := newCappedWriter(&strings.Builder{}, 4*1024)

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var evt copilotCLIEvent
		if !strings.HasPrefix(line, "{") || json.Unmarshal([]byte(line), &evt) != nil {
			fmt.Fprintln(stray, line)
			continue
		}
		switch evt.Type {
		case "assistant.message":
			if evt.AgentID != "" || len(evt.Data.ToolRequests) > 0 {
				continue
			}
			if t := evt.Data.ReasoningText; t != "" {
				res.blocks = append(res.blocks, ThinkingBlock{Text: t})
				ch <- ChatEvent{Type: EventThinking, Text: t}
			}
			if t := evt.Data.Content; t != "" {
				res.blocks = append(res.blocks, TextBlock{Text: t})
				ch <- ChatEvent{Type: EventText, Text: t}
			}
		case "session.error":
			if res.sessionError == "" && evt.AgentID == "" {
				res.sessionError = strings.TrimSpace(evt.Data.ErrorType + ": " + evt.Data.Message)
			}
		case "result":
			res.exitCode = evt.ExitCode
		}
	}
	res.readErr = scanner.Err()
	if res.readErr != nil {
		// Drain so the CLI can still exit.
		_, _ = io.Copy(io.Discard, r)
	}
	res.stray = stray.buf.String()
	// Thinking alone is not an answer.
	hasText := false
	for _, b := range res.blocks {
		if _, ok := b.(TextBlock); ok {
			hasText = true
		}
	}
	if !hasText {
		res.blocks = nil
	}
	return res
}

// ── Usage ───────────────────────────────────────────────────────────────

// copilotCLIUsageFile is the JSON written by --usage-output-file at
// session end (CLI v1.0.121): per-model token counts plus the session's
// cost in nano AI units (10^9 nano = 1 AI credit).
type copilotCLIUsageFile struct {
	TotalNanoAiu float64 `json:"totalNanoAiu"`
	ModelMetrics map[string]struct {
		Usage struct {
			InputTokens      int `json:"inputTokens"` // includes cache reads and writes
			OutputTokens     int `json:"outputTokens"`
			CacheReadTokens  int `json:"cacheReadTokens"`
			CacheWriteTokens int `json:"cacheWriteTokens"`
		} `json:"usage"`
	} `json:"modelMetrics"`
}

// readCopilotCLIUsage converts the usage file into prr's TokenUsage,
// summed over every model the session used (the CLI may route
// compaction or sub-agents to another model; all of it is billed).
//
// InputTokens follows prr's convention (see review.PhaseUsage
// FormatSummary): uncached input plus cache writes, with cache reads in
// CacheHits — the CLI's inputTokens includes both.
func readCopilotCLIUsage(path string) (TokenUsage, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return TokenUsage{}, err
	}
	var f copilotCLIUsageFile
	if err := json.Unmarshal(data, &f); err != nil {
		return TokenUsage{}, fmt.Errorf("parse %s: %w", path, err)
	}
	var u TokenUsage
	for _, m := range f.ModelMetrics {
		u.InputTokens += m.Usage.InputTokens - m.Usage.CacheReadTokens
		u.CacheHits += m.Usage.CacheReadTokens
		u.OutputTokens += m.Usage.OutputTokens
	}
	u.AICredits = f.TotalNanoAiu / 1e9
	return u, nil
}
