package ai

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"log"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"

	"github.com/andreujuanc/prr/internal/config"
)

func init() {
	// Register the keyless-availability detector so config.ConfiguredProviders
	// surfaces "claude-code" automatically when the CLI is on PATH.
	config.KeylessProviderAvailable["claude-code"] = DetectClaudeCode
}

// ── Detection ───────────────────────────────────────────────────────────

// claudeCodeBinaryName is the executable looked up on PATH.
const claudeCodeBinaryName = "claude"

// claudeCodeEfforts is the set of levels Claude Code's --effort accepts.
// Anything else is a caller or operator typo: passing it through just
// produces an opaque CLI failure several seconds into a review.
var claudeCodeEfforts = map[string]bool{
	"low": true, "medium": true, "high": true, "xhigh": true, "max": true,
}

// ValidClaudeCodeEffort reports whether s is an accepted --effort level.
func ValidClaudeCodeEffort(s string) bool { return claudeCodeEfforts[s] }

var (
	claudeCodeDetectOnce sync.Once
	claudeCodeDetected   bool
	claudeCodeBinaryPath string
)

// DetectClaudeCode returns true if the `claude` CLI is on PATH.
// The result is cached for the process lifetime.
func DetectClaudeCode() bool {
	claudeCodeDetectOnce.Do(func() {
		path, err := exec.LookPath(claudeCodeBinaryName)
		if err == nil && path != "" {
			claudeCodeDetected = true
			claudeCodeBinaryPath = path
		}
	})
	return claudeCodeDetected
}

// ClaudeCodeBinaryPath returns the resolved path to the `claude` binary,
// or "" if not detected. DetectClaudeCode must be called first.
func ClaudeCodeBinaryPath() string {
	DetectClaudeCode()
	return claudeCodeBinaryPath
}

// ── Read-only tool allowlist ────────────────────────────────────────────
//
// Patterns are passed verbatim to `claude --allowed-tools`. They are
// enforced because buildArgs runs Claude Code in `dontAsk` permission
// mode: a tool call that no allow rule (or Claude Code's built-in
// read-only set) approves is denied, never prompted for. Under
// `bypassPermissions`, which prr used before, this list was a no-op and
// everything but claudeCodeDisallowedTools ran — git clone, git push,
// gh pr merge, rm.
//
// We deliberately list specific subcommands rather than blanket patterns
// like `Bash(git *)` or `Bash(gh *)` — those would permit destructive
// operations (push, commit, reset, pull, rebase, stash for git; close,
// merge, edit, comment for gh). A `*` matches any text, spaces included,
// so a subcommand pattern still allows any arguments: this is a guard
// against the model wandering off, not a sandbox. Allow rules from the
// user's own Claude Code settings also still apply.

var claudeCodeAllowedTools = []string{
	"Read", "Grep", "Glob",

	// Read-only git subcommands.
	"Bash(git log *)",
	"Bash(git show *)",
	"Bash(git diff *)",
	"Bash(git status*)",
	"Bash(git blame *)",
	"Bash(git ls-files*)",
	"Bash(git ls-tree*)",
	"Bash(git cat-file *)",
	"Bash(git rev-parse *)",
	"Bash(git rev-list *)",
	"Bash(git grep *)",
	"Bash(git describe *)",
	"Bash(git config --get *)",
	"Bash(git branch)",
	"Bash(git tag)",

	// Read-only gh (GitHub CLI) subcommands. Lets Claude Code answer
	// ad-hoc questions about PR state, CI, comments, issues — closing
	// the chat-time and edge-case gaps the pre-computed PR Brief
	// doesn't reach. NO blanket Bash(gh *) — that would permit close,
	// merge, edit, comment, and other write operations.
	"Bash(gh pr view *)",
	"Bash(gh pr diff *)",
	"Bash(gh pr checks *)",
	"Bash(gh pr list *)",
	"Bash(gh pr status*)",
	"Bash(gh issue view *)",
	"Bash(gh issue list *)",
	"Bash(gh repo view *)",
	"Bash(gh search *)",

	// A PR's inline review comments, which `gh pr view --comments`
	// does not show. No trailing `*`, so flags cannot be appended —
	// but a `*` mid-pattern also matches spaces, so
	// claudeCodeDisallowedTools denies gh api's write flags too.
	"Bash(gh api repos/*/pulls/*/comments)",
	"Bash(gh api --paginate repos/*/pulls/*/comments)",

	// Read-only utilities.
	"Bash(rg *)",
	"Bash(grep *)",
	"Bash(find *)",
	"Bash(ls *)",
	"Bash(cat *)",
	"Bash(head *)",
	"Bash(tail *)",
	"Bash(wc *)",
	"Bash(file *)",
}

