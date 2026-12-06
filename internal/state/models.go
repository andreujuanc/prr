package state

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
)

// ReviewStatus represents the current review state of a file
type ReviewStatus string

const (
	StatusUnreviewed ReviewStatus = "unreviewed"
	StatusReviewed   ReviewStatus = "reviewed"
	StatusModified   ReviewStatus = "modified" // Represents a file that was reviewed but has new changes
)

// Message represents a single chat message in an AI conversation
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
	// Display, when set, is what the chat shows instead of Content,
	// e.g. "Review this file" for a review prompt that carries the
	// whole diff. Content is still what the AI gets, on every turn.
	Display string `json:"display,omitempty"`
}

// Shown returns the text the chat shows for the message.
func (m Message) Shown() string {
	if m.Display != "" {
		return m.Display
	}
	return m.Content
}

// ── Structured review output ────────────────────────────────────────────

// ReviewOutput is the structured JSON output from a PR review.
// Both single-pass and multi-pass synthesis produce this format.
type ReviewOutput struct {
	Summary            string          `json:"summary"`
	Verdict            string          `json:"verdict"` // "approve", "request_changes", "comment"
	Findings           []ReviewFinding `json:"findings"`
	MissingTests       []string        `json:"missing_tests"`
	QuestionsForAuthor []string        `json:"questions_for_author"`

	// Coverage is the per-file breakdown of what was reviewed and
	// what wasn't — stamped deterministically by the pipeline after
	// synthesis runs, not authored by the LLM. Nil when the pipeline
	// chose not to compute it (e.g. no AOI report available).
	Coverage *ReviewCoverage `json:"coverage,omitempty"`
}

// FileCoverage records what happened to one file's AOIs in Phase 3.
// Surfacing dismissed-with-confidence as well as findings lets
// downstream consumers tell "reviewed clean" from "never looked".
type FileCoverage struct {
	File               string `json:"file"`
	AOIsScanned        int    `json:"aois_scanned"`
	Findings           int    `json:"findings"`
	Dismissals         int    `json:"dismissals"`
	Failed             int    `json:"failed,omitempty"`
	AvgDismissConf     int    `json:"avg_dismiss_confidence,omitempty"`
	MaxFindingSeverity string `json:"max_finding_severity,omitempty"`
}

// ReviewCoverage is the per-run coverage view across all files in
// the PR / audit scope. Sums and lists are computed once at the end
// of the pipeline; values never change after stamping.
type ReviewCoverage struct {
	Files         []FileCoverage `json:"files"`
	FilesInScope  int            `json:"files_in_scope"`
	FilesWithAOIs int            `json:"files_with_aois"`
	FilesReviewed int            `json:"files_reviewed"`
	// OrphanFiles are in-scope files that produced zero AOIs. The
	// most actionable signal in the coverage view: differentiates
	// "AOI scanner skipped this" from "AOIs all came back clean".
	OrphanFiles []string `json:"orphan_files,omitempty"`
	// SkippedFiles are in-scope files that the pipeline did not send
	// to any review call. Populated when the user opts into
	// --review-mode=aoi-only and one or more files had no AOIs.
	// Different from OrphanFiles (which means "AOIs not generated
	// for this file"): SkippedFiles is the user-chosen consequence
	// of the review-mode flag, not a quirk of the scanner.
	SkippedFiles []string `json:"skipped_files,omitempty"`
}

// ReviewFinding is a single finding from the structured review.
type ReviewFinding struct {
	Severity string `json:"severity"` // "critical", "high", "medium", "low", "nit"

	// Confidence is the legacy string band ("high"|"medium"|"low") kept
	// for backward compatibility with cached state and older prompts.
	// New code should read ConfidenceScore; render via ConfidenceBand().
	Confidence string `json:"confidence,omitempty"`

	// ConfidenceScore is the 0-100 certainty that the finding is real,
	// independent of its severity. Severity = "how bad if real";
	// ConfidenceScore = "how sure I am it's real". 0 means unknown
	// (e.g., a finding loaded from legacy state that only had the
	// string band).
	ConfidenceScore int `json:"confidence_score,omitempty"`

	// ConfidenceReasoning is a short one-line justification for the
	// score. Concrete signals like "missing-trace" or
	// "defenses-not-checked" are appended by downstream validators
	// (see commits 4 + 5 in the audit-quality plan).
	ConfidenceReasoning string `json:"confidence_reasoning,omitempty"`

	Category   Category `json:"category"`
	File       string   `json:"file"`
	Line       int      `json:"line"`
	Title      string   `json:"title"`
	Detail     string   `json:"detail"`
	Suggestion string   `json:"suggestion,omitempty"`
	CWE        string   `json:"cwe,omitempty"`      // e.g. "CWE-89" — populated for security findings
	Resolved   bool     `json:"resolved,omitempty"` // user-toggled or auto-resolved by task completion

	// SourceIDs lists the deep-finding IDs (e.g. "F-001", "F-007") this
	// synthesis finding derives from. One synthesis finding can cite
	// multiple deep findings when synthesis consolidates a systemic
	// pattern across files. Consumers should dereference these against
	// the top-level `deep_findings` list for evidence / trigger / per-
	// site file:line ranges — synthesis findings keep only a single
	// representative file/line and a short narrative.
	//
	// Empty/omitted when synthesis ran without deep findings as input
	// (single-pass review path).
	SourceIDs []string `json:"source_ids,omitempty"`

	// Revalidation — populated by the security revalidation pass (Phase 4).
	Revalidation *FindingRevalidation `json:"revalidation,omitempty"`
}

