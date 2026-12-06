package ai

import (
	_ "embed"
	"strings"
)

// All prompts are embedded from prompts/*.md. Do not hardcode multi-line
// prompts in Go source — edit the markdown files instead.

// toolsBlock is the canonical "Tools available" section injected into
// any prompt containing the {{TOOLS}} placeholder when the provider
// drives prr's tool loop. Providers that run their own internal tool
// loop (e.g. Claude Code) get nativeToolsBlock instead. See ResolveTools.
//
//go:embed prompts/tools.md
var toolsBlock string

// nativeToolsBlock replaces {{TOOLS}} for providers that run their own
// tool loop. They have no prr tools, only their native ones, and their
// working directory is the local checkout, which may be on another
// branch than the PR: without being told the PR lives at the
// `origin/...` refs from the PR context, Claude Code went looking for
// the code elsewhere and cloned the repo. Kept short: it is resent on
// every call.
//
//go:embed prompts/tools_native.md
var nativeToolsBlock string

// toolsPlaceholder marks where the canonical tool listing goes in each
// prompt. Must appear on its own line — the surrounding heading and
// intro line live inside tools.md, not in the consuming prompts.
const toolsPlaceholder = "{{TOOLS}}"

// ResolveTools substitutes {{TOOLS}} in a prompt: the canonical prr
// tool block for providers that drive prr's tool loop, the native-tools
// block for providers that run their own.
//
// Idempotent — calling on an already-resolved string is a no-op
// (no placeholders left to substitute).
func ResolveTools(raw string, p Provider) string {
	if p == nil || !p.Capabilities().RunsOwnToolLoop {
		return strings.ReplaceAll(raw, toolsPlaceholder, strings.TrimRight(toolsBlock, "\n"))
	}
	return strings.ReplaceAll(raw, toolsPlaceholder, strings.TrimRight(nativeToolsBlock, "\n"))
}

// ResolveToolsForClient resolves {{TOOLS}} against the client's
// underlying provider. For *Agent clients this matches what
// Agent.ChatStream does internally; other Client types pass through
// unchanged.
//
// Call this at the same site that invokes client.ChatStream when you
// also need to hand the resolved prompt to a debug hook. Agent's
// internal resolve mutates only a local copy of its parameter — the
// caller's variable retains the placeholder unless explicitly resolved
// here, which is why --debug output was showing literal "{{TOOLS}}".
func ResolveToolsForClient(client Client, systemPrompt string) string {
	if a, ok := client.(*Agent); ok {
		return ResolveTools(systemPrompt, a.provider)
	}
	return systemPrompt
}

// ReviewFilePrompt is the system prompt used when reviewing a single file's diff.
//
//go:embed prompts/review_file.md
var ReviewFilePrompt string

// ReviewBatchPrompt is the system prompt for reviewing a batch of files
// during multi-pass PR review. Phase 1: RECALL mode — report everything.
//
//go:embed prompts/review_batch.md
var ReviewBatchPrompt string

// ReviewSynthesisPrompt is the system prompt for the final synthesis pass.
// Phase 2: FILTER mode — verify, deduplicate, prioritize.
// Output is structured JSON matching ReviewOutput schema.
//
//go:embed prompts/review_synthesis.md
var ReviewSynthesisPrompt string

// ChatPrompt is the system prompt for general follow-up questions.
//
//go:embed prompts/chat.md
var ChatPrompt string

// ChatFilePrompt is appended to ChatPrompt for questions typed in a
// file's chat, so they get answers rather than a review.
//
//go:embed prompts/chat_file.md
var ChatFilePrompt string

// ReviewIndividualPrompt is the base system prompt for individual AOI deep review.
// Composed with mode preamble, project context, AOI details, and categories at runtime.
// Contains a {{REVIEW_COMMON}} placeholder for the shared defenses /
// trace / severity sections — substituted at build time by
// review.BuildIndividualPrompt.
//
//go:embed prompts/review_individual.md
var ReviewIndividualPrompt string

// ReviewGroupedPrompt is the base system prompt for grouped subcategory review.
// Composed with mode preamble, project context, AOI list, and categories at runtime.
// Contains a {{REVIEW_COMMON}} placeholder for the shared defenses /
// trace / severity sections — substituted at build time by
// review.BuildGroupedPrompt.
//
//go:embed prompts/review_grouped.md
var ReviewGroupedPrompt string

// ReviewCommonPrompt is the shared sections used by both individual
// and grouped deep-review prompts: defenses_checked vocabulary,
// end-to-end trace requirements, and severity calibration anchors.
// Substituted into {{REVIEW_COMMON}} placeholders at prompt-build time.
//
//go:embed prompts/review_common.md
var ReviewCommonPrompt string

// AuditSynthesisPrompt is the system prompt for Phase 4 audit synthesis.
// It instructs the LLM to produce a structured executive summary from findings.
//
//go:embed prompts/audit_synthesis.md
var AuditSynthesisPrompt string

// RecheckPrompt is the system prompt for the all-in-one finding
// recheck phase. Retained for backward compatibility and for any
// callers that want a single-shot recheck; the modern pipeline uses
// the split RecheckConsolidatePrompt + RecheckDismissPrompt below.
//
//go:embed prompts/recheck.md
var RecheckPrompt string

// RecheckConsolidatePrompt is the first pass of the split recheck
// pipeline. Cross-file consolidation only — no dismissal, no
// modification of individual findings. Runs on the full candidate
// set so it can see patterns BEFORE per-file dismissal erases their
// members.
//
//go:embed prompts/recheck_consolidate.md
var RecheckConsolidatePrompt string

// RecheckDismissPrompt is the second pass of the split recheck
// pipeline. Per-file dismissal, dedup, severity adjustment, and
// description refinement. Runs after consolidation, so by the time
// it sees a finding the cross-file pattern check is done.
//
//go:embed prompts/recheck_dismiss.md
var RecheckDismissPrompt string