// claudeCodeDisallowedTools wins over every allow rule.
var claudeCodeDisallowedTools = []string{
	"Edit", "Write", "NotebookEdit",

	// gh api's request-method and body flags. The gh api allow rules
	// have a `*` mid-pattern, which matches any text: without these,
	// `gh api repos/o/r/pulls/comments/1 -X PATCH -f body=x/comments`
	// would match them and edit a comment.
	"Bash(gh api * -X*)",
	"Bash(gh api * --method*)",
	"Bash(gh api * -f*)",
	"Bash(gh api * -F*)",
	"Bash(gh api * --field*)",
	"Bash(gh api * --raw-field*)",
	"Bash(gh api * --input*)",
}

// claudeCodeAppendSystemPrompt is added to every claude -p invocation via
// --append-system-prompt. Empirically (scripts/token-bench, N=5/condition,
// opus 4.7) this cuts review output by ~38% vs no rules and ~42% vs the
// 12-rule AGENTS.md variant, with no quality loss (5/5 planted issues
// caught in every run). The wins came from the numeric budget and the
// no-preamble directive — adding more rules did not help.
const claudeCodeAppendSystemPrompt = `## Review rules

- Token budget: 4,000 tokens. Surface if approaching.
- No preamble, no conclusion — findings only.`

// claudeCodeSettings is passed to every invocation via --settings, which
// takes inline JSON. It pins the output style so a review does not inherit
// whatever the user happens to have set in ~/.claude/settings.json —
// reviews should not vary with a personal /config choice.
//
// Only outputStyle is set. `verbose` would be pointless here: buildArgs
// always passes --verbose (required by --output-format stream-json) and
// the flag overrides the config value.
//
// Measured on top of claudeCodeAppendSystemPrompt via scripts/token-bench
// (N=10/arm, opus-5, `minimal` prompt condition): output 1145 -> 947 mean
// tokens, -17.3%, Welch t=4.56 (df 15). Also cuts run-to-run spread
// (sd 115 -> 74), so review length is more predictable.
//
// Two limits on that result. Dollar cost was flat ($0.1369 -> $0.1392):
// the fixture is ~66K cached input tokens per call, which dwarfs output,
// so this is a quota/output-token win, not an API-bill win. And quality is
// NOT established — every run of every condition scored 5/5 on that
// fixture, including the no-prompt control, so the scorer is saturated and
// cannot detect a regression. Confirm recall against the deep-review
// benchmark before relying on this, and drop it if recall, false
// positives, or parse rates move.
const claudeCodeSettings = `{"outputStyle":"` + claudeCodeOutputStyle + `"}`

// claudeCodeOutputStyle is the built-in output style pinned above.
// "Concise" is built in since Claude Code v2.1.237. The name is
// case-sensitive, and an unknown name falls back to Default silently, so
// parseClaudeCodeStream checks the style the CLI reports in its
// system/init event and warns once if it is not this one.
const claudeCodeOutputStyle = "Concise"

// outputStyleWarnOnce limits the mismatch warning to once per process —
// prr makes tens of claude calls per review, each with its own init event.
var outputStyleWarnOnce sync.Once

// outputStyleMismatch returns a warning when the CLI-reported output
// style is not the pinned one, or "" when it matches. An empty report
// means the CLI predates the init event's output_style field (and very
// likely the Concise style too).
func outputStyleMismatch(reported string) string {
	switch reported {
	case claudeCodeOutputStyle:
		return ""
	case "":
		return fmt.Sprintf("claude-code: CLI did not report an output style; the pinned %q style needs Claude Code v2.1.237+ — reviews may run with the Default style", claudeCodeOutputStyle)
	default:
		return fmt.Sprintf("claude-code: CLI is using output style %q, not the pinned %q — reviews will be more verbose than intended", reported, claudeCodeOutputStyle)
	}
}

// ── Provider ────────────────────────────────────────────────────────────