// RuntimeModel captures the codebase's runtime shape so Phase 3 review
// can ground findings in the project's actual entry points, validation
// sites, and error-handling discipline. Produced once per audit by
// Phase 0.5 and injected verbatim into every Phase 3 prompt.
//
// The fields are intentionally narrow and prose-based — they encode
// the same answers a senior engineer would give a new hire on their
// first day. Downstream review prompts reference these answers when
// judging whether a finding traces through the runtime model or
// contradicts it.
type RuntimeModel struct {
	// AuthModel describes who guards what — gateway authorizers,
	// middleware, in-handler checks. 1-2 sentences.
	AuthModel string `json:"auth_model,omitempty"`

	// ValidationSites lists where user/network input gets validated
	// before reaching business logic. Short strings, one per layer
	// or location.
	ValidationSites []string `json:"validation_sites,omitempty"`

	// EntryPoints enumerates the externally-reachable surfaces. Each
	// entry classifies its kind, retry model, batching model, and
	// where validation happens. Empty list means "no entry points
	// identified" (could be a library/CLI-only repo).
	EntryPoints []RuntimeEntryPoint `json:"entry_points,omitempty"`

	// ResultDiscipline describes how errors propagate — Result types,
	// exception handling, error wrapping, sentinel values. One line.
	ResultDiscipline string `json:"result_discipline,omitempty"`

	// Invariants lists the load-bearing assumptions the codebase
	// relies on but doesn't necessarily enforce in every call site
	// (e.g., "all IDs are UUID v4", "amounts are stored in minor
	// units", "the inbox table is append-only"). Short statements.
	Invariants []string `json:"invariants,omitempty"`
}

// RuntimeEntryPoint describes one externally-reachable surface.
type RuntimeEntryPoint struct {
	// Kind classifies the surface: "http", "queue", "scheduled",
	// "cli", "rpc", "webhook", "other".
	Kind string `json:"kind"`

	// File is an optional path to a representative example of this
	// entry-point kind (e.g. "internal/api/handlers/routes.go").
	// Populated when one identifiable file exemplifies the kind;
	// omitted when the surface is spread across many files with no
	// single anchor. Used by Phase 3 prompts as a concrete reference
	// when classifying boundaries.
	File string `json:"file,omitempty"`

	// Symbol is an optional function/route/handler name within File
	// (e.g. "registerAdminRoutes"). Pairs with File. Omitted when
	// File is empty or when no specific symbol stands out.
	Symbol string `json:"symbol,omitempty"`

	// RetryModel describes who retries on failure and what triggers
	// retry (e.g., "API Gateway does not retry — caller's job",
	// "SNS retries with exponential backoff per record").
	RetryModel string `json:"retry_model,omitempty"`

	// BatchModel describes batching: single-record vs. batched, and
	// whether one bad record fails the batch.
	BatchModel string `json:"batch_model,omitempty"`

	// ValidationAt is one of "boundary", "handler", "both", "none".
	// Where in the call chain inputs get validated.
	ValidationAt string `json:"validation_at,omitempty"`
}

// SiteRef is one call site in a Systemic / consolidated finding. It
// names the specific file (and optionally line range + caller
// symbol) where the cross-file pattern manifests. The consolidator
// prompt asks for at least three distinct sites before allowing a
// "Systemic:" title — a heuristic the validator enforces.
type SiteRef struct {
	File   string `json:"file"`
	Lines  string `json:"lines,omitempty"`
	Symbol string `json:"symbol,omitempty"` // calling function/handler when identifiable
}

// SiblingDeviation captures a "1 of N doesn't follow the pattern"
// observation produced by Phase 2.5 sibling clustering. The pattern
// field is a one-line description ("9 of 11 admin POSTs call
// guardAdmin()") and SiblingIDs lists the AOI ids that DO follow the
// pattern (the conforming siblings), so a reviewer can compare the
// deviant against them.
//
// Carried verbatim from the AreaOfInterest into the DeepFinding so
// the audit report can render the deviation alongside the finding.
type SiblingDeviation struct {
	Pattern    string   `json:"pattern"`
	SiblingIDs []string `json:"sibling_ids,omitempty"`
}

// Boundary is one concrete externally-reachable surface located in a
// specific file. It is the persisted output of Phase 1.5 (boundary
// discovery). Each boundary seeds 1-3 defense-coverage AOIs for
// Phase 3 so the audit can guarantee at least one review pass at
// every boundary regardless of what the AOI scanner caught on its
// own.
//
// Boundary differs from RuntimeEntryPoint: RuntimeEntryPoint
// describes the codebase's *classes* of entry points abstractly
// ("HTTP routes use schema validation at the boundary"); Boundary
// names a specific surface at a specific path so review can be
// targeted.
type Boundary struct {
	// Kind matches RuntimeEntryPoint.Kind. One of: "http", "queue",
	// "scheduled", "cli", "rpc", "webhook", "other".
	Kind string `json:"kind"`

	// File is the path holding the boundary declaration (e.g. the
	// route file, queue subscription, scheduled job).
	File string `json:"file"`

	// Lines is the optional line range hint within File. Best-effort
	// from the LLM's read of the file header.
	Lines string `json:"lines,omitempty"`

	// Symbol is the boundary's identifier (route name, handler
	// function, subscription topic) when one is identifiable. Used
	// to anchor the synthesized AOIs to specific code.
	Symbol string `json:"symbol,omitempty"`

	// Description is a one-line free-form explanation: "POST
	// /admin/users — admin creation handler", "SNS subscription to
	// payment-events topic", "scheduled daily reconciliation".
	Description string `json:"description"`
}

// IsZero reports whether the model carries no information.
func (m *RuntimeModel) IsZero() bool {
	if m == nil {
		return true
	}
	return m.AuthModel == "" &&
		len(m.ValidationSites) == 0 &&
		len(m.EntryPoints) == 0 &&
		m.ResultDiscipline == "" &&
		len(m.Invariants) == 0
}

