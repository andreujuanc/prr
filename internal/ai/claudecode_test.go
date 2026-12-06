package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/andreujuanc/prr/internal/git"
)

// ── Stream parsing ──────────────────────────────────────────────────────

const claudeCodeFixtureSuccess = `{"type":"system","subtype":"init","cwd":"/x","session_id":"abc","model":"claude-haiku-4-5-20251001"}
{"type":"rate_limit_event","rate_limit_info":{"status":"allowed"}}
{"type":"assistant","message":{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"thinking","thinking":"User asked for four words. I should reply concisely."}]}}
{"type":"assistant","message":{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"alpha bravo charlie delta"}]}}
{"type":"result","subtype":"success","is_error":false,"result":"alpha bravo charlie delta","stop_reason":"end_turn","usage":{"input_tokens":10,"cache_creation_input_tokens":8070,"cache_read_input_tokens":0,"output_tokens":52}}
`

func TestParseClaudeCodeStream_Success(t *testing.T) {
	ch := make(chan ChatEvent, 16)
	parseClaudeCodeStream(context.Background(), strings.NewReader(claudeCodeFixtureSuccess), ch)
	close(ch)

	var (
		thinking, text string
		done           *ChatResponse
	)
	for evt := range ch {
		switch evt.Type {
		case EventThinking:
			thinking += evt.Text
		case EventText:
			text += evt.Text
		case EventDone:
			done = evt.Response
		case EventError:
			t.Fatalf("unexpected error event: %v", evt.Err)
		}
	}

	if !strings.Contains(thinking, "four words") {
		t.Errorf("thinking text not surfaced: %q", thinking)
	}
	if text != "alpha bravo charlie delta" {
		t.Errorf("text = %q, want %q", text, "alpha bravo charlie delta")
	}
	if done == nil {
		t.Fatal("no EventDone emitted")
	}
	if done.StopReason != StopEndTurn {
		t.Errorf("stop reason = %v, want %v", done.StopReason, StopEndTurn)
	}
	// Cache-creation tokens should fold into InputTokens since they were
	// billed as input on this request.
	wantInput := 10 + 8070
	if done.Usage.InputTokens != wantInput {
		t.Errorf("input tokens = %d, want %d", done.Usage.InputTokens, wantInput)
	}
	if done.Usage.OutputTokens != 52 {
		t.Errorf("output tokens = %d, want 52", done.Usage.OutputTokens)
	}
}

func TestParseClaudeCodeStream_DedupesRepeatedTextBlocks(t *testing.T) {
	// CLI may resend the same text block (e.g. when an assistant message
	// is re-emitted in cumulative form). The parser should emit each
	// unique text block exactly once.
	stream := strings.Join([]string{
		`{"type":"assistant","message":{"content":[{"type":"text","text":"hello"}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"hello"}]}}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"hello","usage":{"input_tokens":1,"output_tokens":1}}`,
		"",
	}, "\n")

	ch := make(chan ChatEvent, 8)
	parseClaudeCodeStream(context.Background(), strings.NewReader(stream), ch)
	close(ch)

	var textEvents int
	for evt := range ch {
		if evt.Type == EventText {
			textEvents++
		}
	}
	if textEvents != 1 {
		t.Errorf("text events = %d, want 1 (deduplicated)", textEvents)
	}
}

func TestParseClaudeCodeStream_ErrorResult(t *testing.T) {
	stream := `{"type":"result","subtype":"error","is_error":true,"result":"rate limited"}` + "\n"
	ch := make(chan ChatEvent, 4)
	parseClaudeCodeStream(context.Background(), strings.NewReader(stream), ch)
	close(ch)

	var sawError bool
	var doneEmitted bool
	for evt := range ch {
		switch evt.Type {
		case EventError:
			sawError = true
			if !strings.Contains(evt.Err.Error(), "rate limited") {
				t.Errorf("error text = %q, want it to contain %q", evt.Err.Error(), "rate limited")
			}
		case EventDone:
			doneEmitted = true
		}
	}
	if !sawError {
		t.Error("expected EventError for is_error result")
	}
	if doneEmitted {
		t.Error("EventDone should not be emitted after EventError")
	}
}