// ClaudeCodeProvider implements Provider by shelling out to the `claude`
// CLI in -p (print) mode. Each StreamChat invocation spawns a fresh
// subprocess; Claude Code drives its own internal tool loop with a
// curated read-only toolset (see claudeCodeAllowedTools), and we expose
// only the final text/thinking content to the prr Agent layer.
//
// Auth is handled entirely by Claude Code (subscription, OAuth keychain,
// or ANTHROPIC_API_KEY) — prr does not need an API key for this provider.
type ClaudeCodeProvider struct {
	// Model is a Claude Code model name or alias ("opus", "sonnet",
	// "haiku", "claude-opus-5-5", etc.), passed verbatim to --model.
	Model string

	// Effort optionally pins Claude Code's --effort level for this
	// provider ("low", "medium", "high", "xhigh", "max"). Empty means
	// "use the per-model default"; PRR_CLAUDE_EFFORT still wins over
	// both.
	Effort string

	// BinaryPath optionally overrides the resolved claude binary path
	// (useful for tests). Empty means "use whatever DetectClaudeCode found".
	BinaryPath string

	// WorkDir is the working directory of the claude subprocess: the
	// repository root, so its tools and git/gh commands run in the PR's
	// repository whatever directory prr was started from (NewProvider
	// sets it). Empty means prr's own working directory.
	WorkDir string

	// MaxTurns caps how many turns Claude Code's internal tool loop may
	// take for one request, via --max-turns. Zero means "no cap" —
	// which is the CLI's own default and lets a single review call
	// explore until it decides it is done, re-sending a growing
	// transcript every turn. Since prr issues tens of these calls per
	// PR, an uncapped loop is the pipeline's largest and least
	// predictable cost. See DefaultReviewMaxTurns.
	MaxTurns int

	// ExtraArgs are additional flags appended after the standard set.
	// Used by tests to inject overrides.
	ExtraArgs []string

	// Spawner is the function used to start the subprocess. Tests
	// override this to run a fake binary. Defaults to spawnClaudeCode in
	// WorkDir.
	Spawner func(ctx context.Context, args []string, stdin string) (io.ReadCloser, func() error, error)
}

// DefaultReviewMaxTurns caps the Claude Code tool loop for deep-review
// and recheck calls.
//
// PROVISIONAL — this number is not yet backed by measurement. It exists
// because the alternative (the CLI default: no cap) is unbounded, and prr
// issues tens of these calls per PR. Set it from the observed per-call
// turn distribution once the usage reporting added alongside it has run
// against a real PR; a cap that truncates a meaningful share of calls is
// too low and will show up as TruncatedCalls in the run summary.
const DefaultReviewMaxTurns = 30

// DefaultScanMaxTurns caps the loop for the AOI pre-scan and other
// single-shot analysis calls. Lower than DefaultReviewMaxTurns because
// these calls are handed the diff inline and asked to classify it —
// they should rarely need to go read the repo at all.
//
// Note this cap is needed even though prr gives the AOI client no tool
// executor: claude-code runs its OWN loop with its own Read/Grep/Bash,
// so "no prr tools" does not mean "no tool calls". Also PROVISIONAL —
// see DefaultReviewMaxTurns.
const DefaultScanMaxTurns = 8

// MaxTurnsUncapped is the ProviderConfig.MaxTurns value meaning "no
// cap", distinguishing a deliberate opt-out from an unset zero.
const MaxTurnsUncapped = -1

// ResolveMaxTurns maps a configured value to the flag value to pass.
// 0 (unset) takes the supplied default; MaxTurnsUncapped disables the
// cap; anything else is used verbatim.
func ResolveMaxTurns(configured, fallback int) int {
	switch {
	case configured == MaxTurnsUncapped:
		return 0
	case configured > 0:
		return configured
	default:
		return fallback
	}
}

// maxTurnsSubtypes are the `result` subtypes Claude Code uses to report
// that its internal loop hit the turn limit. Matched by substring rather
// than equality: the exact string is a CLI implementation detail we do
// not control, and treating a turn-limit stop as a clean answer is the
// more damaging way to be wrong.
func isMaxTurnsSubtype(subtype string) bool {
	return strings.Contains(strings.ToLower(subtype), "max_turns")
}

func (c *ClaudeCodeProvider) Name() string    { return "claude-code" }
func (c *ClaudeCodeProvider) ModelID() string { return c.Model }