// Render formats the model for injection into a Phase 3 prompt under a
// `## Runtime Model` section. Returns the empty string when the model
// is zero so callers can skip the section entirely.
//
// The output is compact (well under 1KB on a typical repo) so it
// doesn't crowd out the rest of the prompt. Each field gets a labeled
// line; empty fields are omitted.
func (m *RuntimeModel) Render() string {
	if m.IsZero() {
		return ""
	}

	var b strings.Builder
	b.WriteString("## Runtime Model\n\n")
	b.WriteString("A finding that contradicts the runtime model is a strong signal of a bug. ")
	b.WriteString("A finding that doesn't trace through the runtime model is a strong false-positive candidate.\n\n")

	if m.AuthModel != "" {
		b.WriteString("**Auth model:** ")
		b.WriteString(strings.TrimSpace(m.AuthModel))
		b.WriteString("\n\n")
	}
	if len(m.ValidationSites) > 0 {
		b.WriteString("**Validation sites:**\n")
		for _, s := range m.ValidationSites {
			s = strings.TrimSpace(s)
			if s == "" {
				continue
			}
			fmt.Fprintf(&b, "- %s\n", s)
		}
		b.WriteString("\n")
	}
	if len(m.EntryPoints) > 0 {
		b.WriteString("**Entry points:**\n")
		for _, ep := range m.EntryPoints {
			kind := strings.TrimSpace(ep.Kind)
			if kind == "" {
				kind = "other"
			}
			fmt.Fprintf(&b, "- `%s`", kind)
			if f := strings.TrimSpace(ep.File); f != "" {
				if s := strings.TrimSpace(ep.Symbol); s != "" {
					fmt.Fprintf(&b, " — `%s:%s`", f, s)
				} else {
					fmt.Fprintf(&b, " — `%s`", f)
				}
			}
			if v := strings.TrimSpace(ep.ValidationAt); v != "" {
				fmt.Fprintf(&b, " — validation at %s", v)
			}
			if r := strings.TrimSpace(ep.RetryModel); r != "" {
				fmt.Fprintf(&b, "; retries: %s", r)
			}
			if bm := strings.TrimSpace(ep.BatchModel); bm != "" {
				fmt.Fprintf(&b, "; batching: %s", bm)
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	if m.ResultDiscipline != "" {
		b.WriteString("**Result discipline:** ")
		b.WriteString(strings.TrimSpace(m.ResultDiscipline))
		b.WriteString("\n\n")
	}
	if len(m.Invariants) > 0 {
		b.WriteString("**Invariants:**\n")
		for _, inv := range m.Invariants {
			inv = strings.TrimSpace(inv)
			if inv == "" {
				continue
			}
			fmt.Fprintf(&b, "- %s\n", inv)
		}
		b.WriteString("\n")
	}

	return strings.TrimRight(b.String(), "\n") + "\n"
}

// FindingRevalidation holds the result of a security revalidation pass.
type FindingRevalidation struct {
	Verdict    string `json:"verdict"` // "true-positive", "false-positive", "fixed", "uncertain"
	Reasoning  string `json:"reasoning"`
	Confidence string `json:"confidence"` // "high", "medium", "low"
}

// ConfidenceBand returns a coarse band derived from ConfidenceScore for
// UIs that still want a "high"|"medium"|"low" label.
//
// Bands: >=80 high, 50-79 medium, <50 low.
//
// Legacy-fallback rule: only when ConfidenceScore is zero AND the
// legacy Confidence string is populated do we treat that as "this
// finding came from old cached state, use its string band as-is."
// A score of zero with an empty legacy field means the score was
// either never set OR was penalized to zero by ApplyConfidencePenalties
// — both render as "low" so the UI doesn't blank out the band.
func (f ReviewFinding) ConfidenceBand() string {
	if f.ConfidenceScore == 0 && f.Confidence != "" {
		return f.Confidence
	}
	switch {
	case f.ConfidenceScore >= 80:
		return "high"
	case f.ConfidenceScore >= 50:
		return "medium"
	default:
		return "low"
	}
}

// SeverityRank returns a numeric rank for sorting findings by severity
// (lower = more severe).
func (f ReviewFinding) SeverityRank() int {
	switch f.Severity {
	case "critical":
		return 0
	case "high":
		return 1
	case "medium":
		return 2
	case "low":
		return 3
	case "nit":
		return 4
	default:
		return 5
	}
}

// ── Legacy review storage ───────────────────────────────────────────────

// AIReview stores the result of an AI review for a file or the overall PR.
type AIReview struct {
	Summary  string `json:"summary"`            // rendered final review text (legacy: free-form markdown)
	Findings string `json:"findings,omitempty"` // per-batch raw findings (PR-level only)

	// Structured review output — populated by Phase 5+ review flows.
	// When present, the TUI renders this instead of the legacy Summary field.
	Structured *ReviewOutput `json:"structured,omitempty"`

	// DiffSnapshot records the DiffHash of each file at the time the review
	// was generated. Used to detect staleness when diffs change after a review.
	DiffSnapshot map[string]string `json:"diff_snapshot,omitempty"`

	// SecurityDigest is the AOI pre-scan summary injected into review prompts.
	// Persisted so the TUI can display it even after the review is cached.
	SecurityDigest string `json:"security_digest,omitempty"`

	// DeepFindings from AOI-driven review calls (structured findings with severity, category, etc.)
	DeepFindings []DeepFinding `json:"deep_findings,omitempty"`
}

// FileState holds the review status and chat history for a specific file
type FileState struct {
	Status        ReviewStatus    `json:"status"`
	DiffHash      string          `json:"diff_hash"`
	Chat          []Message       `json:"chat,omitempty"`
	Purpose       string          `json:"purpose,omitempty"`        // AI-generated description of what the file does
	BatchFindings string          `json:"batch_findings,omitempty"` // cached findings from PR-level batch review
	AOIResults    json.RawMessage `json:"aoi_results,omitempty"`    // cached AOI scan result (AOIScanResult JSON)
	// AOIPromptHash is sha256 of the AOI scanner prompt at the time
	// AOIResults was written. The audit pipeline includes this in the
	// cache-hit check so prompt changes (e.g. commit 7's TODO/FIXME
	// + unit-type rules) auto-invalidate stale entries rather than
	// silently serving results produced by the previous prompt.
	AOIPromptHash   string `json:"aoi_prompt_hash,omitempty"`
	AOIContextLines int    `json:"aoi_context_lines,omitempty"` // context lines used when AOI was generated
	FileType        string `json:"file_type,omitempty"`         // cached file classification (e.g. "handler", "test")
}

// State represents the persisted review state for a single pull request
type State struct {
	mu sync.RWMutex

	PRNumber           string                `json:"pr_number"`
	GlobalChat         []Message             `json:"global_chat,omitempty"`
	Review             *AIReview             `json:"review,omitempty"` // PR-level AI review
	Files              map[string]*FileState `json:"files"`
	ProjectContext     string                `json:"project_context,omitempty"`      // cached project briefing
	ProjectContextHash string                `json:"project_context_hash,omitempty"` // hash of inputs used to generate it
	PRBrief            string                `json:"pr_brief,omitempty"`             // cached PR-specific briefing (comments, prior reviews, CI)
	PRBriefHash        string                `json:"pr_brief_hash,omitempty"`        // hash of inputs used to generate the PR brief

	// RuntimeModel is the structured codebase shape produced by Phase
	// 0.5 — auth model, validation sites, entry points, result
	// discipline, invariants. Injected into every Phase 3 prompt so
	// the reviewer can ground findings in "what this codebase looks
	// like at runtime". RuntimeModelHash carries the hash of inputs
	// used to produce it.
	RuntimeModel     *RuntimeModel `json:"runtime_model,omitempty"`
	RuntimeModelHash string        `json:"runtime_model_hash,omitempty"`

	// BoundaryInventory is the Phase 1.5 list of externally-reachable
	// surfaces (HTTP routes, queue consumers, schedulers, storage
	// triggers, CAS-shaped DB writes). Each entry seeds 1-3 defense-
	// coverage AOIs synthesized before Phase 3 so every boundary is
	// guaranteed to be reviewed for the standard defense questions
	// (schema validation, error handling, authorization, per-record
	// isolation, result discipline).
	BoundaryInventory     []Boundary `json:"boundary_inventory,omitempty"`
	BoundaryInventoryHash string     `json:"boundary_inventory_hash,omitempty"`

	// SiblingClusterOutliers caches the outlier AOIs synthesized by
	// Phase 2.5 sibling clustering. Stored as opaque JSON because the
	// outliers are typed []security.AreaOfInterest and state must not
	// import security (security already imports state for
	// SiblingDeviation). On cache hit the audit package unmarshals
	// into its own typed slice. Hash covers the candidate AOI set
	// + the cluster prompt; either rolls the cache.
	SiblingClusterOutliers json.RawMessage `json:"sibling_cluster_outliers,omitempty"`
	SiblingClusterHash     string          `json:"sibling_cluster_hash,omitempty"`

	// DeepReviews caches Phase 3 deep review results. Keyed by a hash of the
	// review inputs (file content + AOI content + focus categories for individual;
	// all AOI content + focus categories for grouped).
	DeepReviews map[string]*DeepReviewResult `json:"deep_reviews,omitempty"`

	// RecheckCache caches Phase 3b recheck output by hash of the input
	// findings + project context + mode. The value is a serialized
	// []DeepFinding (the cleaned, deduplicated set).
	RecheckCache map[string]json.RawMessage `json:"recheck_cache,omitempty"`

	// SynthesisCache caches Phase 4 synthesis output by hash of the input
	// findings + cross-cutting + project context. The value is a serialized
	// SynthesisResult (audit-package type, opaque to this package).
	SynthesisCache map[string]json.RawMessage `json:"synthesis_cache,omitempty"`

	// DeepFindings is the top-level persisted list of Phase 1 + Phase 1c
	// findings, independent of the synthesized Review object. Populated
	// incrementally as each batch completes so a crash, cancellation, or
	// failed-synthesis still leaves the user with their findings on
	// reopen. The Review tab reads this when state.Review is nil — which
	// is the default in TUI mode where synthesis is skipped.
	DeepFindings []DeepFinding `json:"deep_findings,omitempty"`

	// RecheckDismissals records every finding the Phase 3b recheck pass
	// removed, along with the LLM's rationale. Persisted so the audit
	// report can show users WHY a finding disappeared, and so prompt
	// tuning can be measured (compare dismissal counts and rationales
	// across runs). Replaces the previous "DismissedCount only" output,
	// which routed rationales to log.Printf and lost them.
	RecheckDismissals []DismissedRecord `json:"recheck_dismissals,omitempty"`

	// LastReview records that a review run completed against this PR,
	// regardless of whether it produced any findings. Without this,
	// "review ran and found nothing" is indistinguishable from "no
	// review has ever been attempted" — both leave Review/DeepFindings
	// empty and force the TUI to fall back to "no review yet" prompts.
	//
	// Set by the pipeline at the end of a successful run (or partial
	// run that produced any artifacts). Cleared by ClearForFreshReview
	// when the user forces a re-review.
	LastReview *ReviewMeta `json:"last_review,omitempty"`

	// ResolvedFindings holds the keys of the Review tab findings the
	// user (Space) or a finished fix task marked resolved. Kept here,
	// not on the findings, because the TUI rebuilds its findings from
	// Review/DeepFindings on every render.
	ResolvedFindings map[string]bool `json:"resolved_findings,omitempty"`
}

// ReviewMeta is the proof-of-run record stored on State.LastReview.
// It lets the TUI distinguish:
//
//   - "review ran, found N findings"          (LastReview != nil, FindingsCount > 0)
//   - "review ran, clean PR"                  (LastReview != nil, FindingsCount == 0, Error == "")
//   - "review attempted, failed mid-flight"   (LastReview != nil, Error != "")
//   - "no review has been run yet"            (LastReview == nil)
//
// The pipeline is responsible for populating success metadata; the
// TUI is responsible for stamping the Error field on AIChatDoneMsg
// failure paths so the next session shows what went wrong instead of
// "no review yet."
type ReviewMeta struct {
	// CompletedAt is the wall-clock time the run finished.
	CompletedAt time.Time `json:"completed_at"`

	// Verdict is the structured-review verdict (or a synthesised
	// "approve"/"comment" when synthesis was skipped).
	// Empty for failure runs (use Error to disambiguate).
	Verdict string `json:"verdict,omitempty"`

	// Summary is a one-line description for the Review tab when no
	// per-finding renderer is available (e.g. clean PR).
	Summary string `json:"summary,omitempty"`

	// FindingsCount is the number of findings that survived recheck
	// (i.e. the length of DeepFindings or Review.Structured.Findings
	// at end of run). Zero is a valid value — clean PR.
	FindingsCount int `json:"findings_count"`

	// DismissedCount is the number of findings recheck removed. Useful
	// when the user wants to confirm "the model did look at things and
	// decide they were fine."
	DismissedCount int `json:"dismissed_count"`

	// Error captures a failure message when the run aborted partway
	// through (e.g. ">20% of AOI calls failed", upstream HTTP error,
	// JSON parse error). Empty on successful runs. Persisted so the
	// user can see what failed on reopen rather than losing the
	// context after the TUI exits.
	Error string `json:"error,omitempty"`

	// MinSeverity records the --min-severity threshold the run was
	// filtered at (one of "critical", "high", "medium", "low", "nit").
	// Empty when no filter was applied. The TUI uses this to render a
	// "partial run" badge so the user knows findings below the
	// threshold were dropped before recheck and can re-run without
	// the filter to see the full set.
	MinSeverity string `json:"min_severity,omitempty"`
}

// DismissedRecord is one finding that recheck removed, with the
// rationale the model gave for removing it. The original finding is
// kept so the report can render it inline next to the rationale —
// users need to see what got dismissed, not just that something did.
type DismissedRecord struct {
	FindingID string      `json:"finding_id"`
	Finding   DeepFinding `json:"finding"`
	Rationale string      `json:"rationale"`
}

// DeepReviewResult stores the cached output of a Phase 3 review call.
type DeepReviewResult struct {
	// Type is "individual" or "grouped".
	Type string `json:"type"`

	// CacheKey is the hash used to look up this result.
	CacheKey string `json:"cache_key"`

	// Category and Subcategory identify the concern area.
	Category    Category `json:"category"`
	Subcategory string   `json:"subcategory,omitempty"`

	// RawOutput is the LLM's JSON response (unparsed for flexibility).
	RawOutput json.RawMessage `json:"raw_output"`

	// Findings extracted from the LLM output.
	Findings []DeepFinding `json:"findings,omitempty"`

	// Dismissals extracted from the LLM output.
	Dismissals []DeepDismissal `json:"dismissals,omitempty"`

	// CrossCutting observation (grouped reviews only).
	CrossCutting string `json:"cross_cutting,omitempty"`

	// Partial is set when the call stopped on the provider's turn limit
	// but its output still parsed. The findings are kept, but the result
	// is never cached: a later run with a higher cap must re-review it.
	// Not persisted — a cached result is by definition not partial.
	Partial bool `json:"-"`
}

// FindingTrigger is the concrete scenario that exercises a finding.
// Repro is the input or request to send (e.g., a curl command, a
// payload, an API call). Observable is what the caller sees when the
// bug fires (status code, returned value, side effect). Both are
// short strings — the prompt asks for the smallest concrete thing
// that distinguishes "real bug" from "theoretical concern".
type FindingTrigger struct {
	Repro      string `json:"repro,omitempty"`
	Observable string `json:"observable,omitempty"`
}

// IsZero reports whether the trigger carries no information.
func (t FindingTrigger) IsZero() bool {
	return t.Repro == "" && t.Observable == ""
}

// UnmarshalJSON accepts either the structured object form or a legacy
// string (which becomes Repro with Observable empty). Older cached
// state and the previous prompt schema both produced strings; the
// new prompt schema produces objects.
func (t *FindingTrigger) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		t.Repro = s
		return nil
	}
	type alias FindingTrigger
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*t = FindingTrigger(a)
	return nil
}

// TraceHop is one step of the end-to-end trace the reviewer walked
// before flagging a finding. The 3-hop minimum (suspect line →
// caller → boundary) is enforced for critical/high severity by the
// confidence-penalty rule in applyConfidencePenalties.
//
// Role is one of:
//   - "suspect"  — the cited line itself; the alleged bug location.
//   - "caller"   — the immediate function/handler that invokes the
//     suspect code.
//   - "boundary" — the next system boundary the value reaches
//     (transport: HTTP response, RPC reply, message send;
//     persistence: any write that may CAS, versioned column, or
//     conditional update; trust: input from network, file, env,
//     message body). The runtime model from Phase 0.5 anchors which
//     boundaries exist in this codebase.
//
// Findings can include additional hops between caller and boundary
// when the data flow passes through layered helpers; the validator
// only requires that at least 3 hops are present.
type TraceHop struct {
	Role     string `json:"role"`               // "suspect" | "caller" | "boundary" | free-form
	File     string `json:"file,omitempty"`     // path of the hop's file
	Lines    string `json:"lines,omitempty"`    // line range within the file
	Evidence string `json:"evidence,omitempty"` // 1-line summary of what was confirmed at this hop
}

// DeepFinding is a confirmed issue from Phase 3 review.
type DeepFinding struct {
	FindingID   string   `json:"finding_id,omitempty"` // assigned before recheck (e.g. "F-001")
	AOIID       string   `json:"aoi_id"`
	File        string   `json:"file"`
	Lines       string   `json:"lines"`
	Severity    string   `json:"severity"` // "critical", "high", "medium", "low", "nit"
	Category    Category `json:"category"`
	Subcategory string   `json:"subcategory,omitempty"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Evidence    string   `json:"evidence,omitempty"` // what was verified and found (tool-backed)
	// EvidenceSnippet is 1-3 verbatim lines from File at Lines that
	// prove the finding. Phase 3's prompt requires it, and the
	// in-loop verifier matches this against the file before the
	// finding is accepted — anchoring every claim to text that
	// actually exists at the cited location. Findings whose snippet
	// doesn't match get one refinement round trip and, if still
	// unmatched, are dropped.
	EvidenceSnippet string         `json:"evidence_snippet,omitempty"`
	Trigger         FindingTrigger `json:"trigger"`
	Suggestion      string         `json:"suggestion,omitempty"`

	// ConfidenceScore (0-100) is the model's certainty that the
	// finding is real, independent of severity. Downstream validators
	// (commits 4 + 5 in the audit-quality plan) subtract from this
	// score when required evidence is missing without touching
	// severity. 0 means unknown (legacy data).
	ConfidenceScore int `json:"confidence_score,omitempty"`

	// ConfidenceReasoning is a short justification. Validators append
	// concrete tags (e.g., "missing-trace", "defenses-not-checked")
	// so the reviewer can see why the score moved.
	ConfidenceReasoning string `json:"confidence_reasoning,omitempty"`

	// Trace is the end-to-end path the reviewer walked from the
	// suspect line to the next system boundary. The Phase 3 prompt
	// asks for at least three hops for findings at severity
	// critical/high so a snippet-in-isolation flag can't survive at
	// severe severity without the reviewer showing their work.
	// Findings at lower severity (medium/low/nit) don't require a
	// trace.
	Trace []TraceHop `json:"trace,omitempty"`

	// DefensesChecked lists the canonical defense layers the
	// reviewer inspected before flagging this finding. Each entry
	// is a short tag from a fixed vocabulary the Phase 3 prompts
	// enumerate (boundary-authz, handler-guard, conditional-write,
	// idempotency-key, schema-validation, framework-escape,
	// result-discipline, native-limit) or a free-form
	// `other:<tag>` for cases outside the list.
	//
	// For findings whose category is in the "required" set
	// (authorization, concurrency, input-validation, external-io),
	// an empty list triggers a confidence penalty in
	// ApplyConfidencePenalties — the reviewer didn't show which
	// defenses they ruled out, so we can't trust the finding as
	// fully as one that does. Other categories leave this
	// optional.
	DefensesChecked []string `json:"defenses_checked,omitempty"`

	// SiblingDeviation is carried over from the AOI when the
	// finding came from a Phase 2.5 outlier — the AOI scanner
	// noticed N siblings all follow a pattern and this one doesn't.
	// Set when the AOI's SiblingDeviation was non-nil and the
	// reviewer confirmed the deviation as a real finding (rather
	// than dismissing it as intentional). Carried so the audit
	// report can render "9 of 11 admin POSTs call guardAdmin —
	// this one doesn't" under the finding.
	SiblingDeviation *SiblingDeviation `json:"sibling_deviation,omitempty"`

	// AffectedSites lists the specific call sites a Systemic /
	// consolidated finding covers. Required (3+ distinct files) for
	// any finding whose Title starts with "Systemic:" — see
	// ApplySystemicGate. Optional and typically empty for per-file
	// findings; the consolidator populates this when merging
	// findings across files so the audit report can render each
	// site explicitly rather than burying them in description text.
	AffectedSites []SiteRef `json:"affected_sites,omitempty"`

	// Systemic is set by the recheck parser when a finding came out
	// of the `consolidated` bucket — i.e. it represents a cross-file
	// pattern merged from multiple per-file findings, not an
	// individual issue. The two-pass recheck pipeline uses this to
	// route systemic findings around the per-file dismiss pass
	// (their context is the multi-file aggregation, not any single
	// file). Was previously inferred via an `isSystemic` heuristic
	// (File=="multiple" / Title prefix); the flag is authoritative
	// because the producer sets it explicitly.
	Systemic bool `json:"systemic,omitempty"`
}

// DeepDismissal is a dismissed AOI from Phase 3 review. Carries
// enough metadata to surface per-file coverage downstream: which
// file the dismissed AOI was on, how confident the reviewer is that
// it isn't a bug, and a one-line reasoning. ConfidenceScore is
// optional (0 means "unknown"); older cached state may not have it.
type DeepDismissal struct {
	AOIID               string `json:"aoi_id"`
	File                string `json:"file,omitempty"`
	Evidence            string `json:"evidence,omitempty"`
	Rationale           string `json:"rationale"`
	ConfidenceScore     int    `json:"confidence_score,omitempty"`
	ConfidenceReasoning string `json:"confidence_reasoning,omitempty"`
}

// NewState initializes a new empty state object for a PR
func NewState(prNumber string) *State {
	return &State{
		PRNumber: prNumber,
		Files:    make(map[string]*FileState),
	}
}

// ── Thread-safe field accessors ─────────────────────────────────────────
// These must be used by background goroutines (review, AOI scan) instead of
// directly mutating FileState fields, because the Bubble Tea main loop reads
// the same fields for rendering.

// SetAOIResults stores AOI scan results for a file along with the
// context lines and the AOI scanner prompt hash used to generate
// them. Creates the FileState if it doesn't exist. The promptHash is
// what gates cache reuse on prompt edits — passing "" disables that
// check (useful for tests).
func (s *State) SetAOIResults(path string, data json.RawMessage, contextLines int, promptHash string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fs, ok := s.Files[path]
	if !ok {
		fs = &FileState{Status: StatusUnreviewed}
		s.Files[path] = fs
	}
	fs.AOIResults = data
	fs.AOIContextLines = contextLines
	fs.AOIPromptHash = promptHash
}

// GetAOIResults returns the cached AOI results for a file, or nil.
// Also returns the context lines used when the results were generated.
func (s *State) GetAOIResults(path string) (json.RawMessage, int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if fs, ok := s.Files[path]; ok {
		return fs.AOIResults, fs.AOIContextLines
	}
	return nil, 0
}

// SetFileType stores the classification type for a file.
func (s *State) SetFileType(path, fileType string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fs, ok := s.Files[path]
	if !ok {
		fs = &FileState{Status: StatusUnreviewed}
		s.Files[path] = fs
	}
	fs.FileType = fileType
}

// GetFileType returns the cached classification type for a file, or empty string.
func (s *State) GetFileType(path string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if fs, ok := s.Files[path]; ok {
		return fs.FileType
	}
	return ""
}

// AppendChat appends msg to a file's chat, or to the PR-wide chat when
// path is "". Locked: the TUI appends chat messages while a review run
// may be saving or updating the same state.
func (s *State) AppendChat(path string, msg Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if path == "" {
		s.GlobalChat = append(s.GlobalChat, msg)
		return
	}
	fs, ok := s.Files[path]
	if !ok {
		fs = &FileState{Status: StatusUnreviewed}
		s.Files[path] = fs
	}
	fs.Chat = append(fs.Chat, msg)
}

// ClearChat empties a file's chat, or the PR-wide chat when path is
// "". Locked for the same reason as AppendChat.
func (s *State) ClearChat(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if path == "" {
		s.GlobalChat = nil
		return
	}
	if fs, ok := s.Files[path]; ok {
		fs.Chat = nil
	}
}

// SetBatchFindings stores the batch review purpose and findings for a file.
func (s *State) SetBatchFindings(path, purpose, findings string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fs, ok := s.Files[path]
	if !ok {
		fs = &FileState{Status: StatusUnreviewed}
		s.Files[path] = fs
	}
	fs.Purpose = purpose
	fs.BatchFindings = findings
}

// GetBatchFindings returns the cached purpose and findings for a file.
func (s *State) GetBatchFindings(path string) (purpose, findings string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if fs, ok := s.Files[path]; ok {
		return fs.Purpose, fs.BatchFindings
	}
	return "", ""
}

// ClearAllCaches clears all per-file cached data (batch findings, AOI results)
// and the PR-level review. Used by forceReReview.
func (s *State) ClearAllCaches() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, fs := range s.Files {
		fs.BatchFindings = ""
		fs.Purpose = ""
		fs.AOIResults = nil
		fs.AOIContextLines = 0
		fs.FileType = ""
	}
	s.Review = nil
	s.DeepReviews = nil
	s.DeepFindings = nil
	s.RecheckDismissals = nil
	s.RecheckCache = nil
	s.SynthesisCache = nil
	s.ProjectContext = ""
	s.ProjectContextHash = ""
	s.PRBrief = ""
	s.PRBriefHash = ""
	s.RuntimeModel = nil
	s.RuntimeModelHash = ""
	s.BoundaryInventory = nil
	s.BoundaryInventoryHash = ""
	s.SiblingClusterOutliers = nil
	s.SiblingClusterHash = ""
	s.LastReview = nil
	s.ResolvedFindings = nil
}

// SetLastReview records that a review run completed against this PR,
// regardless of whether it produced findings. Pipeline calls this at
// end-of-run; the TUI reads it to distinguish "review ran (maybe
// nothing found)" from "never reviewed."
//
// Pass nil to clear (e.g. fresh re-review). Otherwise CompletedAt is
// auto-stamped if the caller leaves it zero.
func (s *State) SetLastReview(meta *ReviewMeta) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if meta != nil && meta.CompletedAt.IsZero() {
		meta.CompletedAt = time.Now()
	}
	s.LastReview = meta
}

// HasReviewArtifact returns true when this PR's state shows any
// evidence that a review has been attempted — a synthesized Review,
// persisted deep findings, OR a LastReview marker. The marker is what
// makes "clean PR" honest: zero findings is a result, not absence.
func (s *State) HasReviewArtifact() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.Review != nil {
		return true
	}
	if len(s.DeepFindings) > 0 {
		return true
	}
	return s.LastReview != nil
}

// HasCachedBatch reports whether all files in the given paths have cached findings.
func (s *State) HasCachedBatch(paths []string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, p := range paths {
		fs, ok := s.Files[p]
		if !ok || fs.Purpose == "" {
			return false
		}
	}
	return true
}

// CollectCachedFindings reassembles per-file findings from cache.
func (s *State) CollectCachedFindings(paths []string) (combined string, fileFindings map[string]string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var sb strings.Builder
	fileFindings = make(map[string]string)
	for _, f := range paths {
		fs := s.Files[f]
		if fs != nil && fs.BatchFindings != "" {
			sb.WriteString(fmt.Sprintf("### %s\nPurpose: %s\n%s\n\n", f, fs.Purpose, fs.BatchFindings))
			fileFindings[f] = fs.BatchFindings
		}
	}
	return sb.String(), fileFindings
}

// HasFile reports whether a file exists in the state.
func (s *State) HasFile(path string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.Files[path]
	return ok
}

// CountCachedBatchFindings returns how many of the given paths have a
// non-empty BatchFindings entry in state. Holds the read lock for the
// entire iteration so the count is consistent against concurrent
// writers — callers that build their own loops via HasFile + direct
// Files map access would race.
func (s *State) CountCachedBatchFindings(paths []string) int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	count := 0
	for _, p := range paths {
		if fs, ok := s.Files[p]; ok && fs != nil && fs.BatchFindings != "" {
			count++
		}
	}
	return count
}

// SetDeepFindings replaces the persisted top-level deep findings.
// Used by the pipeline at recheck boundaries (replace) and on load
// migration. For incremental append during Phase 1, use AppendDeepFindings.
func (s *State) SetDeepFindings(findings []DeepFinding) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.DeepFindings = append([]DeepFinding(nil), findings...)
}

// AppendDeepFindings adds findings to the top-level list. Holds the
// write lock for the whole append so concurrent batch goroutines don't
// drop entries via read-then-write races.
func (s *State) AppendDeepFindings(findings []DeepFinding) {
	if len(findings) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.DeepFindings = append(s.DeepFindings, findings...)
}

// GetDeepFindings returns a copy of the persisted deep findings.
// Returning a copy keeps callers from racing with concurrent writers.
func (s *State) GetDeepFindings() []DeepFinding {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.DeepFindings) == 0 {
		return nil
	}
	out := make([]DeepFinding, len(s.DeepFindings))
	copy(out, s.DeepFindings)
	return out
}

// SetFindingResolved marks the finding with key resolved or not.
func (s *State) SetFindingResolved(key string, resolved bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !resolved {
		delete(s.ResolvedFindings, key)
		return
	}
	if s.ResolvedFindings == nil {
		s.ResolvedFindings = make(map[string]bool)
	}
	s.ResolvedFindings[key] = true
}

// IsFindingResolved reports whether the finding with key is marked
// resolved.
func (s *State) IsFindingResolved(key string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.ResolvedFindings[key]
}

// ClearDeepFindings empties the persisted list. Used when the pipeline
// starts a fresh review run and wants to discard stale incremental
// findings before accumulating new ones.
func (s *State) ClearDeepFindings() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.DeepFindings = nil
}

// SetRecheckDismissals replaces the persisted dismissal log. Called
// once per recheck run with the full list — recheck dismissals are
// produced as a batch, not incrementally, so a full overwrite is the
// right shape (vs. AppendDeepFindings which streams during Phase 3).
func (s *State) SetRecheckDismissals(dismissals []DismissedRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(dismissals) == 0 {
		s.RecheckDismissals = nil
		return
	}
	s.RecheckDismissals = append([]DismissedRecord(nil), dismissals...)
}

// GetRecheckDismissals returns a copy of the persisted dismissal log.
func (s *State) GetRecheckDismissals() []DismissedRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.RecheckDismissals) == 0 {
		return nil
	}
	out := make([]DismissedRecord, len(s.RecheckDismissals))
	copy(out, s.RecheckDismissals)
	return out
}

// SetProjectContext stores a cached project context and its input hash.
func (s *State) SetProjectContext(summary, inputHash string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ProjectContext = summary
	s.ProjectContextHash = inputHash
}

// GetProjectContext returns the cached project context and its input hash.
func (s *State) GetProjectContext() (summary, inputHash string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.ProjectContext, s.ProjectContextHash
}

// SetPRBrief stores a cached PR-specific briefing (summary of comments,
// prior AI reviews, CI status) and its input hash. Mirrors the
// SetProjectContext API so callers in internal/prcontext can use it the
// same way internal/project uses ProjectContext.
func (s *State) SetPRBrief(brief, inputHash string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.PRBrief = brief
	s.PRBriefHash = inputHash
}

// GetPRBrief returns the cached PR brief and its input hash.
func (s *State) GetPRBrief() (brief, inputHash string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.PRBrief, s.PRBriefHash
}

// ClearPRBrief invalidates the cached PR brief. Use when external state
// (e.g. the prior AI review) changes in a way that should force
// regeneration even if the input hash hasn't moved.
func (s *State) ClearPRBrief() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.PRBrief = ""
	s.PRBriefHash = ""
}

// SetRuntimeModel stores the discovered runtime model and the hash of
// the inputs used to produce it. Mirrors SetProjectContext.
func (s *State) SetRuntimeModel(model *RuntimeModel, inputHash string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.RuntimeModel = model
	s.RuntimeModelHash = inputHash
}

// GetRuntimeModel returns the cached runtime model and its input hash.
// The returned pointer is the live one held by State; treat it as
// read-only.
func (s *State) GetRuntimeModel() (model *RuntimeModel, inputHash string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.RuntimeModel, s.RuntimeModelHash
}

// SetBoundaryInventory stores the Phase 1.5 boundary inventory and
// its input hash.
func (s *State) SetBoundaryInventory(boundaries []Boundary, inputHash string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.BoundaryInventory = boundaries
	s.BoundaryInventoryHash = inputHash
}

// GetBoundaryInventory returns the cached boundary inventory and its
// input hash. The returned slice is the live one held by State;
// treat it as read-only.
func (s *State) GetBoundaryInventory() (boundaries []Boundary, inputHash string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.BoundaryInventory, s.BoundaryInventoryHash
}

// SetSiblingClusterCache stores the Phase 2.5 outlier list (as opaque
// JSON) along with its input hash. The audit package owns the typed
// shape of the JSON; state stores it opaquely to avoid importing
// the security package.
func (s *State) SetSiblingClusterCache(outliers json.RawMessage, inputHash string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.SiblingClusterOutliers = outliers
	s.SiblingClusterHash = inputHash
}

// GetSiblingClusterCache returns the cached outlier JSON and its
// input hash. Returns (nil, "") when no cache entry exists.
func (s *State) GetSiblingClusterCache() (outliers json.RawMessage, inputHash string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.SiblingClusterOutliers, s.SiblingClusterHash
}

// SetDeepReview stores a Phase 3 deep review result by cache key.
func (s *State) SetDeepReview(key string, result *DeepReviewResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.DeepReviews == nil {
		s.DeepReviews = make(map[string]*DeepReviewResult)
	}
	result.CacheKey = key
	s.DeepReviews[key] = result
}

// GetDeepReview returns a cached Phase 3 result by key, or nil.
func (s *State) GetDeepReview(key string) *DeepReviewResult {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.DeepReviews == nil {
		return nil
	}
	return s.DeepReviews[key]
}

// SetRecheckCache stores a recheck output (serialized JSON) by cache key.
func (s *State) SetRecheckCache(key string, raw json.RawMessage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.RecheckCache == nil {
		s.RecheckCache = make(map[string]json.RawMessage)
	}
	s.RecheckCache[key] = raw
}

// GetRecheckCache returns a cached recheck result by key, or nil.
func (s *State) GetRecheckCache(key string) json.RawMessage {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.RecheckCache == nil {
		return nil
	}
	return s.RecheckCache[key]
}

// SetSynthesisCache stores a synthesis output (serialized JSON) by cache key.
func (s *State) SetSynthesisCache(key string, raw json.RawMessage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.SynthesisCache == nil {
		s.SynthesisCache = make(map[string]json.RawMessage)
	}
	s.SynthesisCache[key] = raw
}

// GetSynthesisCache returns a cached synthesis result by key, or nil.
func (s *State) GetSynthesisCache(key string) json.RawMessage {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.SynthesisCache == nil {
		return nil
	}
	return s.SynthesisCache[key]
}

// ClearDeepReviews removes all cached Phase 3 results.
func (s *State) ClearDeepReviews() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.DeepReviews = nil
}