func TestParseClaudeCodeStream_FillsResultIfTextNeverStreamed(t *testing.T) {
	// Fallback: if assistant text was never streamed but the result line
	// carries the final text, the parser should still surface it.
	stream := strings.Join([]string{
		`{"type":"system","subtype":"init"}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"only here","usage":{"input_tokens":1,"output_tokens":1}}`,
		"",
	}, "\n")

	ch := make(chan ChatEvent, 4)
	parseClaudeCodeStream(context.Background(), strings.NewReader(stream), ch)
	close(ch)

	var got strings.Builder
	for evt := range ch {
		if evt.Type == EventText {
			got.WriteString(evt.Text)
		}
	}
	if got.String() != "only here" {
		t.Errorf("text = %q, want %q", got.String(), "only here")
	}
}

// TestParseClaudeCodeStream_RespectsCtxCancellation pins the in-loop
// cancellation guarantee: if the caller's context is already cancelled
// when the parser begins iterating, the parser must emit EventError
// with the ctx error rather than processing the stream to completion.
//
// In production this matters when the user aborts a long review while
// claude is mid-stream — exec.CommandContext kills the subprocess and
// closes the pipe, but the in-loop ctx.Done() check is the belt to that
// suspenders. Removing it would mean a slow stream could ignore
// cancellation between Scan calls.
func TestParseClaudeCodeStream_RespectsCtxCancellation(t *testing.T) {
	// Two valid JSON lines so scanner.Scan() returns true at least once,
	// reaching the in-loop ctx check.
	stream := `{"type":"system","subtype":"init"}` + "\n" +
		`{"type":"assistant","message":{"content":[{"type":"text","text":"hi"}]}}` + "\n"

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // already cancelled before parser starts

	ch := make(chan ChatEvent, 4)
	parseClaudeCodeStream(ctx, strings.NewReader(stream), ch)
	close(ch)

	var sawError bool
	var doneEmitted bool
	for evt := range ch {
		switch evt.Type {
		case EventError:
			sawError = true
			if !errors.Is(evt.Err, context.Canceled) {
				t.Errorf("error = %v, want context.Canceled", evt.Err)
			}
		case EventDone:
			doneEmitted = true
		}
	}
	if !sawError {
		t.Error("expected EventError when ctx is cancelled")
	}
	if doneEmitted {
		t.Error("EventDone should not fire after a cancellation EventError")
	}
}