func (c *ClaudeCodeProvider) Capabilities() Capabilities {
	return Capabilities{
		PromptCaching:     true,  // Claude Code does its own caching internally
		StructuredOutput:  false, // not exposed via the CLI
		ParallelToolCalls: false, // tools run inside Claude Code, not via prr's loop
		MaxContextTokens:  200_000,
		RunsOwnToolLoop:   true, // Claude Code uses its own Read/Grep/Glob/Bash
	}
}

// resolveBinary returns the path to the claude binary, preferring an
// explicitly configured path over the PATH-based detection.
func (c *ClaudeCodeProvider) resolveBinary() (string, error) {
	if c.BinaryPath != "" {
		return c.BinaryPath, nil
	}
	if path := ClaudeCodeBinaryPath(); path != "" {
		return path, nil
	}
	return "", fmt.Errorf("claude-code: %q not found on PATH", claudeCodeBinaryName)
}

// buildArgs returns the CLI args (excluding the binary itself).
func (c *ClaudeCodeProvider) buildArgs() []string {
	args := []string{
		"-p",
		"--output-format", "stream-json",
		"--input-format", "text",
		"--verbose",
		// dontAsk denies any tool call claudeCodeAllowedTools does not
		// approve, instead of prompting (nobody can answer in -p mode).
		// Never bypassPermissions: it ignores the allowlist.
		"--permission-mode", "dontAsk",
		"--allowed-tools", strings.Join(claudeCodeAllowedTools, " "),
		"--disallowed-tools", strings.Join(claudeCodeDisallowedTools, " "),
		"--no-session-persistence",
		"--append-system-prompt", claudeCodeAppendSystemPrompt,
		"--settings", claudeCodeSettings,
	}
	if c.Model != "" {
		args = append(args, "--model", c.Model)
	}
	// Claude Code's --effort flag (low | medium | high | xhigh | max)
	// controls reasoning depth. PRR_CLAUDE_EFFORT overrides everything,
	// then an explicit c.Effort; when neither is set:
	//
	//   * Sonnet defaults to "low". The earlier benchmark showed sonnet
	//     `low` matching higher-effort runs on recall and producing
	//     strictly better severity-accuracy + cost + wall-clock —
	//     counter-intuitively, more thinking made severity worse.
	//
	//   * Opus defaults to "medium". A 1-rep deep-review sweep on
	//     Opus 5 across low/medium/high/xhigh found must-find recall
	//     saturated at every level (10/10, 0 FP) — extra thinking buys
	//     only severity accuracy (46/54/69/83%) at roughly linear cost
	//     and wall-clock ($0.47→$1.05, 282s→564s), and xhigh dropped a
	//     nice-to-find. medium is the chosen cost/latency point; raise
	//     it per-run with PRR_CLAUDE_EFFORT when severity precision
	//     matters. The older AOI 3-rep sweep favoured xhigh on coverage
	//     spread (91% avg vs ~81% at high) — that was AOI coverage on
	//     Opus 4.8, not deep-review recall.
	//
	//   * Haiku and other Claude Code models keep the CLI default until
	//     we have data to choose differently.
	effort := os.Getenv("PRR_CLAUDE_EFFORT")
	if effort != "" && !claudeCodeEfforts[effort] {
		log.Printf("Warning: ignoring PRR_CLAUDE_EFFORT=%q — expected one of low, medium, high, xhigh, max", effort)
		effort = ""
	}
	if effort == "" {
		effort = c.Effort
	}
	if effort == "" {
		modelLower := strings.ToLower(c.Model)
		switch {
		case strings.Contains(modelLower, "sonnet"):
			effort = "low"
		case strings.Contains(modelLower, "opus"):
			effort = "medium"
		}
	}
	if effort != "" {
		args = append(args, "--effort", effort)
	}
	if c.MaxTurns > 0 {
		args = append(args, "--max-turns", strconv.Itoa(c.MaxTurns))
	}
	args = append(args, c.ExtraArgs...)
	return args
}

