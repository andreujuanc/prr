package ai

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeCopilotScript stands in for the `copilot` binary. It records its
// argv (one per line) and stdin, writes $FAKE_USAGE to the path given
// after --usage-output-file, prints $FAKE_STDOUT and exits $FAKE_EXIT.
const fakeCopilotScript = `#!/bin/sh
dir=$(dirname "$0")
: > "$dir/args"
usage=""
prev=""
for a in "$@"; do
  printf '%s\n' "$a" >> "$dir/args"
  if [ "$prev" = "--usage-output-file" ]; then usage="$a"; fi
  prev="$a"
done
cat > "$dir/stdin"
if [ -n "$usage" ] && [ -n "$FAKE_USAGE" ]; then printf '%s' "$FAKE_USAGE" > "$usage"; fi
printf '%s' "$FAKE_STDOUT"
if [ -n "$FAKE_STDERR" ]; then printf '%s' "$FAKE_STDERR" >&2; fi
if [ -n "$FAKE_SLEEP" ]; then exec sleep "$FAKE_SLEEP"; fi
exit "${FAKE_EXIT:-0}"
`

// newFakeCopilot installs the fake binary as `copilot` in a temp dir on
// PATH and returns a provider pointed at it.
func newFakeCopilot(t *testing.T, stdout, usage string, exit string) (*CopilotCLIProvider, string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "copilot")
	if err := os.WriteFile(bin, []byte(fakeCopilotScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_STDOUT", stdout)
	t.Setenv("FAKE_USAGE", usage)
	t.Setenv("FAKE_EXIT", exit)
	t.Setenv("FAKE_STDERR", "")
	t.Setenv("FAKE_SLEEP", "")
	return &CopilotCLIProvider{Model: "gpt-6.2-sol", Effort: "medium", BinaryPath: bin}, dir
}

// copilotFixture is a trimmed JSONL run: a narration message that
// requests a tool (not part of the answer), a sub-agent message (not
// part of the answer), then the final answer with reasoning.
const copilotFixture = `{"type":"session.start","data":{"sessionId":"s1"}}
{"type":"user.message","data":{"content":"review this"}}
{"type":"assistant.message","data":{"messageId":"m1","content":"Let me read the file.","toolRequests":[{"toolCallId":"t1","name":"view"}]}}
{"type":"tool.execution_complete","data":{"toolCallId":"t1"}}
{"type":"assistant.message","agentId":"sub-1","data":{"messageId":"m2","content":"sub-agent chatter"}}
{"type":"assistant.message","data":{"messageId":"m3","content":"FINDING: nil deref in foo.go:12","reasoningText":"checked callers"}}
not json — e.g. a stray status line
{"type":"result","sessionId":"s1","exitCode":0,"usage":{"premiumRequests":1}}
`

const copilotUsageFixture = `{"totalPremiumRequestCost":1,"totalNanoAiu":5230000000,
"modelMetrics":{
 "gpt-6.2-sol":{"requests":{"count":3,"cost":1},"usage":{"inputTokens":30000,"outputTokens":900,"cacheReadTokens":20000,"cacheWriteTokens":4000,"reasoningTokens":300}},
 "gpt-6.1-sol":{"requests":{"count":1,"cost":0},"usage":{"inputTokens":1000,"outputTokens":100,"cacheReadTokens":0,"cacheWriteTokens":0}}
}}`

func chatOnce(t *testing.T, p *CopilotCLIProvider) (*ChatResponse, error) {
	t.Helper()
	return p.Chat(context.Background(), ChatRequest{
		System: "STATIC SYSTEM PROMPT",
		Messages: []ProviderMessage{
			{Role: RoleUser, Content: []ContentBlock{TextBlock{Text: "DYNAMIC DIFF"}}},
		},
	})
}

func TestCopilotCLI_SuccessParsesAnswerAndUsage(t *testing.T) {
	p, dir := newFakeCopilot(t, copilotFixture, copilotUsageFixture, "0")
	resp, err := chatOnce(t, p)
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}

	var texts, thinking []string
	for _, b := range resp.Content {
		switch v := b.(type) {
		case TextBlock:
			texts = append(texts, v.Text)
		case ThinkingBlock:
			thinking = append(thinking, v.Text)
		}
	}
	// Narration that requested tools and sub-agent output must not leak
	// into the answer prr parses findings from.
	if want := []string{"FINDING: nil deref in foo.go:12"}; !slices.Equal(texts, want) {
		t.Errorf("text blocks = %q, want %q", texts, want)
	}
	if want := []string{"checked callers"}; !slices.Equal(thinking, want) {
		t.Errorf("thinking blocks = %q, want %q", thinking, want)
	}

	// Usage follows prr's convention: InputTokens = uncached + cache
	// writes, cache reads in CacheHits, summed over all models.
	u := resp.Usage
	if u.InputTokens != (30000-20000)+1000 || u.CacheHits != 20000 || u.OutputTokens != 1000 {
		t.Errorf("usage = %+v, want in=11000 cache=20000 out=1000", u)
	}
	if u.AICredits < 5.2299 || u.AICredits > 5.2301 {
		t.Errorf("AICredits = %v, want 5.23", u.AICredits)
	}

	// The prompt travels on stdin (argv is capped at 128 KiB per string),
	// static system part first so the prefix is cacheable.
	stdin, _ := os.ReadFile(filepath.Join(dir, "stdin"))
	sys, diff := strings.Index(string(stdin), "STATIC SYSTEM PROMPT"), strings.Index(string(stdin), "DYNAMIC DIFF")
	if sys < 0 || diff < 0 || sys > diff {
		t.Errorf("stdin should hold the system prompt before the dynamic content, got %q", stdin)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "args"))
	if strings.Contains(string(args), "DYNAMIC DIFF") || slices.Contains(strings.Split(string(args), "\n"), "-p") {
		t.Errorf("prompt must not be passed as an argument, args:\n%s", args)
	}
}