func TestParseClaudeCodeStream_SkipsMalformedLines(t *testing.T) {
	stream := strings.Join([]string{
		`not json at all`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"ok"}]}}`,
		`{"type":"result","is_error":false,"result":"ok","usage":{"input_tokens":1,"output_tokens":1}}`,
		"",
	}, "\n")

	ch := make(chan ChatEvent, 4)
	parseClaudeCodeStream(context.Background(), strings.NewReader(stream), ch)
	close(ch)

	var text strings.Builder
	var done bool
	for evt := range ch {
		switch evt.Type {
		case EventText:
			text.WriteString(evt.Text)
		case EventDone:
			done = true
		}
	}
	if text.String() != "ok" || !done {
		t.Errorf("text=%q done=%v, want text=ok done=true", text.String(), done)
	}
}

// ── Prompt flattening ───────────────────────────────────────────────────

func TestFlattenChatRequest_SystemAndUser(t *testing.T) {
	req := ChatRequest{
		System: "You are a code reviewer.",
		Messages: []ProviderMessage{
			{Role: RoleUser, Content: []ContentBlock{TextBlock{Text: "Review this diff"}}},
		},
	}
	got := flattenChatRequest(req)
	if !strings.Contains(got, "<system>\nYou are a code reviewer.\n</system>") {
		t.Errorf("missing system block:\n%s", got)
	}
	if !strings.Contains(got, "<user>\nReview this diff\n</user>") {
		t.Errorf("missing user block:\n%s", got)
	}
}

func TestFlattenChatRequest_ToolHistory(t *testing.T) {
	req := ChatRequest{
		Messages: []ProviderMessage{
			{Role: RoleUser, Content: []ContentBlock{TextBlock{Text: "What's in main.go?"}}},
			{Role: RoleAssistant, Content: []ContentBlock{
				ToolUseBlock{ID: "t1", Name: "read_file", Args: json.RawMessage(`{"path":"main.go"}`)},
			}},
			{Role: RoleUser, Content: []ContentBlock{
				ToolResultBlock{ToolUseID: "t1", Name: "read_file", Content: "package main"},
			}},
		},
	}
	got := flattenChatRequest(req)
	if !strings.Contains(got, `<tool_use name="read_file">{"path":"main.go"}</tool_use>`) {
		t.Errorf("missing tool_use marker:\n%s", got)
	}
	if !strings.Contains(got, `<tool_result tool="read_file">`) || !strings.Contains(got, "package main") {
		t.Errorf("missing tool_result:\n%s", got)
	}
}

// TestFlattenChatRequest_SkipsEmptyMessagesCleanly pins the intent of
// the wroteAny tracking: if leading messages have no content (and are
// skipped), the first emitted block must not get a spurious leading
// blank line. The earlier index-based logic would have fired on i>0
// even when nothing preceded.
func TestFlattenChatRequest_SkipsEmptyMessagesCleanly(t *testing.T) {
	req := ChatRequest{
		Messages: []ProviderMessage{
			{Role: RoleUser, Content: nil}, // empty, skipped
			{Role: RoleUser, Content: []ContentBlock{TextBlock{Text: "real content"}}},
		},
	}
	got := flattenChatRequest(req)
	// The first non-empty block should start directly with <user>, not
	// a leading newline.
	if !strings.HasPrefix(got, "<user>\nreal content\n</user>\n") {
		t.Errorf("expected output to start with the <user> block, got:\n%q", got)
	}
	// And there should not be a double-blank-line between system (none
	// here) and the first emitted block.
	if strings.HasPrefix(got, "\n") {
		t.Errorf("output should not start with a blank line, got:\n%q", got)
	}
}

func TestFlattenChatRequest_DropsThinking(t *testing.T) {
	// Thinking blocks must not be passed back to claude — their signatures
	// are Anthropic-internal and invalid through the CLI. The parser
	// surfaces them to the prr UI but flattenChatRequest must not include
	// them on subsequent turns.
	req := ChatRequest{
		Messages: []ProviderMessage{
			{Role: RoleAssistant, Content: []ContentBlock{
				ThinkingBlock{Text: "internal reasoning that must not leak", Signature: "sig"},
				TextBlock{Text: "final answer"},
			}},
		},
	}
	got := flattenChatRequest(req)
	if strings.Contains(got, "internal reasoning") {
		t.Errorf("thinking text leaked into prompt:\n%s", got)
	}
	if !strings.Contains(got, "final answer") {
		t.Errorf("missing assistant text:\n%s", got)
	}
}

// ── buildArgs ───────────────────────────────────────────────────────────

func TestBuildArgs_IncludesReadOnlyEnforcement(t *testing.T) {
	c := &ClaudeCodeProvider{Model: "haiku"}
	args := strings.Join(c.buildArgs(), " ")

	mustContain := []string{
		"-p",
		"--output-format stream-json",
		"--input-format text",
		"--verbose",
		"--permission-mode dontAsk",
		"--allowed-tools",
		"--disallowed-tools",
		"Edit Write NotebookEdit",
		"--model haiku",
		"--no-session-persistence",
	}
	for _, sub := range mustContain {
		if !strings.Contains(args, sub) {
			t.Errorf("buildArgs missing %q\nfull: %s", sub, args)
		}
	}

	// Critical safety: must not allow `Bash(git *)` (which would let
	// claude run git push/commit/reset). Only specific subcommands.
	if strings.Contains(args, "Bash(git *)") {
		t.Errorf("buildArgs allows blanket Bash(git *) — destructive commands could run\nfull: %s", args)
	}

	// Same critical safety applies to gh — a blanket Bash(gh *) would
	// permit destructive operations (gh pr close/merge/edit/comment,
	// gh issue close/edit, gh auth login). Only specific read-only
	// subcommands are allowed.
	if strings.Contains(args, "Bash(gh *)") {
		t.Errorf("buildArgs allows blanket Bash(gh *) — destructive GitHub operations could run\nfull: %s", args)
	}

	// Spot-check that the read-only gh patterns we intend to allow are
	// actually in the list. If a future refactor accidentally drops
	// them, Claude Code chat loses its GitHub access path.
	mustHaveGh := []string{
		"Bash(gh pr view *)",
		"Bash(gh pr diff *)",
		"Bash(gh pr checks *)",
		"Bash(gh issue view *)",
	}
	for _, p := range mustHaveGh {
		if !strings.Contains(args, p) {
			t.Errorf("buildArgs missing read-only gh pattern %q\nfull: %s", p, args)
		}
	}

	// Spot-check that write-flavored gh patterns are NOT present.
	// These would permit closing/merging/commenting on PRs.
	mustNotHaveGh := []string{
		"Bash(gh pr close",
		"Bash(gh pr merge",
		"Bash(gh pr edit",
		"Bash(gh pr comment",
		"Bash(gh auth",
	}
	for _, p := range mustNotHaveGh {
		if strings.Contains(args, p) {
			t.Errorf("buildArgs unexpectedly allows write-capable gh pattern starting %q\nfull: %s", p, args)
		}
	}
}

// TestBuildArgs_PermissionModeEnforcesAllowlist pins the mode that makes
// claudeCodeAllowedTools mean anything. Under bypassPermissions the
// allowlist is ignored and Claude Code ran whatever it liked — a file
// chat question made it `git clone` the repo. dontAsk denies unapproved
// calls instead of prompting, so -p runs never hang on a prompt either.
func TestBuildArgs_PermissionModeEnforcesAllowlist(t *testing.T) {
	args := (&ClaudeCodeProvider{}).buildArgs()
	var modes []string
	for i, a := range args {
		if a == "--permission-mode" && i+1 < len(args) {
			modes = append(modes, args[i+1])
		}
		if a == "--dangerously-skip-permissions" || a == "bypassPermissions" {
			t.Errorf("buildArgs contains %q, which ignores the allowlist\nfull: %q", a, args)
		}
	}
	if len(modes) != 1 || modes[0] != "dontAsk" {
		t.Errorf("--permission-mode values = %q, want exactly [dontAsk]", modes)
	}
}

// TestClaudeCodeAllowedTools_GhAPIReadOnly: the native-tools prompt sends
// Claude to `gh api repos/{owner}/{repo}/pulls/<N>/comments` for inline
// review comments, so that call must be allowed — and nothing that lets
// gh api write. A trailing `*` would let -X POST / -f be appended, and
// since a mid-pattern `*` matches spaces too, the write flags must also
// be denied outright.
func TestClaudeCodeAllowedTools_GhAPIReadOnly(t *testing.T) {
	has := func(list []string, s string) bool {
		for _, p := range list {
			if p == s {
				return true
			}
		}
		return false
	}
	for _, want := range []string{
		"Bash(gh api repos/*/pulls/*/comments)",
		"Bash(gh api --paginate repos/*/pulls/*/comments)",
	} {
		if !has(claudeCodeAllowedTools, want) {
			t.Errorf("allowlist missing %q", want)
		}
	}
	for _, p := range claudeCodeAllowedTools {
		if strings.HasPrefix(p, "Bash(gh api") && strings.HasSuffix(p, "*)") {
			t.Errorf("allowlist has gh api pattern %q with a trailing wildcard: write flags could be appended", p)
		}
	}
	for _, flag := range []string{"-X", "--method", "-f", "-F", "--field", "--raw-field", "--input"} {
		if want := "Bash(gh api * " + flag + "*)"; !has(claudeCodeDisallowedTools, want) {
			t.Errorf("gh api write flag %s is not denied (want %q)", flag, want)
		}
	}
}

// TestClaudeCodeAllowedTools_CoverNativeToolsPrompt: every command shape
// prompts/tools_native.md tells Claude to run must be allowed, or under
// dontAsk the call is denied and Claude is left guessing again.
func TestClaudeCodeAllowedTools_CoverNativeToolsPrompt(t *testing.T) {
	for _, want := range []string{
		"Bash(git show *)", // git show origin/<head>:<path>
		"Bash(git diff *)", // git diff origin/<base>...origin/<head> -- <path>
		"Bash(git grep *)", // git grep <pattern> origin/<head>
		"Bash(gh pr view *)",
	} {
		found := false
		for _, p := range claudeCodeAllowedTools {
			found = found || p == want
		}
		if !found {
			t.Errorf("allowlist missing %q, which tools_native.md relies on", want)
		}
	}
}

// TestStreamChat_RunsInWorkDir: claude must run in the repo root
// (WorkDir), not wherever prr was started, so its git/gh commands see
// the PR's repository and the origin/ refs the PR context names.
func TestStreamChat_RunsInWorkDir(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(t.TempDir(), "fake-claude")
	script := "#!/bin/sh\ncat >/dev/null\nprintf '{\"type\":\"result\",\"subtype\":\"success\",\"result\":\"%s\"}\\n' \"$(pwd -P)\"\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	c := &ClaudeCodeProvider{BinaryPath: bin, WorkDir: dir}
	resp, err := c.Chat(context.Background(), ChatRequest{
		Messages: []ProviderMessage{{Role: RoleUser, Content: []ContentBlock{TextBlock{Text: "hi"}}}},
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	want, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got string
	for _, b := range resp.Content {
		if tb, ok := b.(TextBlock); ok {
			got += tb.Text
		}
	}
	if got != want {
		t.Errorf("claude ran in %q, want WorkDir %q", got, want)
	}
}

// TestNewProvider_ClaudeCodeWorkDirIsRepoRoot: the factory, the only
// place the provider is built, must wire WorkDir to the repo root.
func TestNewProvider_ClaudeCodeWorkDirIsRepoRoot(t *testing.T) {
	if !DetectClaudeCode() {
		t.Skip("claude CLI not on PATH; NewProvider refuses to build claude-code without it")
	}
	root, err := git.RepoRoot()
	if err != nil {
		t.Skipf("not in a git repo: %v", err)
	}
	p, err := NewProvider(ProviderConfig{ProviderName: "claude-code", ModelID: "haiku"})
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	if got := p.(*ClaudeCodeProvider).WorkDir; got != root {
		t.Errorf("WorkDir = %q, want repo root %q", got, root)
	}
}

// ── End-to-end: StreamChat with fake spawner ────────────────────────────

func TestStreamChat_FakeSpawner(t *testing.T) {
	c := &ClaudeCodeProvider{
		Model:      "haiku",
		BinaryPath: "/fake/claude",
		Spawner: func(ctx context.Context, args []string, stdin string) (io.ReadCloser, func() error, error) {
			// Record that the prompt reached us and the binary is the
			// configured one.
			if len(args) == 0 || args[0] != "/fake/claude" {
				t.Errorf("first arg = %q, want /fake/claude", args[0])
			}
			if !strings.Contains(stdin, "Hello") {
				t.Errorf("stdin missing prompt content: %q", stdin)
			}
			return io.NopCloser(strings.NewReader(claudeCodeFixtureSuccess)), func() error { return nil }, nil
		},
	}
	resp, err := c.Chat(context.Background(), ChatRequest{
		Messages: []ProviderMessage{
			{Role: RoleUser, Content: []ContentBlock{TextBlock{Text: "Hello"}}},
		},
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if resp.StopReason != StopEndTurn {
		t.Errorf("stop = %v, want %v", resp.StopReason, StopEndTurn)
	}
	var sawText bool
	for _, b := range resp.Content {
		if tb, ok := b.(TextBlock); ok && strings.Contains(tb.Text, "alpha bravo") {
			sawText = true
		}
	}
	if !sawText {
		t.Errorf("response content missing expected text: %+v", resp.Content)
	}
}

// TestStreamChat_WaitErrorAfterEventDone_IsLoggedNotSurfaced pins the
// behavior at claudecode.go: when the stream produced a clean EventDone
// but the subprocess later reports a non-zero exit, the consumer must
// NOT see a second terminal event (it has already moved on with the
// successful response). The error is logged for operator visibility
// but never re-fires as a ChatEvent.
//
// Why this matters (Rule 9): a regression here would surface a confusing
// EventError to consumers who already received their successful answer,
// breaking the single-terminal-event invariant the rest of the codebase
// relies on.
func TestStreamChat_WaitErrorAfterEventDone_IsLoggedNotSurfaced(t *testing.T) {
	// Redirect the standard logger to a buffer so we can assert the
	// wait error was logged.
	var logBuf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(prev)

	c := &ClaudeCodeProvider{
		Model:      "haiku",
		BinaryPath: "/fake/claude",
		Spawner: func(_ context.Context, _ []string, _ string) (io.ReadCloser, func() error, error) {
			return io.NopCloser(strings.NewReader(claudeCodeFixtureSuccess)),
				func() error { return errors.New("simulated process exit 1") },
				nil
		},
	}

	ch, err := c.StreamChat(context.Background(), ChatRequest{
		Messages: []ProviderMessage{{Role: RoleUser, Content: []ContentBlock{TextBlock{Text: "hi"}}}},
	})
	if err != nil {
		t.Fatalf("StreamChat: %v", err)
	}

	var doneCount, errorCount int
	for evt := range ch {
		switch evt.Type {
		case EventDone:
			doneCount++
		case EventError:
			errorCount++
		}
	}

	if doneCount != 1 {
		t.Errorf("EventDone count = %d, want 1", doneCount)
	}
	if errorCount != 0 {
		t.Errorf("EventError count = %d, want 0 (wait errors must not re-fire as events)", errorCount)
	}
	// Give the goroutine a moment to call wait() and log; the channel
	// close happens after the log call in StreamChat's goroutine, so by
	// the time the range loop above exits, the log should be present.
	if !strings.Contains(logBuf.String(), "simulated process exit 1") {
		t.Errorf("expected wait error in log, got: %q", logBuf.String())
	}
}

// ── spawnClaudeCode ─────────────────────────────────────────────────────

// TestSpawnClaudeCode_StartFailureReturnsError pins the failure path
// after the pipes were created: when cmd.Start fails (here, because the
// binary path doesn't exist), the function must return an error rather
// than leaking pipe descriptors or returning a half-initialized state.
// The leak fix relies on deferred conditional Close calls; if a future
// refactor breaks that, this test still catches the visible part (the
// error return).
func TestSpawnClaudeCode_StartFailureReturnsError(t *testing.T) {
	stdout, wait, err := spawnClaudeCode(
		context.Background(),
		"",
		[]string{"/nonexistent/claude-binary-for-tests"},
		"prompt",
	)
	if err == nil {
		t.Fatal("expected error for nonexistent binary, got nil")
	}
	if stdout != nil {
		t.Error("expected nil stdout on error")
	}
	if wait != nil {
		t.Error("expected nil wait on error")
	}
	if !strings.Contains(err.Error(), "claude-code") {
		t.Errorf("error %q should be tagged with claude-code prefix", err.Error())
	}
}

func TestSpawnClaudeCode_EmptyArgs(t *testing.T) {
	stdout, wait, err := spawnClaudeCode(context.Background(), "", nil, "prompt")
	if err == nil {
		t.Fatal("expected error for empty args, got nil")
	}
	if stdout != nil || wait != nil {
		t.Error("expected nil stdout/wait on error")
	}
}

// ── Capabilities & metadata ─────────────────────────────────────────────

// ── Live integration ────────────────────────────────────────────────────
//
// Requires PRR_LIVE_TESTS=1 and the `claude` CLI on PATH (logged in).
// Run with: PRR_LIVE_TESTS=1 go test ./internal/ai/ -run TestLiveClaudeCode -v

func TestLiveClaudeCode_RoundTrip(t *testing.T) {
	if os.Getenv("PRR_LIVE_TESTS") != "1" {
		t.Skip("PRR_LIVE_TESTS=1 not set, skipping live CLI test")
	}
	if !DetectClaudeCode() {
		t.Skip("claude CLI not on PATH, skipping live CLI test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	c := &ClaudeCodeProvider{Model: "haiku"}
	resp, err := c.Chat(ctx, ChatRequest{
		System: "Reply with exactly the literal token GREEN and nothing else.",
		Messages: []ProviderMessage{
			{Role: RoleUser, Content: []ContentBlock{TextBlock{Text: "Acknowledge."}}},
		},
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}

	var text strings.Builder
	for _, b := range resp.Content {
		if tb, ok := b.(TextBlock); ok {
			text.WriteString(tb.Text)
		}
	}
	if !strings.Contains(strings.ToUpper(text.String()), "GREEN") {
		t.Errorf("response %q did not contain GREEN", text.String())
	}
	if resp.Usage.OutputTokens == 0 {
		t.Error("expected non-zero output tokens in usage")
	}
}

func TestClaudeCodeProvider_Capabilities(t *testing.T) {
	c := &ClaudeCodeProvider{Model: "opus"}
	if c.Name() != "claude-code" {
		t.Errorf("Name() = %q, want claude-code", c.Name())
	}
	if c.ModelID() != "opus" {
		t.Errorf("ModelID() = %q, want opus", c.ModelID())
	}
	caps := c.Capabilities()
	if caps.MaxContextTokens != 200_000 {
		t.Errorf("MaxContextTokens = %d, want 200000", caps.MaxContextTokens)
	}
	if caps.ParallelToolCalls {
		t.Error("ParallelToolCalls should be false (claude-code drives its own loop)")
	}
}

func TestClaudeCodeProvider_EffortDefaults(t *testing.T) {
	cases := []struct {
		name      string
		model     string
		envEffort string
		wantArg   string // "" = --effort should be absent
	}{
		{"sonnet default → low", "claude-sonnet-4-6", "", "low"},
		{"sonnet alias → low", "sonnet", "", "low"},
		{"sonnet uppercase still triggers default", "Claude-Sonnet-4-6", "", "low"},
		{"opus default → medium", "claude-opus-4-8", "", "medium"},
		{"opus alias → medium", "opus", "", "medium"},
		{"opus uppercase still triggers default", "Claude-Opus-4-8", "", "medium"},
		{"haiku → no default effort", "claude-haiku-4-5", "", ""},
		{"env override beats sonnet default", "claude-sonnet-4-6", "high", "high"},
		{"env override beats opus default", "claude-opus-4-8", "max", "max"},
		{"invalid env value is ignored, default applies", "claude-opus-4-8", "hard", "medium"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PRR_CLAUDE_EFFORT", tc.envEffort)
			c := &ClaudeCodeProvider{Model: tc.model}
			args := c.buildArgs()
			gotEffort := extractFlagValue(args, "--effort")
			if gotEffort != tc.wantArg {
				t.Errorf("for model=%q env=%q: got --effort %q, want %q",
					tc.model, tc.envEffort, gotEffort, tc.wantArg)
			}
		})
	}
}

// The Effort field sits between the env override and the per-model
// default, so all three tiers need pinning down.
func TestClaudeCode_EffortFieldPrecedence(t *testing.T) {
	cases := []struct {
		name      string
		model     string
		field     string
		envEffort string
		want      string
	}{
		{"field beats opus default", "claude-opus-4-8", "low", "", "low"},
		{"field beats sonnet default", "claude-sonnet-4-6", "xhigh", "", "xhigh"},
		{"field applies where no default exists", "claude-haiku-4-5", "medium", "", "medium"},
		{"env beats field", "claude-opus-4-8", "low", "max", "max"},
		{"invalid env falls back to field, not default", "claude-opus-4-8", "low", "nope", "low"},
		{"empty field keeps the model default", "claude-opus-4-8", "", "", "medium"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PRR_CLAUDE_EFFORT", tc.envEffort)
			c := &ClaudeCodeProvider{Model: tc.model, Effort: tc.field}
			if got := extractFlagValue(c.buildArgs(), "--effort"); got != tc.want {
				t.Errorf("--effort = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNewProvider_RejectsInvalidClaudeCodeEffort(t *testing.T) {
	if !DetectClaudeCode() {
		t.Skip("claude binary not on PATH")
	}
	_, err := NewProvider(ProviderConfig{
		ProviderName: "claude-code",
		ModelID:      "claude-opus-5",
		Effort:       "extreme",
	})
	if err == nil {
		t.Fatal("expected an error for an invalid effort level")
	}
	if !strings.Contains(err.Error(), "invalid effort") {
		t.Errorf("error should name the problem; got %v", err)
	}
}

// extractFlagValue returns the argument that follows the named flag, or ""
// if the flag is absent.
func extractFlagValue(args []string, flag string) string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// ── Turn cap (--max-turns) ──────────────────────────────────────────────

// The cap only appears when set. An unset MaxTurns must NOT emit the
// flag — passing "--max-turns 0" to the CLI would be a different thing
// (a zero-turn run) than omitting it.
func TestClaudeCode_MaxTurnsFlag(t *testing.T) {
	cases := []struct {
		name     string
		maxTurns int
		want     string
	}{
		{"unset emits no flag", 0, ""},
		{"set emits the value", 30, "30"},
		{"negative emits no flag", -1, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &ClaudeCodeProvider{Model: "claude-opus-5", MaxTurns: tc.maxTurns}
			if got := extractFlagValue(c.buildArgs(), "--max-turns"); got != tc.want {
				t.Errorf("--max-turns = %q, want %q", got, tc.want)
			}
		})
	}
}

// ResolveMaxTurns is what maps config to the field, and the
// zero-vs-uncapped distinction is the whole point of it: 0 means "the
// user said nothing, apply our default", -1 means "the user asked for
// no cap". Collapsing those would silently ignore an opt-out.
func TestResolveMaxTurns(t *testing.T) {
	cases := []struct {
		name       string
		configured int
		fallback   int
		want       int
	}{
		{"unset takes the fallback", 0, 30, 30},
		{"explicit value wins", 12, 30, 12},
		{"uncapped disables the cap", MaxTurnsUncapped, 30, 0},
		{"other negatives are not an opt-out", -7, 30, 30},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResolveMaxTurns(tc.configured, tc.fallback); got != tc.want {
				t.Errorf("ResolveMaxTurns(%d, %d) = %d, want %d",
					tc.configured, tc.fallback, got, tc.want)
			}
		})
	}
}

func TestIsMaxTurnsSubtype(t *testing.T) {
	truthy := []string{"error_max_turns", "ERROR_MAX_TURNS", "max_turns"}
	for _, s := range truthy {
		if !isMaxTurnsSubtype(s) {
			t.Errorf("isMaxTurnsSubtype(%q) = false, want true", s)
		}
	}
	falsy := []string{"", "success", "error_during_execution", "maxturns"}
	for _, s := range falsy {
		if isMaxTurnsSubtype(s) {
			t.Errorf("isMaxTurnsSubtype(%q) = true, want false", s)
		}
	}
}

// A turn-limit stop must keep the partial answer and report it as
// StopMaxTurns with TruncatedCalls set. Treating it as an error would
// discard usable work and trigger a pointless retry; treating it as
// StopEndTurn would pass a cut-short investigation off as a conclusion,
// which is the failure mode the cap could otherwise introduce.
func TestParseClaudeCodeStream_MaxTurnsKeepsPartialAndMarksTruncated(t *testing.T) {
	lines := strings.Join([]string{
		`{"type":"assistant","message":{"content":[{"type":"text","text":"partial finding"}]}}`,
		`{"type":"result","subtype":"error_max_turns","is_error":true,"usage":{"input_tokens":10,"output_tokens":5}}`,
	}, "\n")

	var done *ChatResponse
	var gotErr error
	var text strings.Builder
	for ev := range streamEvents(t, lines) {
		switch ev.Type {
		case EventText:
			text.WriteString(ev.Text)
		case EventDone:
			done = ev.Response
		case EventError:
			gotErr = ev.Err
		}
	}

	if gotErr != nil {
		t.Fatalf("turn-limit stop must not surface as an error, got: %v", gotErr)
	}
	if done == nil {
		t.Fatal("no Done event emitted")
	}
	if done.StopReason != StopMaxTurns {
		t.Errorf("StopReason = %q, want %q", done.StopReason, StopMaxTurns)
	}
	if done.Usage.TruncatedCalls != 1 {
		t.Errorf("TruncatedCalls = %d, want 1", done.Usage.TruncatedCalls)
	}
	if !strings.Contains(text.String(), "partial finding") {
		t.Errorf("partial text was discarded, got %q", text.String())
	}
}

// A genuine error subtype must still be an error — the max-turns branch
// sits in front of the IsError check, so it could shadow it.
func TestParseClaudeCodeStream_RealErrorStillErrors(t *testing.T) {
	lines := `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"boom"}`
	sawErr := false
	for ev := range streamEvents(t, lines) {
		if ev.Type == EventError {
			sawErr = true
		}
	}
	if !sawErr {
		t.Error("a non-turn-limit error subtype must still surface as EventError")
	}
}

// streamEvents runs the parser over a JSON-lines fixture and returns a
// closed channel of the events it emitted. Mirrors the buffered-channel
// idiom the older tests in this file use, in one place.
func streamEvents(t *testing.T, lines string) <-chan ChatEvent {
	t.Helper()
	ch := make(chan ChatEvent, 32)
	parseClaudeCodeStream(context.Background(), strings.NewReader(lines), ch)
	close(ch)
	return ch
}

// The settings blob is hand-written JSON in a const, so pin that it is
// actually valid and carries the key it exists for. A malformed value
// would make every claude invocation fail at startup.
func TestClaudeCode_SettingsFlag(t *testing.T) {
	c := &ClaudeCodeProvider{Model: "claude-opus-5"}
	got := extractFlagValue(c.buildArgs(), "--settings")
	if got == "" {
		t.Fatalf("buildArgs did not pass --settings\nfull: %s", strings.Join(c.buildArgs(), " "))
	}

	var parsed map[string]any
	if err := json.Unmarshal([]byte(got), &parsed); err != nil {
		t.Fatalf("--settings is not valid JSON (%v): %s", err, got)
	}
	if parsed["outputStyle"] != "Concise" {
		t.Errorf("outputStyle = %v, want Concise", parsed["outputStyle"])
	}

	// verbose must NOT be pinned here — the explicit --verbose flag is
	// required for stream-json and overrides config either way.
	if _, ok := parsed["verbose"]; ok {
		t.Error("--settings pins verbose; the --verbose flag already governs it")
	}
}