// spawnClaudeCode is the default Spawner. It starts the binary, writes the
// prompt to stdin, and returns stdout for the caller to read. The returned
// "wait" function blocks until the process exits and surfaces non-zero
// exits as errors (with stderr included).
//
// If any step after a pipe is created fails, the already-opened pipe(s)
// are closed before returning so we don't leak file descriptors.
func spawnClaudeCode(ctx context.Context, dir string, args []string, stdin string) (io.ReadCloser, func() error, error) {
	if len(args) == 0 {
		return nil, nil, fmt.Errorf("claude-code: empty args")
	}
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = dir // "" runs in prr's working directory
	// cmd.Env left nil — exec.Cmd inherits the parent process environment
	// by default, which is what we want so claude can read its keychain /
	// ANTHROPIC_API_KEY / HOME / PATH.

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, fmt.Errorf("claude-code: stdout pipe: %w", err)
	}
	// Close pipes if we return an error after creating them. Flipped to
	// false on the success path so the caller takes ownership.
	success := false
	defer func() {
		if !success {
			stdoutPipe.Close()
		}
	}()

	stderrBuf := &strings.Builder{}
	cmd.Stderr = newCappedWriter(stderrBuf, 16*1024)

	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, fmt.Errorf("claude-code: stdin pipe: %w", err)
	}
	defer func() {
		if !success {
			stdinPipe.Close()
		}
	}()

	if err := cmd.Start(); err != nil {
		return nil, nil, fmt.Errorf("claude-code: start: %w", err)
	}
	success = true

	// Write prompt asynchronously and close stdin so the CLI sees EOF.
	// If the write or close fails the subprocess will see a short/no
	// prompt and exit with an error from Wait — but without a log
	// line here that root cause is invisible. Surface it so support
	// triage doesn't end up chasing a confused stderr trail.
	go func() {
		if _, err := io.WriteString(stdinPipe, stdin); err != nil {
			log.Printf("claude-code: stdin write: %v", err)
		}
		if err := stdinPipe.Close(); err != nil {
			log.Printf("claude-code: stdin close: %v", err)
		}
	}()

	wait := func() error {
		if err := cmd.Wait(); err != nil {
			return fmt.Errorf("claude-code: %w (stderr: %s)", err, strings.TrimSpace(stderrBuf.String()))
		}
		return nil
	}
	return stdoutPipe, wait, nil
}

// cappedWriter discards writes once the wrapped builder reaches `limit` bytes.
type cappedWriter struct {
	buf   *strings.Builder
	limit int
}

func newCappedWriter(buf *strings.Builder, limit int) *cappedWriter {
	return &cappedWriter{buf: buf, limit: limit}
}

func (w *cappedWriter) Write(p []byte) (int, error) {
	if w.buf.Len() >= w.limit {
		return len(p), nil
	}
	remaining := w.limit - w.buf.Len()
	if len(p) <= remaining {
		w.buf.Write(p)
	} else {
		w.buf.Write(p[:remaining])
	}
	return len(p), nil
}

// ── Chat / StreamChat ───────────────────────────────────────────────────

// Chat performs a non-streaming request by collecting StreamChat events.
func (c *ClaudeCodeProvider) Chat(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	ch, err := c.StreamChat(ctx, req)
	if err != nil {
		return nil, err
	}
	var resp *ChatResponse
	for event := range ch {
		switch event.Type {
		case EventError:
			return nil, event.Err
		case EventDone:
			resp = event.Response
		}
	}
	if resp == nil {
		return nil, fmt.Errorf("claude-code: no response received")
	}
	return resp, nil
}

// StreamChat spawns `claude -p` and translates its stream-json output into
// canonical ChatEvents. Tool calls are *not* surfaced to the agent layer —
// Claude Code resolves them internally with its read-only toolset.
func (c *ClaudeCodeProvider) StreamChat(ctx context.Context, req ChatRequest) (<-chan ChatEvent, error) {
	bin, err := c.resolveBinary()
	if err != nil {
		return nil, err
	}

	prompt := flattenChatRequest(req)
	args := append([]string{bin}, c.buildArgs()...)

	spawn := c.Spawner
	if spawn == nil {
		spawn = func(ctx context.Context, args []string, stdin string) (io.ReadCloser, func() error, error) {
			return spawnClaudeCode(ctx, c.WorkDir, args, stdin)
		}
	}

	stdout, wait, err := spawn(ctx, args, prompt)
	if err != nil {
		return nil, err
	}

	ch := make(chan ChatEvent, 64)
	go func() {
		defer close(ch)
		defer stdout.Close()
		parseClaudeCodeStream(ctx, stdout, ch)
		// parseClaudeCodeStream always emits a terminal event (EventDone
		// or EventError) before returning, so the consumer has already
		// received its result by this point. We still call wait() to
		// reap the process and surface any non-zero exit in the logs;
		// we do not emit an additional ChatEvent (that would double-fire
		// for the consumer who has already moved on).
		if err := wait(); err != nil {
			log.Printf("claude-code: process exit: %v", err)
		}
	}()
	return ch, nil
}