func TestCopilotCLI_ArgsAreLeanAndReadOnly(t *testing.T) {
	p := &CopilotCLIProvider{Model: "gpt-6.2-sol", Effort: "low", MaxAICredits: 40}
	args := p.buildArgs("/tmp/u.json")
	joined := strings.Join(args, " ")

	for _, want := range []string{
		"--output-format json",
		"--no-auto-update",
		"--no-custom-instructions",
		"--disable-builtin-mcps",
		"--no-ask-user",
		"--available-tools view grep rg glob bash --allow-tool",
		"shell(git log)",
		"--deny-tool write",
		"--secret-env-vars COPILOT_GITHUB_TOKEN GH_TOKEN GITHUB_TOKEN",
		"--usage-output-file /tmp/u.json",
		"--model gpt-6.2-sol",
		"--reasoning-effort low",
		"--max-ai-credits 40",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("args missing %q:\n%s", want, joined)
		}
	}
	// Tools that write, fetch, or spawn sub-agents must not be offered,
	// and shell access must stay limited to read-only rules.
	for _, banned := range []string{"--allow-all", "--yolo", "web_fetch", "shell(git push)", "shell(git:*)", "--allow-all-tools"} {
		if strings.Contains(joined, banned) {
			t.Errorf("args must not contain %q:\n%s", banned, joined)
		}
	}

	// Identical inputs give identical flags: the CLI's system prompt and
	// tool set are a stable, cacheable prefix across calls.
	if again := strings.Join(p.buildArgs("/tmp/u.json"), " "); again != joined {
		t.Errorf("args not deterministic:\n%s\n%s", joined, again)
	}

	// Unset effort / cap: no flag, so the model default and no cap apply.
	bare := strings.Join((&CopilotCLIProvider{Model: "m"}).buildArgs("/u"), " ")
	if strings.Contains(bare, "--reasoning-effort") || strings.Contains(bare, "--max-ai-credits") {
		t.Errorf("unset effort/cap should add no flag: %s", bare)
	}
}