// ── Prompt flattening ───────────────────────────────────────────────────

// flattenChatRequest renders a ChatRequest as a single text prompt suitable
// for `claude -p` stdin. The system prompt and conversation history are
// inlined with explicit role markers; previous tool-use/tool-result blocks
// are rendered as XML-ish history so Claude has continuity context.
//
// We do not try to re-drive prr's tool loop through Claude — Claude Code
// runs its own loop. Tool history is included only so the model can see
// what was already retrieved in earlier turns of the prr conversation.
func flattenChatRequest(req ChatRequest) string {
	var b strings.Builder

	if strings.TrimSpace(req.System) != "" {
		b.WriteString("<system>\n")
		b.WriteString(strings.TrimRight(req.System, "\n"))
		b.WriteString("\n</system>\n\n")
	}

	// wroteAny tracks whether we've already emitted a message block so
	// we know when to insert a blank-line separator. Index-based logic
	// would over-fire when leading messages are skipped (empty content).
	wroteAny := false
	for _, msg := range req.Messages {
		role := "user"
		if msg.Role == RoleAssistant {
			role = "assistant"
		}

		// Skip empty messages
		if len(msg.Content) == 0 {
			continue
		}

		if wroteAny {
			b.WriteString("\n")
		}
		wroteAny = true
		fmt.Fprintf(&b, "<%s>\n", role)
		for _, block := range msg.Content {
			switch v := block.(type) {
			case TextBlock:
				if t := strings.TrimRight(v.Text, "\n"); t != "" {
					b.WriteString(t)
					b.WriteString("\n")
				}
			case ThinkingBlock:
				// Drop thinking text from the prompt — it's noise for the
				// next turn and we can't echo Anthropic-side signatures
				// through the CLI anyway.
			case ToolUseBlock:
				fmt.Fprintf(&b, "<tool_use name=%q>%s</tool_use>\n", v.Name, string(v.Args))
			case ToolResultBlock:
				marker := "result"
				if v.IsError {
					marker = "error"
				}
				fmt.Fprintf(&b, "<tool_%s tool=%q>\n%s\n</tool_%s>\n", marker, v.Name, v.Content, marker)
			}
		}
		fmt.Fprintf(&b, "</%s>\n", role)
	}

	return b.String()
}

// ── Stream parsing ──────────────────────────────────────────────────────

// claudeCodeStreamLine is the union of event types emitted on stdout when
// `--output-format stream-json --verbose` is set. We only decode the
// fields we actually use.
type claudeCodeStreamLine struct {
	Type    string                 `json:"type"`
	Subtype string                 `json:"subtype,omitempty"`
	Message *claudeCodeMessage     `json:"message,omitempty"`
	Result  string                 `json:"result,omitempty"`
	IsError bool                   `json:"is_error,omitempty"`
	Usage   *claudeCodeResultUsage `json:"usage,omitempty"`

	// OutputStyle is set on the system/init event only.
	OutputStyle string `json:"output_style,omitempty"`
}

type claudeCodeMessage struct {
	Content []claudeCodeContent `json:"content"`
}

type claudeCodeContent struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Thinking string `json:"thinking,omitempty"`
}

type claudeCodeResultUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
}

// seenKey returns a FNV-64 hash of (prefix, text), suitable as a map key
// for the dedup set in parseClaudeCodeStream. Hashing avoids storing the
// full text as a map key — for long answers that would mean keys of tens
// of KB each. Collision probability is astronomically low for the few
// hundred unique blocks we'd ever see per stream.
func seenKey(prefix, text string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(prefix))
	h.Write([]byte(text))
	return h.Sum64()
}

// parseClaudeCodeStream reads JSON-lines from r and emits ChatEvents.
// It tracks emitted text blocks to assemble a final ChatResponse for the
// EventDone event when the `result` line arrives.
func parseClaudeCodeStream(ctx context.Context, r io.Reader, ch chan<- ChatEvent) {
	var blocks []ContentBlock
	var usage TokenUsage
	stopReason := StopEndTurn
	doneEmitted := false
	// Track text blocks emitted per assistant message id to dedupe
	// repeated content (Claude Code re-emits the cumulative message
	// when streaming `--include-partial-messages` is off, but with
	// `--verbose` alone each `assistant` event is final per-block).
	seen := map[uint64]bool{}

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	for scanner.Scan() {
		select {
		case <-ctx.Done():
			ch <- ChatEvent{Type: EventError, Err: ctx.Err()}
			return
		default:
		}

		line := strings.TrimSpace(scanner.Text())
		if line == "" || !strings.HasPrefix(line, "{") {
			continue
		}

		var evt claudeCodeStreamLine
		if err := json.Unmarshal([]byte(line), &evt); err != nil {
			// Malformed line — log and continue, the CLI occasionally
			// emits status lines we don't recognise.
			log.Printf("claude-code: skip malformed line: %v", err)
			continue
		}

		switch evt.Type {
		case "system":
			if evt.Subtype == "init" {
				if warn := outputStyleMismatch(evt.OutputStyle); warn != "" {
					outputStyleWarnOnce.Do(func() { log.Print(warn) })
				}
			}
		case "assistant":
			if evt.Message == nil {
				continue
			}
			for _, c := range evt.Message.Content {
				switch c.Type {
				case "text":
					if c.Text == "" {
						continue
					}
					key := seenKey("text:", c.Text)
					if seen[key] {
						continue
					}
					seen[key] = true
					blocks = append(blocks, TextBlock{Text: c.Text})
					ch <- ChatEvent{Type: EventText, Text: c.Text}
				case "thinking":
					if c.Thinking == "" {
						continue
					}
					key := seenKey("thinking:", c.Thinking)
					if seen[key] {
						continue
					}
					seen[key] = true
					blocks = append(blocks, ThinkingBlock{Text: c.Thinking})
					ch <- ChatEvent{Type: EventThinking, Text: c.Thinking}
				}
			}
		case "result":
			if evt.Usage != nil {
				usage = TokenUsage{
					InputTokens:  evt.Usage.InputTokens + evt.Usage.CacheCreationInputTokens,
					OutputTokens: evt.Usage.OutputTokens,
					CacheHits:    evt.Usage.CacheReadInputTokens,
				}
			}
			// A turn-limit stop is reported as an error subtype by the
			// CLI, but it is not a failure: the text collected so far is
			// usable, just cut short. Handle it before the IsError
			// branch so we keep the partial answer instead of discarding
			// it — and mark it StopMaxTurns so callers can tell it apart
			// from a considered conclusion. Retrying would only burn the
			// same budget again, so this must not surface as an error.
			if isMaxTurnsSubtype(evt.Subtype) {
				stopReason = StopMaxTurns
			} else if evt.IsError {
				msg := evt.Result
				if msg == "" {
					msg = "claude-code: result reported error"
				}
				ch <- ChatEvent{Type: EventError, Err: fmt.Errorf("%s", msg)}
				return
			}
			// If the result text is non-empty and we never saw it as an
			// `assistant` text block (e.g. CLI compacted output), include
			// it so the caller still receives the final answer.
			if evt.Result != "" && !seen[seenKey("text:", evt.Result)] {
				blocks = append(blocks, TextBlock{Text: evt.Result})
				ch <- ChatEvent{Type: EventText, Text: evt.Result}
			}
			if stopReason == StopMaxTurns {
				usage.TruncatedCalls++
			}
			ch <- ChatEvent{
				Type: EventDone,
				Response: &ChatResponse{
					Content:    blocks,
					StopReason: stopReason,
					Usage:      usage,
				},
			}
			doneEmitted = true
			return
		}
	}

	if err := scanner.Err(); err != nil {
		ch <- ChatEvent{Type: EventError, Err: fmt.Errorf("claude-code: stream read: %w", err)}
		return
	}

	if !doneEmitted {
		// Stream ended without a `result` line — surface a synthetic Done
		// so callers don't hang. This usually indicates a CLI crash and
		// the wait() error will be logged separately.
		ch <- ChatEvent{
			Type: EventDone,
			Response: &ChatResponse{
				Content:    blocks,
				StopReason: StopError,
				Usage:      usage,
			},
		}
	}
}