func TestCopilotCLI_NonZeroExitIsError(t *testing.T) {
	p, _ := newFakeCopilot(t, `{"type":"result","exitCode":1}`+"\n", "", "1")
	t.Setenv("FAKE_STDERR", "Error: No authentication information found.")
	_, err := chatOnce(t, p)
	if err == nil {
		t.Fatal("expected error for non-zero exit")
	}
	if !strings.Contains(err.Error(), "No authentication information found") {
		t.Errorf("error should carry stderr, got %v", err)
	}
}

// A session.error (quota, AI-credit cap, policy) fails the call even if
// some text came first: a cut-off review must not read as complete.
func TestCopilotCLI_SessionErrorIsError(t *testing.T) {
	out := `{"type":"assistant.message","data":{"content":"partial"}}
{"type":"session.error","data":{"errorType":"session_limits","errorCode":"ai_credit_soft_cap_exhausted","message":"AI credit limit reached"}}
{"type":"result","exitCode":0}
`
	p, _ := newFakeCopilot(t, out, copilotUsageFixture, "0")
	_, err := chatOnce(t, p)
	if err == nil || !strings.Contains(err.Error(), "AI credit limit reached") {
		t.Fatalf("expected session error, got %v", err)
	}
}

// Exit 0 without an answer is an error, not an empty "no findings" reply.
func TestCopilotCLI_NoAnswerIsError(t *testing.T) {
	p, _ := newFakeCopilot(t, `{"type":"result","exitCode":0}`+"\n", "", "0")
	if _, err := chatOnce(t, p); err == nil {
		t.Fatal("expected error when the CLI produced no assistant message")
	}
}

// Cancelling the request stops the CLI and reports the cancellation
// instead of whatever partial answer was printed.
func TestCopilotCLI_ContextCancel(t *testing.T) {
	p, _ := newFakeCopilot(t, copilotFixture, copilotUsageFixture, "0")
	t.Setenv("FAKE_SLEEP", "30")
	ctx, cancel := context.WithCancel(context.Background())
	ch, err := p.StreamChat(ctx, ChatRequest{Messages: []ProviderMessage{{Role: RoleUser, Content: []ContentBlock{TextBlock{Text: "x"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	start := time.Now()
	var last ChatEvent
	for evt := range ch {
		last = evt
	}
	if last.Type != EventError || !errors.Is(last.Err, context.Canceled) {
		t.Errorf("last event = %+v, want context.Canceled error", last)
	}
	if time.Since(start) > 10*time.Second {
		t.Errorf("cancel took %v", time.Since(start))
	}
}

// Missing usage is an accounting gap, not a failed review.
func TestCopilotCLI_MissingUsageStillSucceeds(t *testing.T) {
	p, _ := newFakeCopilot(t, copilotFixture, "", "0")
	resp, err := chatOnce(t, p)
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if resp.Usage != (TokenUsage{}) {
		t.Errorf("usage = %+v, want zero", resp.Usage)
	}
}

// Bad effort / credit cap values fail when the client is built, not
// minutes into a review when the CLI rejects them.
func TestNewProvider_CopilotCLIValidation(t *testing.T) {
	if _, err := NewProvider(ProviderConfig{ProviderName: "copilot-cli", ModelID: "m", Effort: "ultra"}); err == nil || !strings.Contains(err.Error(), "invalid effort") {
		t.Errorf("expected invalid effort error, got %v", err)
	}
	if _, err := NewProvider(ProviderConfig{ProviderName: "copilot-cli", ModelID: "m", MaxAICredits: 5}); err == nil || !strings.Contains(err.Error(), "minimum") {
		t.Errorf("expected max_ai_credits minimum error, got %v", err)
	}
}

func TestValidCopilotCLIEffort(t *testing.T) {
	for _, ok := range []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"} {
		if !ValidCopilotCLIEffort(ok) {
			t.Errorf("%q should be valid", ok)
		}
	}
	for _, bad := range []string{"", "ultra", "LOW"} {
		if ValidCopilotCLIEffort(bad) {
			t.Errorf("%q should be invalid", bad)
		}
	}
}
