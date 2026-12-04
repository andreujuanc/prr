package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/andreujuanc/prr/internal/ai"
	"github.com/andreujuanc/prr/internal/audit"
	"github.com/andreujuanc/prr/internal/config"
	"github.com/andreujuanc/prr/internal/git"
	"github.com/andreujuanc/prr/internal/review"
	"github.com/andreujuanc/prr/internal/state"
	"github.com/andreujuanc/prr/internal/ui"
	"github.com/andreujuanc/prr/internal/version"

	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
)

// darkCatppuccin pins huh's Catppuccin palette to its dark variant.
// huh v2 themes are a function of isDark, resolved from a
// tea.BackgroundColorMsg that huh never asks for — its Init only
// requests window size — so the flag stays false and the light palette
// renders on a dark terminal. prr's built-in themes are all dark.
var darkCatppuccin = huh.ThemeFunc(func(bool) *huh.Styles {
	return huh.ThemeCatppuccin(true)
})

func main() {
	// Force truecolor early so styled error output works too. In
	// lipgloss v2 the profile lives on the output writer, not on a
	// global renderer; bubbletea programs take it as an option.
	trueColorWriter := colorprofile.NewWriter(os.Stdout, os.Environ())
	trueColorWriter.Profile = colorprofile.TrueColor
	lipgloss.Writer = trueColorWriter

	// Install SIGUSR1 → goroutine dump handler so a hung phase can be
	// diagnosed via `kill -USR1 <pid>` without losing the process to a
	// terminating signal. Files land in ~/.cache/prr/goroutines-*.txt.
	installGoroutineDumpHandler()

	// Parse global flags — but pass through flags after "audit" subcommand
	debug := false
	useChroma := false
	args := os.Args[1:]
	var positional []string
	seenSubcommand := false
	for _, arg := range args {
		// Once we see a subcommand, pass all remaining args through
		if !seenSubcommand && (arg == "audit" || arg == "review" || arg == "config" || arg == "update") {
			seenSubcommand = true
			positional = append(positional, arg)
			continue
		}
		if seenSubcommand {
			positional = append(positional, arg)
			continue
		}
		if arg == "--debug" {
			debug = true
		} else if arg == "--chroma" {
			useChroma = true
		} else if arg == "--version" || arg == "-v" {
			fmt.Println("prr " + version.String())
			os.Exit(0)
		} else if arg == "--help" || arg == "-h" {
			printUsage()
			os.Exit(0)
		} else {
			positional = append(positional, arg)
		}
	}

	var prNumber string
	if len(positional) >= 1 {
		// Check for subcommands
		if positional[0] == "audit" {
			runAudit(debug, positional[1:])
			return
		}
		if positional[0] == "review" {
			runReview(debug, positional[1:])
			return
		}
		if positional[0] == "update" {
			runUpdate(positional[1:])
			return
		}
		if positional[0] == "config" {
			runConfig()
			return
		}
		prNumber = positional[0]
	}

	// Pre-flight checks before launching the TUI
	if err := preflight(prNumber, useChroma); err != nil {
		printError(err)
		os.Exit(1)
	}

	// Load config for AI
	cfg, err := loadConfigAndLogger(debug)
	if err != nil {
		printError(err)
		os.Exit(1)
	}

	// Apply saved theme
	if cfg.Theme != "" {
		ui.SetTheme(ui.ThemeByID(cfg.Theme))
	}

	// Create AI client based on provider
	aiClient := createAIClient(cfg)

	// Create AOI client — uses the same provider but with a cheap/fast model
	// for the security pre-scan. No tools needed (just diff analysis).
	aoiClient, aoiErr := createAOIClient(cfg)
	if aoiErr != nil {
		// AOI is optional for PR review mode — just log and continue without it
		log.Printf("AOI client not available: %v", aoiErr)
	}

	prLabel := prNumber
	if prLabel == "" {
		prLabel = "(picker)"
	}
	aoiModelName := resolveAOIModelName(aoiClient, cfg)
	aoiContextLines := resolveAOIContextLines(aoiModelName)
	log.Printf("Starting PR review TUI for PR #%s (strong: %s, fast: %s, aoi_context: %d)", prLabel, cfg.StrongModel, cfg.FastModel, aoiContextLines)

	model := ui.NewModel(prNumber, aiClient, aoiClient, cfg.ParallelReviews, aoiContextLines, useChroma)
	p := tea.NewProgram(model, tea.WithColorProfile(colorprofile.TrueColor))
	ui.SetProgram(p)

	// Stop OpenCode and other background work on signals (SIGINT/SIGTERM)
	// or normal exit. Both paths share a sync.Once so Shutdown only ever
	// runs once even if a signal arrives during the normal-exit window
	// (between p.Run returning and main finishing).
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	var shutdownOnce sync.Once
	shutdown := func() { shutdownOnce.Do(ui.Shutdown) }
	go func() {
		<-sigCh
		shutdown()
		os.Exit(1)
	}()

	if _, err := p.Run(); err != nil {
		log.Fatalf("Error running program: %v", err)
	}
	signal.Stop(sigCh)
	shutdown()
}

// ── Audit mode ─────────────────────────────────────────────────────────

func runAudit(debug bool, args []string) {
	// Parse audit-specific flags
	var opts audit.Options
	var focusStr, excludeStr, includeStr, outputPath string
	noSynth := false
	quiet := false
	for _, arg := range args {
		if after, ok := strings.CutPrefix(arg, "--focus="); ok {
			focusStr = after
		} else if after, ok := strings.CutPrefix(arg, "--exclude="); ok {
			excludeStr = after
		} else if after, ok := strings.CutPrefix(arg, "--include="); ok {
			includeStr = after
		} else if after, ok := strings.CutPrefix(arg, "--max-reviews="); ok {
			n, err := strconv.Atoi(after)
			if err != nil {
				printError(fmt.Errorf("--max-reviews=%s: %w", after, err))
				os.Exit(1)
			}
			if n <= 0 {
				printError(fmt.Errorf("--max-reviews must be a positive integer (got %d)", n))
				os.Exit(1)
			}
			opts.MaxReviews = n
		} else if after, ok := strings.CutPrefix(arg, "--concurrency="); ok {
			n, err := strconv.Atoi(after)
			if err != nil {
				printError(fmt.Errorf("--concurrency=%s: %w", after, err))
				os.Exit(1)
			}
			if n <= 0 {
				printError(fmt.Errorf("--concurrency must be a positive integer (got %d)", n))
				os.Exit(1)
			}
			opts.Concurrency.Classify = n
			opts.Concurrency.AOIScan = n
			opts.Concurrency.DeepReview = n
			opts.Concurrency.Recheck = n
			opts.Concurrency.HierarchicalSynth = n
		} else if after, ok := strings.CutPrefix(arg, "--output="); ok {
			outputPath = after
		} else if arg == "--no-cache" {
			opts.NoCache = true
		} else if arg == "--no-synthesis" {
			noSynth = true
		} else if arg == "--quiet" || arg == "-q" {
			quiet = true
		} else if arg == "--debug" {
			opts.Debug = true
		} else if after, ok := strings.CutPrefix(arg, "--file="); ok {
			opts.DebugFile = after
		} else if after, ok := strings.CutPrefix(arg, "--audit-recent="); ok {
			n, err := strconv.Atoi(after)
			if err != nil {
				printError(fmt.Errorf("--audit-recent=%s: %w", after, err))
				os.Exit(1)
			}
			opts.AuditRecent = n
		} else if arg == "--sibling-cluster" {
			opts.SiblingClustering = true
		} else if arg == "--bug-priors" {
			opts.BugPriors = true
		} else if after, ok := strings.CutPrefix(arg, "--min-severity="); ok {
			sev, err := review.ParseMinSeverity(after)
			if err != nil {
				printError(fmt.Errorf("--min-severity=%s: %w", after, err))
				os.Exit(1)
			}
			opts.MinSeverity = sev
		} else if arg == "--help" || arg == "-h" {
			printAuditUsage()
			os.Exit(0)
		} else {
			printError(fmt.Errorf("unknown audit flag: %s", arg))
			os.Exit(1)
		}
	}

	if focusStr != "" {
		opts.Focus = strings.Split(focusStr, ",")
	}
	if excludeStr != "" {
		opts.ExcludePatterns = strings.Split(excludeStr, ",")
	}
	if includeStr != "" {
		opts.IncludePatterns = strings.Split(includeStr, ",")
	}

	// Bypass the cache when the user narrows scope. Cache keys don't
	// cover --focus / --exclude / --include, so a second run with
	// different narrowing would otherwise replay stale results from a
	// different scope. The simplest fix is "if you narrow scope, don't
	// cache."
	if focusStr != "" || excludeStr != "" || includeStr != "" {
		opts.NoCache = true
	}

	// Must be in a git repo
	if err := runSilent("git", "rev-parse", "--git-dir"); err != nil {
		printError(fmt.Errorf("not a git repository"))
		os.Exit(1)
	}

	repoRoot, err := git.RepoRoot()
	if err != nil {
		printError(fmt.Errorf("finding repo root: %w", err))
		os.Exit(1)
	}
	opts.RepoRoot = repoRoot

	// Load .prr/audit-exclude if it exists
	excludeFile := filepath.Join(repoRoot, ".prr", "audit-exclude")
	filePatterns, err := audit.LoadExcludeFile(excludeFile)
	if err != nil {
		printError(fmt.Errorf("loading %s: %w", excludeFile, err))
		os.Exit(1)
	}
	opts.ExcludePatterns = append(opts.ExcludePatterns, filePatterns...)

	// Load config
	cfg, err := loadConfigAndLogger(debug)
	if err != nil {
		printError(err)
		os.Exit(1)
	}

	// Models come from config / PRR_*_MODEL, already validated.
	strongRef, fastRef := cfg.ModelRefs()

	// Create AI clients
	reviewClient := createAIClient(cfg)
	// In audit mode, restrict review tools to code inspection only
	if agent, ok := reviewClient.(*ai.Agent); ok {
		ai.WithToolFilter([]string{"read_file", "grep", "list_dir", "glob"})(agent)
	}
	aoiClient, aoiErr := createAOIClient(cfg)
	if aoiErr != nil {
		printError(fmt.Errorf("AOI client not available — audit mode requires an AOI model: %w", aoiErr))
		os.Exit(1)
	}

	// Get AOI profile for context lines
	opts.AOIContextLines = resolveAOIContextLines(fastRef.ModelID)

	log.Printf("Starting audit (strong: %s, fast: %s, focus: %v)",
		cfg.StrongModel, cfg.FastModel, opts.Focus)

	// Load previous findings for comparison
	previousFindings, _ := audit.LoadSnapshot(repoRoot)

	// Run audit. Both --debug and --quiet route through RunPlain — debug
	// to keep LLM trace output legible, quiet to avoid the alt-screen
	// TUI failing when stdout isn't a terminal (or when the user
	// explicitly asked for no UI).
	ctx := context.Background()
	var result *audit.Result
	var synthesis *audit.SynthesisResult
	if opts.Debug || quiet {
		result, synthesis, err = audit.RunPlain(ctx, reviewClient, aoiClient, opts,
			cfg.StrongModel, cfg.FastModel, noSynth, quiet)
	} else {
		result, synthesis, err = audit.RunWithUI(ctx, reviewClient, aoiClient, opts,
			cfg.StrongModel, cfg.FastModel, noSynth)
	}
	if err != nil {
		printError(err)
		os.Exit(1)
	}

	// Auto-persist a timestamped snapshot of the audit regardless of
	// --output. The audit cost real money in tokens; without this,
	// running `prr audit` without --output prints to stderr and
	// throws the structured result away. --output, when set, still
	// writes to the user-specified path on top of this.
	if result != nil {
		if data, mErr := audit.MarshalJSON(result, synthesis); mErr == nil {
			if snapPath, sErr := state.SaveAuditSnapshot(data); sErr != nil {
				log.Printf("Warning: audit snapshot save failed: %v", sErr)
			} else if !quiet {
				fmt.Fprintf(os.Stderr, "  Snapshot saved to %s\n", cliDim.Render(snapPath))
			}
		} else {
			log.Printf("Warning: audit snapshot marshal failed: %v", mErr)
		}
	}

	if !quiet {
		if len(result.Findings) == 0 {
			fmt.Fprintf(os.Stderr, "  %s\n\n", cliInfo.Render("No issues found."))
		} else {
			// Print findings sorted by severity
			renderDeepFindings(result.Findings)

			// Visual charts
			fmt.Fprint(os.Stderr, audit.RenderSeverityBar(result.Findings))
			fmt.Fprint(os.Stderr, audit.RenderCategoryChart(result.Findings))
		}

		// Print synthesis
		if synthesis != nil && synthesis.ExecutiveSummary != "" {
			fmt.Fprintf(os.Stderr, "  %s\n\n", cliHeader.Render("Executive Summary"))
			fmt.Fprintf(os.Stderr, "  %s\n\n", cliInfo.Render(synthesis.ExecutiveSummary))

			if len(synthesis.TopRisks) > 0 {
				fmt.Fprintf(os.Stderr, "  %s\n", cliHeader.Render("Top Risks"))
				for i, risk := range synthesis.TopRisks {
					fmt.Fprintf(os.Stderr, "  %d. %s\n", i+1, cliInfo.Render(risk))
				}
				fmt.Fprintln(os.Stderr)
			}

			if len(synthesis.SystemicPatterns) > 0 {
				fmt.Fprintf(os.Stderr, "  %s\n", cliHeader.Render("Systemic Patterns"))
				for _, p := range synthesis.SystemicPatterns {
					fmt.Fprintf(os.Stderr, "  • %s\n", cliInfo.Render(p))
				}
				fmt.Fprintln(os.Stderr)
			}

			if len(synthesis.Recommendations) > 0 {
				fmt.Fprintf(os.Stderr, "  %s\n", cliHeader.Render("Recommendations"))
				for i, rec := range synthesis.Recommendations {
					fmt.Fprintf(os.Stderr, "  %d. %s\n", i+1, cliInfo.Render(rec))
				}
				fmt.Fprintln(os.Stderr)
			}
		}

		// Comparison with previous audit
		if previousFindings != nil {
			comparison := audit.CompareFindings(result.Findings, previousFindings)
			fmt.Fprintf(os.Stderr, "  %s %s\n", cliDim.Render("[vs last audit]"), cliInfo.Render(comparison.FormatComparison()))
		}

		// Cross-cutting observations are used as input to Phase 4 synthesis
		// but not displayed directly — the synthesis output covers them.
	}

	// Show actual token usage and cost
	{
		u := result.Usage
		total := u.Total()
		aoiPricing := audit.DefaultPricing(fastRef.ModelID)
		reviewPricing := audit.DefaultPricing(strongRef.ModelID)

		aoiCost := float64(u.AOI.InputTokens)/1_000_000*aoiPricing.InputPerMTok +
			float64(u.AOI.OutputTokens)/1_000_000*aoiPricing.OutputPerMTok
		reviewCost := float64(u.Review.InputTokens+u.Recheck.InputTokens+u.Synth.InputTokens)/1_000_000*reviewPricing.InputPerMTok +
			float64(u.Review.OutputTokens+u.Recheck.OutputTokens+u.Synth.OutputTokens)/1_000_000*reviewPricing.OutputPerMTok
		totalCost := aoiCost + reviewCost

		costLine := fmt.Sprintf("Tokens: %dk in / %dk out | AOI: $%.4f | Review: $%.4f | Total: $%.4f",
			total.InputTokens/1000, total.OutputTokens/1000, aoiCost, reviewCost, totalCost)
		fmt.Fprintf(os.Stderr, "  %s %s\n", cliDim.Render("[cost]"), cliInfo.Render(costLine))
	}
	fmt.Fprintln(os.Stderr)

	// Save snapshot for future comparisons
	if err := audit.SaveSnapshot(repoRoot, result.Findings); err != nil {
		log.Printf("Warning: failed to save audit snapshot: %v", err)
	}

	// Export report if requested
	if outputPath != "" {
		if err := audit.Export(result, synthesis, outputPath); err != nil {
			printError(fmt.Errorf("exporting report: %w", err))
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "  Report saved to %s\n\n", cliInfo.Render(outputPath))
	}
}

func printAuditUsage() {
	logo := lipgloss.NewStyle().Foreground(lipgloss.Color("#89B4FA")).Bold(true)
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("#7F849C"))

	fmt.Fprintf(os.Stderr, "\n  %s %s  %s\n\n",
		logo.Render("prr audit"),
		dim.Render(version.Current()),
		dim.Render("— full-project code audit"))
	fmt.Fprintf(os.Stderr, "  %s  prr audit [flags]\n\n",
		dim.Render("Usage:"))
	fmt.Fprintf(os.Stderr, "  %s\n", dim.Render("Flags:"))
	fmt.Fprintf(os.Stderr, "    --focus=<cats>       Comma-separated categories to focus on (default: all)\n")
	fmt.Fprintf(os.Stderr, "    --exclude=<globs>    Additional exclude patterns (comma-separated)\n")
	fmt.Fprintf(os.Stderr, "    --include=<globs>    Force-include patterns (override exclusions)\n")
	fmt.Fprintf(os.Stderr, "    --max-reviews=<n>    Cap Phase 3 review calls\n")
	fmt.Fprintf(os.Stderr, "    --concurrency=<n>    Set per-phase parallelism cap (default 5)\n")
	fmt.Fprintf(os.Stderr, "    --output=<path>      Export report (.json or .md)\n")
	fmt.Fprintf(os.Stderr, "    --no-cache           Ignore cached results, re-audit everything\n")
	fmt.Fprintf(os.Stderr, "    --no-synthesis       Skip Phase 4 executive summary synthesis\n")
	fmt.Fprintf(os.Stderr, "    --quiet, -q          Suppress terminal output (use with --output)\n")
	fmt.Fprintf(os.Stderr, "    --debug              Print LLM tool calls, user messages, and responses to stderr\n")
	fmt.Fprintf(os.Stderr, "                         (compact by default; set PRR_DEBUG_VERBOSE=1 to include\n")
	fmt.Fprintf(os.Stderr, "                          full system prompts and unelided file content)\n")
	fmt.Fprintf(os.Stderr, "    --file=<path>        Restrict audit to a single file (relative to repo root)\n")
	fmt.Fprintf(os.Stderr, "    --audit-recent=<n>   Restrict audit to files touched in the last <n> commits\n")
	fmt.Fprintf(os.Stderr, "    --sibling-cluster    Enable Phase 2.5 sibling-outlier detection (experimental)\n")
	fmt.Fprintf(os.Stderr, "    --bug-priors         Inject recent fix-shaped commits as known-failure priors\n")
	fmt.Fprintf(os.Stderr, "    --min-severity=<lvl> Drop deep-review findings below <lvl> before recheck\n")
	fmt.Fprintf(os.Stderr, "                         and later phases (critical|high|medium|low|nit)\n")
	fmt.Fprintf(os.Stderr, "\n")
	fmt.Fprintf(os.Stderr, "  %s\n", dim.Render("Available categories:"))
	for _, line := range wrapList(ai.AllCategorySlugs(), 72) {
		fmt.Fprintf(os.Stderr, "    %s\n", line)
	}
	fmt.Fprintln(os.Stderr)
}

// wrapList joins items with ", " into lines of at most width runes
// (a single over-long item gets a line of its own).
func wrapList(items []string, width int) []string {
	var lines []string
	cur := ""
	for i, item := range items {
		piece := item
		if i < len(items)-1 {
			piece += ","
		}
		switch {
		case cur == "":
			cur = piece
		case len(cur)+1+len(piece) <= width:
			cur += " " + piece
		default:
			lines = append(lines, cur)
			cur = piece
		}
	}
	if cur != "" {
		lines = append(lines, cur)
	}
	return lines
}

// ── Review mode ────────────────────────────────────────────────────────

func runReview(debug bool, args []string) {
	var outputPath string
	noSynth := false
	noCache := false
	quiet := false
	reviewDebug := debug
	bugPriors := false
	post := false
	postYes := false
	ci := false
	var since string
	var reviewModeStr string
	var minSeverityStr string
	var postMinSeverityStr string

	// Parse flags and find the PR number
	var prNumber string
	for _, arg := range args {
		if after, ok := strings.CutPrefix(arg, "--output="); ok {
			outputPath = after
		} else if arg == "--no-cache" {
			noCache = true
		} else if arg == "--no-synthesis" {
			noSynth = true
		} else if arg == "--quiet" || arg == "-q" {
			quiet = true
		} else if arg == "--debug" {
			reviewDebug = true
		} else if arg == "--bug-priors" {
			bugPriors = true
		} else if arg == "--post" {
			post = true
		} else if arg == "--yes" || arg == "-y" {
			postYes = true
		} else if arg == "--ci" {
			ci = true
		} else if after, ok := strings.CutPrefix(arg, "--since="); ok {
			since = after
		} else if after, ok := strings.CutPrefix(arg, "--post-min-severity="); ok {
			postMinSeverityStr = after
		} else if after, ok := strings.CutPrefix(arg, "--review-mode="); ok {
			reviewModeStr = after
		} else if after, ok := strings.CutPrefix(arg, "--min-severity="); ok {
			minSeverityStr = after
		} else if arg == "--help" || arg == "-h" {
			printReviewUsage()
			os.Exit(0)
		} else if !strings.HasPrefix(arg, "-") {
			prNumber = arg
		}
	}

	reviewMode, err := review.ParseReviewMode(reviewModeStr)
	if err != nil {
		printError(err)
		os.Exit(1)
	}

	minSeverity, err := review.ParseMinSeverity(minSeverityStr)
	if err != nil {
		printError(fmt.Errorf("--min-severity=%s: %w", minSeverityStr, err))
		os.Exit(1)
	}

	if prNumber == "" {
		printReviewUsage()
		printError(fmt.Errorf("PR number is required: prr review <number>"))
		os.Exit(1)
	}

	// --ci picks the incremental base itself: the last prr review.
	if ci && since != "" {
		printError(fmt.Errorf("--since cannot be combined with --ci (--ci reviews incrementally on its own)"))
		os.Exit(1)
	}

	// --ci implies --post --yes; its output is plain progress lines
	// (no TUI) for CI logs. --quiet would skip posting, so it is ignored.
	if ci {
		post, postYes, quiet = true, true, false
	}

	// Pre-flight: must be in a git repo with gh CLI
	if err := runSilent("git", "rev-parse", "--git-dir"); err != nil {
		printError(fmt.Errorf("not a git repository"))
		os.Exit(1)
	}

	repoRoot, err := git.RepoRoot()
	if err != nil {
		printError(fmt.Errorf("finding repo root: %w", err))
		os.Exit(1)
	}

	// Skipped under --ci: there gh authenticates from GH_TOKEN, and the
	// gate's first gh call reports a real auth failure precisely.
	if !ci {
		if err := runSilent("gh", "auth", "status"); err != nil {
			printError(fmt.Errorf("gh CLI not authenticated. Run: gh auth login"))
			os.Exit(1)
		}
	}

	// Load config
	cfg, err := loadConfigAndLogger(debug)
	if err != nil {
		printError(err)
		os.Exit(1)
	}
	cfg.Debug = reviewDebug

	// Posting threshold: flag > PRR_POST_MIN_SEVERITY > config.
	if postMinSeverityStr == "" {
		postMinSeverityStr = os.Getenv("PRR_POST_MIN_SEVERITY")
	}
	if postMinSeverityStr == "" {
		postMinSeverityStr = cfg.PostMinSeverity
	}
	postMinSeverity, err := review.ParseMinSeverity(postMinSeverityStr)
	if err != nil {
		printError(fmt.Errorf("post-min-severity=%s: %w", postMinSeverityStr, err))
		os.Exit(1)
	}

	// Models come from config / PRR_*_MODEL, already validated.
	strongRef, fastRef := cfg.ModelRefs()

	// Create AI clients
	reviewClient := createAIClient(cfg)

	aoiClient, aoiErr := createAOIClient(cfg)
	if aoiErr != nil {
		// A required check must not pass on a review that silently ran
		// without its pre-scan.
		if ci {
			printError(fmt.Errorf("fast model: %w", aoiErr))
			os.Exit(1)
		}
		log.Printf("AOI client not available: %v", aoiErr)
	}

	aoiCtxLines := resolveAOIContextLines(fastRef.ModelID)

	log.Printf("Starting headless PR review for PR #%s (strong: %s, fast: %s)",
		prNumber, cfg.StrongModel, cfg.FastModel)

	// Plain cancellable context — stalls are now bounded at the HTTP
	// layer (provider RequestTimeout = ai.DefaultRequestTimeout) and
	// per-call retry (ai.RetryTransient) handles transient errors.
	// The previous watchdog ceremony has been retired.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	opts := review.PRReviewOptions{
		PRNumber:           prNumber,
		RepoRoot:           repoRoot,
		NoCache:            noCache,
		NoSynthesis:        noSynth,
		ParallelReviews:    cfg.ParallelReviews,
		AOIContextLines:    aoiCtxLines,
		CustomInstructions: config.LoadCustomInstructions(),
		Debug:              reviewDebug,
		BugPriors:          bugPriors,
		ReviewMode:         reviewMode,
		MinSeverity:        minSeverity,
		Since:              since,
	}

	if ci {
		runReviewCI(ctx, prNumber, reviewClient, aoiClient, opts, postMinSeverity, fastRef.ModelID, strongRef.ModelID)
		return
	}

	// Default: shared progress TUI (same as `prr audit`). Falls back
	// to plain stderr lines in --quiet (no UI) or --debug (so debug
	// output isn't clobbered by alt-screen animations).
	var result *review.PRReviewResult
	if quiet || reviewDebug {
		if !quiet {
			// Mirror `prr audit`'s RunPlain header so the stderr
			// stream is self-describing — useful when piping to logs.
			fmt.Fprintf(os.Stderr, "\n  review: %s  aoi: %s\n\n", cfg.StrongModel, cfg.FastModel)
		}
		result, err = review.RunPRReview(ctx, reviewClient, aoiClient, opts, func(phase, msg string) {
			if !quiet {
				fmt.Fprintf(os.Stderr, "[%s] %s\n", phase, msg)
			}
		})
	} else {
		headerInfo := fmt.Sprintf("review: %s  aoi: %s", cfg.StrongModel, cfg.FastModel)
		result, err = review.RunWithUI(ctx, reviewClient, aoiClient, opts, "PR #"+prNumber, headerInfo)
	}
	if errors.Is(err, review.ErrNothingToReview) {
		if !quiet {
			fmt.Fprintf(os.Stderr, "  %s\n\n", cliInfo.Render(err.Error()))
		}
		os.Exit(0)
	}
	if err != nil {
		printError(err)
		os.Exit(1)
	}

	// Auto-persist a timestamped snapshot of the result regardless of
	// --output. The LLM call cost the user real money; throwing the
	// rich result away because they forgot --output was the original
	// gap this branch fixes. --output, when set, still writes to the
	// user-specified path on top of this.
	if result != nil {
		if data, mErr := marshalReviewResult(result); mErr == nil {
			if snapPath, sErr := state.SaveReviewSnapshot(prNumber, data); sErr != nil {
				log.Printf("Warning: review snapshot save failed: %v", sErr)
			} else if !quiet {
				fmt.Fprintf(os.Stderr, "  Snapshot saved to %s\n", cliDim.Render(snapPath))
			}
		} else {
			log.Printf("Warning: review snapshot marshal failed: %v", mErr)
		}
	}

	if quiet && outputPath == "" {
		os.Exit(0)
	}

	if !quiet {
		fmt.Fprintf(os.Stderr, "\n  %s  PR #%s: %s\n\n",
			cliHeader.Render("Review Complete"),
			prNumber,
			cliInfo.Render(result.PR.Title))

		// Print structured review if available
		if result.StructuredReview != nil {
			sr := result.StructuredReview

			// Verdict
			verdictStyle := cliInfo
			switch sr.Verdict {
			case "approve":
				verdictStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#A6E3A1")).Bold(true)
			case "request_changes":
				verdictStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#F38BA8")).Bold(true)
			}
			fmt.Fprintf(os.Stderr, "  %s %s\n\n",
				cliHeader.Render("Verdict:"),
				verdictStyle.Render(sr.Verdict))

			// Summary
			if sr.Summary != "" {
				fmt.Fprintf(os.Stderr, "  %s\n", cliHeader.Render("Summary"))
				fmt.Fprintf(os.Stderr, "  %s\n\n", cliInfo.Render(sr.Summary))
			}

			// Findings
			if len(sr.Findings) > 0 {
				fmt.Fprintf(os.Stderr, "  %s (%d)\n\n", cliHeader.Render("Findings"), len(sr.Findings))
				for _, f := range sr.Findings {
					fmt.Fprintf(os.Stderr, "  %s %s\n",
						sevStyle(f.Severity).Render("["+f.Severity+"]"),
						cliInfo.Render(f.Title))
					if f.File != "" {
						fmt.Fprintf(os.Stderr, "    %s:%d (%s)\n", f.File, f.Line, f.Category)
					}
					if f.Detail != "" {
						fmt.Fprintf(os.Stderr, "    %s\n", cliDim.Render(f.Detail))
					}
					if f.Suggestion != "" {
						fmt.Fprintf(os.Stderr, "    Fix: %s\n", cliDim.Render(f.Suggestion))
					}
					fmt.Fprintln(os.Stderr)
				}
			}

			// Questions for author
			if len(sr.QuestionsForAuthor) > 0 {
				fmt.Fprintf(os.Stderr, "  %s\n", cliHeader.Render("Questions for Author"))
				for i, q := range sr.QuestionsForAuthor {
					fmt.Fprintf(os.Stderr, "  %d. %s\n", i+1, cliInfo.Render(q))
				}
				fmt.Fprintln(os.Stderr)
			}

			// Missing tests
			if len(sr.MissingTests) > 0 {
				fmt.Fprintf(os.Stderr, "  %s\n", cliHeader.Render("Missing Tests"))
				for _, t := range sr.MissingTests {
					fmt.Fprintf(os.Stderr, "  • %s\n", cliInfo.Render(t))
				}
				fmt.Fprintln(os.Stderr)
			}
		} else if result.Review != nil && result.Review.Summary != "" {
			// Fallback: raw summary
			fmt.Fprintf(os.Stderr, "  %s\n\n", cliInfo.Render(result.Review.Summary))
		}

		// Debug-only stats. The default output stays focused on the
		// synthesis verdict + findings + questions + missing tests.
		// AOI/coverage internals are useful for prr development and bug
		// reporting; behind --debug so normal users don't see them.
		if reviewDebug {
			fmt.Fprintf(os.Stderr, "  %s\n", cliHeader.Render("Debug"))
			fmt.Fprintf(os.Stderr, "    files reviewed: %s\n",
				cliInfo.Render(fmt.Sprintf("%d", result.FilesReviewed)))

			if result.StructuredReview != nil && result.StructuredReview.Coverage != nil {
				cov := result.StructuredReview.Coverage
				fmt.Fprintf(os.Stderr, "    coverage: %s\n",
					cliInfo.Render(fmt.Sprintf("%d/%d files reviewed", cov.FilesReviewed, cov.FilesInScope)))
				if n := len(cov.OrphanFiles); n > 0 {
					fmt.Fprintf(os.Stderr, "    orphan files (no AOI generated): %s\n",
						cliInfo.Render(fmt.Sprintf("%d", n)))
					for _, p := range cov.OrphanFiles {
						fmt.Fprintf(os.Stderr, "      %s\n", cliDim.Render(p))
					}
				}
			}

			if len(result.DeepFindings) > 0 {
				fmt.Fprintf(os.Stderr, "    deep findings (pre-synthesis): %s\n",
					cliInfo.Render(fmt.Sprintf("%d", len(result.DeepFindings))))
				renderDeepFindings(result.DeepFindings)
			}
			fmt.Fprintln(os.Stderr)
		}
	}

	// Token / call accounting. Printed outside the --debug block: an
	// 85-file PR can consume a large share of an hourly quota, and the
	// user has no way to see that after the fact unless it is reported
	// by default. --quiet still suppresses it.
	if !quiet {
		printReviewUsageReport(result.Usage, fastRef.ModelID, strongRef.ModelID)
	}

	// Export if requested
	if outputPath != "" {
		if err := exportReviewResult(result, outputPath); err != nil {
			printError(fmt.Errorf("exporting report: %w", err))
			os.Exit(1)
		}
		if !quiet {
			fmt.Fprintf(os.Stderr, "  Report saved to %s\n\n", cliInfo.Render(outputPath))
		}
	}

	// Post findings to GitHub as a single batch review (event=COMMENT)
	// when --post is set. Mirrors the TUI's Ctrl+S batch-submit path.
	if post {
		if result.StructuredReview == nil || len(result.StructuredReview.Findings) == 0 {
			if !quiet {
				fmt.Fprintf(os.Stderr, "  %s no findings to post\n\n", cliDim.Render("--post:"))
			}
		} else if result.PR == nil || result.PR.HeadRefOid == "" {
			printError(fmt.Errorf("--post: missing PR head SHA; cannot anchor inline comments"))
			os.Exit(1)
		} else {
			ok, err := confirmPost(prNumber, result.StructuredReview.Findings, postYes)
			if err != nil {
				printError(err)
				os.Exit(1)
			}
			if !ok {
				fmt.Fprintf(os.Stderr, "  %s post cancelled\n\n", cliDim.Render("--post:"))
			} else {
				var scope review.ReviewScope
				if result.Since != "" {
					scope = review.ReviewScope{Since: result.Since, Files: result.FilesReviewed}
				}
				n, err := review.PostStructuredReview(prNumber, result.PR.HeadRefOid, result.StructuredReview, postMinSeverity, scope)
				if err != nil {
					printError(fmt.Errorf("posting review: %w", err))
					os.Exit(1)
				}
				if !quiet {
					fmt.Fprintf(os.Stderr, "  Posted review with %s inline comment(s) to PR #%s\n\n",
						cliInfo.Render(fmt.Sprintf("%d", n)), prNumber)
				}
			}
		}
	}
}

// runReviewCI is `prr review --ci`: gate, review, post (see
// review.RunCI). Exits non-zero on any failure so the required check
// fails closed.
func runReviewCI(ctx context.Context, prNumber string, reviewClient, aoiClient ai.Client, opts review.PRReviewOptions, postMinSeverity, fastModelID, strongModelID string) {
	trusted := os.Getenv("PRR_CI_REVIEWER")
	if trusted == "" {
		trusted = review.DefaultCIReviewer
	}
	err := review.RunCI(ctx, review.CIRun{
		PR:      prNumber,
		Trusted: trusted,
		GH:      review.GhCI{},
		Review: func(ctx context.Context, since string) (*review.PRReviewResult, error) {
			opts.Since = since
			// Earlier findings shown to an incremental review come only
			// from the trusted identity, like the markers.
			opts.PriorFindingsBy = trusted
			res, err := review.RunPRReview(ctx, reviewClient, aoiClient, opts, func(phase, msg string) {
				fmt.Fprintf(os.Stderr, "[%s] %s\n", phase, msg)
			})
			if res != nil {
				printReviewUsageReport(res.Usage, fastModelID, strongModelID)
			}
			return res, err
		},
		Post: func(headSHA string, sr *state.ReviewOutput, scope review.ReviewScope) (int, error) {
			return review.PostStructuredReview(prNumber, headSHA, sr, postMinSeverity, scope)
		},
		Out: os.Stderr,
	})
	if err != nil {
		printError(fmt.Errorf("--ci: %w", err))
		os.Exit(1)
	}
}

// printReviewUsageReport renders the per-phase token/call breakdown for a
// completed review, plus an estimated cost per lane.
//
// Fast and strong are priced separately because they can be different
// models — and reported separately because they are often the SAME model
// (e.g. both claude-code/claude-opus-5-5), which makes the fast
// lane's share of a run invisible in a single total. That share is the
// thing worth seeing: discovery, classification and the AOI pre-scan all
// bill to it.
func printReviewUsageReport(u review.PhaseUsage, fastModelID, strongModelID string) {
	total := u.Total()
	if total.Calls == 0 && total.InputTokens == 0 {
		// Fully cached run — nothing was spent, so say that rather
		// than printing a table of zeros.
		fmt.Fprintf(os.Stderr, "  %s %s\n\n",
			cliDim.Render("[usage]"), cliDim.Render("no LLM calls (fully cached)"))
		return
	}

	fmt.Fprintf(os.Stderr, "  %s\n", cliHeader.Render("Usage"))
	fmt.Fprintln(os.Stderr, cliDim.Render(u.FormatSummary()))

	fast, strong := u.FastPhases(), u.StrongPhases()
	fastCost := laneCostUSD(fast, fastModelID)
	strongCost := laneCostUSD(strong, strongModelID)

	fmt.Fprintf(os.Stderr, "  %s %s\n",
		cliDim.Render("[cost]"),
		cliInfo.Render(fmt.Sprintf("fast %s: %d calls, ~$%.4f | strong %s: %d calls, ~$%.4f | total ~$%.4f",
			fastModelID, fast.Calls, fastCost,
			strongModelID, strong.Calls, strongCost,
			fastCost+strongCost)))

	// Copilot CLI reports what each call was billed in AI credits; that,
	// not the token-price estimate above, is the org's actual cost.
	if total.AICredits > 0 {
		fmt.Fprintf(os.Stderr, "  %s %s\n",
			cliDim.Render("[credits]"),
			cliInfo.Render(fmt.Sprintf("fast: %.2f AI credits | strong: %.2f AI credits | total: %.2f AI credits",
				fast.AICredits, strong.AICredits, total.AICredits)))
	}

	// A truncated call means the turn cap cut an investigation short, so
	// the findings from it are incomplete. Say so plainly — the whole
	// point of capping turns is defeated if the cost saving quietly
	// comes out of recall instead.
	if n := total.TruncatedCalls; n > 0 {
		fmt.Fprintf(os.Stderr, "  %s %s\n",
			cliDim.Render("[warn]"),
			cliWarn.Render(fmt.Sprintf(
				"%d call(s) stopped at the turn cap — their answers are partial, and affected deep reviews were not cached. Raise providers.<provider>.max_turns (or set -1 to uncap).", n)))
	}
	fmt.Fprintln(os.Stderr)
}

// laneCostUSD prices one lane's usage. Providers that report cost
// natively win over the token-price estimate — for the claude-code
// provider neither is meaningful in dollars (it bills against a
// subscription quota, not per token), which is exactly why the call
// counts above are the number to steer by.
func laneCostUSD(u ai.TokenUsage, modelID string) float64 {
	if u.ReportedCostUSD > 0 {
		return u.ReportedCostUSD
	}
	p := audit.DefaultPricing(modelID)
	return float64(u.InputTokens)/1_000_000*p.InputPerMTok +
		float64(u.OutputTokens)/1_000_000*p.OutputPerMTok
}

// confirmPost prompts the user to confirm posting findings to GitHub.
// When yes=true the prompt is skipped. In a non-interactive context
// (stdin is not a TTY) the call fails loudly so a CI job without --yes
// errors immediately instead of blocking forever on a stdin read.
func confirmPost(prNumber string, findings []state.ReviewFinding, yes bool) (bool, error) {
	inline := 0
	for _, f := range findings {
		if f.File != "" && f.Line > 0 {
			inline++
		}
	}
	summary := fmt.Sprintf("%d finding(s), %d inline, severity: %s",
		len(findings), inline, summarizeSeverities(findings))

	if yes {
		fmt.Fprintf(os.Stderr, "  %s %s — posting (--yes)\n\n",
			cliHeader.Render("Review:"), cliInfo.Render(summary))
		return true, nil
	}

	stat, err := os.Stdin.Stat()
	if err != nil || (stat.Mode()&os.ModeCharDevice) == 0 {
		return false, fmt.Errorf("--post requires confirmation; stdin is not a TTY. Re-run with --yes to confirm non-interactively")
	}

	fmt.Fprintf(os.Stderr, "\n  %s %s\n", cliHeader.Render("Review:"), cliInfo.Render(summary))
	fmt.Fprintf(os.Stderr, "  Post to PR #%s? [y/N] ", prNumber)

	reader := bufio.NewReader(os.Stdin)
	line, err := reader.ReadString('\n')
	if err != nil && err != io.EOF {
		return false, fmt.Errorf("reading confirmation: %w", err)
	}
	ans := strings.ToLower(strings.TrimSpace(line))
	return ans == "y" || ans == "yes", nil
}

// summarizeSeverities returns a compact "2 critical · 3 high · 1 med"
// breakdown for the confirmation prompt.
func summarizeSeverities(findings []state.ReviewFinding) string {
	counts := map[string]int{}
	for _, f := range findings {
		counts[f.Severity]++
	}
	var parts []string
	for _, sev := range []string{"critical", "high", "medium", "low", "nit"} {
		if n, ok := counts[sev]; ok {
			label := sev
			if sev == "medium" {
				label = "med"
			}
			parts = append(parts, fmt.Sprintf("%d %s", n, label))
		}
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, " · ")
}

// marshalReviewResult builds the JSON byte payload for a review run.
// Thin wrapper over review.MarshalResultJSON; kept here as the
// callsite-local seam in case main.go needs to add CLI-only fields
// later. Same bytes as the snapshot save path uses, so --output and
// the auto-persisted snapshot are byte-identical.
func marshalReviewResult(result *review.PRReviewResult) ([]byte, error) {
	return review.MarshalResultJSON(result.PR, result.FilesReviewed, result.StructuredReview, result.DeepFindings, result.Usage)
}

// exportReviewResult writes the review result to a JSON file.
func exportReviewResult(result *review.PRReviewResult, path string) error {
	b, err := marshalReviewResult(result)
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0644)
}

func printReviewUsage() {
	logo := lipgloss.NewStyle().Foreground(lipgloss.Color("#89B4FA")).Bold(true)
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("#7F849C"))

	fmt.Fprintf(os.Stderr, "\n  %s %s  %s\n\n",
		logo.Render("prr review"),
		dim.Render(version.Current()),
		dim.Render("— headless PR review"))
	fmt.Fprintf(os.Stderr, "  %s  prr review <number> [flags]\n\n",
		dim.Render("Usage:"))
	fmt.Fprintf(os.Stderr, "  %s\n", dim.Render("Flags:"))
	fmt.Fprintf(os.Stderr, "    --output=<path>      Export report to JSON file\n")
	fmt.Fprintf(os.Stderr, "    --no-cache           Ignore cached results\n")
	fmt.Fprintf(os.Stderr, "    --no-synthesis       Skip synthesis phase\n")
	fmt.Fprintf(os.Stderr, "    --quiet, -q          Suppress terminal output (use with --output)\n")
	fmt.Fprintf(os.Stderr, "    --debug              Print LLM tool calls, user messages, and responses\n")
	fmt.Fprintf(os.Stderr, "                         (compact by default; PRR_DEBUG_VERBOSE=1 for full prompts)\n")
	fmt.Fprintf(os.Stderr, "    --bug-priors         Inject recent fix-shaped commits as known-failure priors\n")
	fmt.Fprintf(os.Stderr, "    --review-mode=<mode> full (default) reviews every file; aoi-only skips files without AOIs\n")
	fmt.Fprintf(os.Stderr, "    --post               Post findings to GitHub as a batch review (event=COMMENT)\n")
	fmt.Fprintf(os.Stderr, "    --yes, -y            Skip the confirmation prompt for --post (required in non-TTY contexts)\n")
	fmt.Fprintf(os.Stderr, "    --post-min-severity=<lvl> Post findings below <lvl> in a collapsed list in the review\n")
	fmt.Fprintf(os.Stderr, "                         body instead of inline comments (env PRR_POST_MIN_SEVERITY)\n")
	fmt.Fprintf(os.Stderr, "    --since=<sha>        Review only the PR changes made since commit <sha> (must be an\n")
	fmt.Fprintf(os.Stderr, "                         ancestor of the PR head); findings elsewhere are dropped\n")
	fmt.Fprintf(os.Stderr, "    --ci                 Required-check mode for GitHub Actions: implies --post --yes;\n")
	fmt.Fprintf(os.Stderr, "                         skips drafts, fails forks, reviews the whole PR once, then\n")
	fmt.Fprintf(os.Stderr, "                         each push incrementally; fails closed on any error\n")
	fmt.Fprintf(os.Stderr, "    --min-severity=<lvl> Drop deep-review findings below <lvl> before recheck\n")
	fmt.Fprintf(os.Stderr, "                         and later phases (critical|high|medium|low|nit)\n\n")
}

func createAIClient(cfg *config.Config) ai.Client {
	ref, err := config.ParseModelRef(cfg.StrongModel)
	if err != nil {
		printError(fmt.Errorf("invalid strong_model: %w", err))
		os.Exit(1)
	}

	apiKey := cfg.APIKeyFor(ref.Provider)
	// Keyless providers (e.g. claude-code) authenticate via their own
	// CLI; prr does not need an API key for them. The factory will
	// detect availability and surface an error if the CLI isn't on PATH.
	if !config.IsKeylessProvider(ref.Provider) && (apiKey == "" || apiKey == "YOUR_API_KEY") {
		printError(fmt.Errorf("no API key configured for provider %q (used by strong_model %q)", ref.Provider, cfg.StrongModel))
		os.Exit(1)
	}

	toolExec := &ai.ToolExecutor{
		HeadRef: "HEAD",
	}

	// Load per-model tuning (maxOutputTokens, temperature, thinkingBudget)
	models, err := config.LoadModels()
	if err != nil {
		log.Printf("Warning: failed to load models config: %v", err)
	}
	modelCfg := config.GetModelConfig(models, ref.ModelID)

	pc := cfg.ProviderConfigFor(ref.Provider)

	provider, err := ai.NewProvider(ai.ProviderConfig{
		ProviderName:    ref.Provider,
		ModelID:         ref.ModelID,
		APIKey:          apiKey,
		BaseURL:         pc.BaseURL,
		MaxOutputTokens: modelCfg.MaxOutputTokens,
		Temperature:     ai.TempPtr(modelCfg.Temperature),
		ThinkingBudget:  modelCfg.ThinkingBudget.Review,
		Effort:          cfg.StrongEffort,
		MaxTurns:        ai.ResolveMaxTurns(pc.MaxTurns, ai.DefaultReviewMaxTurns),
		MaxAICredits:    pc.MaxAICredits,
	})
	if err != nil {
		// Not log.Fatalf: the log goes to a file, and in CI this reason
		// (e.g. an invalid PRR_REVIEW_EFFORT) must reach the job output.
		printError(fmt.Errorf("failed to create AI provider: %w", err))
		os.Exit(1)
	}

	return ai.NewAgent(provider, toolExec, ai.WithDebugLogger(log.Writer()))
}

// createAOIClient creates a lightweight AI client for the security AOI pre-scan.
// It uses the fast model with no tools — only diff analysis.
func createAOIClient(cfg *config.Config) (ai.Client, error) {
	// PRR_AOI_MODEL is already folded into cfg.FastModel by
	// config.ApplyEnvOverrides (see loadConfigAndLogger).
	fastModel := cfg.FastModel

	ref, err := config.ParseModelRef(fastModel)
	if err != nil {
		return nil, fmt.Errorf("invalid fast_model: %w", err)
	}

	// API key: PRR_AOI_API_KEY env > providers[provider].api_key
	apiKey := cfg.APIKeyFor(ref.Provider)
	if envKey := os.Getenv("PRR_AOI_API_KEY"); envKey != "" {
		apiKey = envKey
	}

	// Keyless providers (e.g. claude-code) authenticate via their own
	// CLI; no key required here.
	if !config.IsKeylessProvider(ref.Provider) && (apiKey == "" || apiKey == "YOUR_API_KEY") {
		return nil, fmt.Errorf("no API key configured for provider %q (used by fast_model %q). Set PRR_AOI_API_KEY or configure providers.%s.api_key", ref.Provider, fastModel, ref.Provider)
	}

	// Load per-model tuning
	models, err := config.LoadModels()
	if err != nil {
		log.Printf("Warning: failed to load models config for AOI: %v", err)
	}
	modelCfg := config.GetModelConfig(models, ref.ModelID)

	pc := cfg.ProviderConfigFor(ref.Provider)

	// Unset falls back to the measured AOI default rather than the
	// provider's per-model default: the pre-scan's cheaper setting is a
	// deliberate choice, not an absence of one.
	fastEffort := cfg.FastEffort
	if fastEffort == "" {
		fastEffort = config.DefaultFastEffort
	}

	provider, err := ai.NewProvider(ai.ProviderConfig{
		ProviderName:    ref.Provider,
		ModelID:         ref.ModelID,
		APIKey:          apiKey,
		BaseURL:         pc.BaseURL,
		MaxOutputTokens: modelCfg.MaxOutputTokens,
		Temperature:     ai.TempPtr(modelCfg.Temperature),
		ThinkingBudget:  modelCfg.ThinkingBudget.Fast,
		Effort:          fastEffort,
		MaxTurns:        ai.ResolveMaxTurns(pc.MaxTurns, ai.DefaultScanMaxTurns),
		MaxAICredits:    pc.MaxAICredits,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create AOI provider: %w", err)
	}

	// AOI client has no tool executor — it only analyzes the diffs passed to it
	return ai.NewAgent(provider, nil, ai.WithDebugLogger(log.Writer())), nil
}

// ── Pre-flight checks ──────────────────────────────────────────────────

func preflight(prNumber string, useChroma bool) error {
	// 1. Check we're inside a git repository
	if err := runSilent("git", "rev-parse", "--git-dir"); err != nil {
		return fmt.Errorf("not a git repository\n  Run prr from inside a git repo that has the PR you want to review")
	}

	// 2. Check gh CLI is installed
	if _, err := exec.LookPath("gh"); err != nil {
		return fmt.Errorf("gh (GitHub CLI) is not installed\n  Install it: https://cli.github.com")
	}

	// 3. Check gh is authenticated
	if err := runSilent("gh", "auth", "status"); err != nil {
		return fmt.Errorf("gh is not authenticated\n  Run: gh auth login")
	}

	// 4. Check delta is installed (skip when using chroma renderer)
	if !useChroma {
		if _, err := exec.LookPath("delta"); err != nil {
			if runtime.GOOS == "linux" {
				if err := offerInstallDelta(); err != nil {
					return err
				}
			} else {
				hint := "Install it:\n"
				switch runtime.GOOS {
				case "darwin":
					hint += "  brew install git-delta"
				default:
					hint += "  See https://github.com/dandavison/delta#installation"
				}
				return fmt.Errorf("delta is not installed\n  %s", hint)
			}
		}
	}

	// 5. Ensure SSH host keys are trusted (prevents interactive prompt during fetch)
	ensureSSHHostKeys()

	// 6. Validate PR number (skip if empty — TUI picker will handle selection)
	if prNumber != "" {
		prNumber = strings.TrimSpace(prNumber)
		if prNumber == "" {
			return fmt.Errorf("PR number cannot be empty")
		}
	}

	return nil
}

// offerInstallDelta prompts the user to install delta on Linux.
func offerInstallDelta() error {
	info := lipgloss.NewStyle().Foreground(lipgloss.Color("#89B4FA")).Bold(true)
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("#7F849C"))

	fmt.Fprintf(os.Stderr, "\n  %s delta (git-delta) is required but not installed.\n",
		info.Render("note:"))

	// Detect package manager and pick install command
	type installer struct {
		check string
		name  string
		args  []string
	}
	installers := []installer{
		{"dnf", "dnf", []string{"install", "-y", "git-delta"}},
		{"pacman", "pacman", []string{"-S", "--noconfirm", "git-delta"}},
	}

	var found *installer

	// On Debian/Ubuntu, delta isn't in default repos — install .deb from GitHub
	if _, err := exec.LookPath("apt-get"); err == nil {
		return installDeltaDeb()
	}

	for i := range installers {
		if _, err := exec.LookPath(installers[i].check); err == nil {
			found = &installers[i]
			break
		}
	}

	if found == nil {
		return fmt.Errorf("delta is not installed\n  Could not detect a supported package manager (apt, dnf, pacman)\n  Install manually: https://github.com/dandavison/delta#installation")
	}

	cmdStr := found.name + " " + strings.Join(found.args, " ")
	fmt.Fprintf(os.Stderr, "  Install now using %s?\n\n", dim.Render(cmdStr))
	fmt.Fprintf(os.Stderr, "  %s ", info.Render("[y/N]"))

	reader := bufio.NewReader(os.Stdin)
	answer, _ := reader.ReadString('\n')
	answer = strings.TrimSpace(strings.ToLower(answer))

	if answer != "y" && answer != "yes" {
		return fmt.Errorf("delta is required to run prr\n  Install it manually: https://github.com/dandavison/delta#installation")
	}

	fmt.Fprintf(os.Stderr, "\n  Installing delta...\n\n")

	// Run with sudo if not root
	var cmd *exec.Cmd
	if os.Getuid() == 0 {
		cmd = exec.Command(found.name, found.args...)
	} else {
		args := append([]string{found.name}, found.args...)
		cmd = exec.Command("sudo", args...)
	}
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("failed to install delta: %v\n  Install it manually: https://github.com/dandavison/delta#installation", err)
	}

	// Verify it worked
	if _, err := exec.LookPath("delta"); err != nil {
		return fmt.Errorf("delta was installed but not found in PATH\n  Try restarting your shell")
	}

	fmt.Fprintf(os.Stderr, "\n  %s\n\n", info.Render("delta installed successfully"))
	return nil
}

// installDeltaDeb downloads and installs the latest delta .deb from GitHub releases.
func installDeltaDeb() error {
	info := lipgloss.NewStyle().Foreground(lipgloss.Color("#89B4FA")).Bold(true)
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("#7F849C"))

	// Map Go arch to delta release arch
	arch := runtime.GOARCH
	var debArch string
	switch arch {
	case "amd64":
		debArch = "amd64"
	case "arm64":
		debArch = "arm64"
	default:
		return fmt.Errorf("delta is not installed\n  No pre-built .deb for %s\n  Install via cargo: cargo install git-delta", arch)
	}

	// Use gh to find the latest release asset URL
	if _, err := exec.LookPath("gh"); err != nil {
		return fmt.Errorf("delta is not installed\n  Install manually: sudo dpkg -i <delta.deb>\n  Download from https://github.com/dandavison/delta/releases")
	}

	fmt.Fprintf(os.Stderr, "  Will download the latest .deb from GitHub and install with dpkg.\n\n")
	fmt.Fprintf(os.Stderr, "  %s ", info.Render("[y/N]"))

	reader := bufio.NewReader(os.Stdin)
	answer, _ := reader.ReadString('\n')
	answer = strings.TrimSpace(strings.ToLower(answer))
	if answer != "y" && answer != "yes" {
		return fmt.Errorf("delta is required to run prr\n  Install it manually: https://github.com/dandavison/delta#installation")
	}

	fmt.Fprintf(os.Stderr, "\n  Fetching latest release...\n")

	// Create a secure temporary directory for the download to prevent
	// symlink/race attacks in the shared /tmp directory.
	tmpDir, err := os.MkdirTemp("", "prr-delta-*")
	if err != nil {
		return fmt.Errorf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	// Get download URL for the matching .deb asset
	pattern := fmt.Sprintf("git-delta_*_%s.deb", debArch)
	cmd := exec.Command("gh", "release", "download", "--repo", "dandavison/delta",
		"--pattern", pattern, "--dir", tmpDir)
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("failed to download delta .deb: %v\n  Install manually: https://github.com/dandavison/delta/releases", err)
	}

	// Find the downloaded file in our isolated temp directory
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		return fmt.Errorf("failed to read temp dir: %v", err)
	}
	var debFile string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "git-delta_") && strings.HasSuffix(e.Name(), "_"+debArch+".deb") {
			debFile = filepath.Join(tmpDir, e.Name())
			break
		}
	}
	if debFile == "" {
		return fmt.Errorf("downloaded .deb not found in %s", tmpDir)
	}

	fmt.Fprintf(os.Stderr, "  Installing %s...\n\n", dim.Render(filepath.Base(debFile)))

	// Install with dpkg
	var dpkg *exec.Cmd
	if os.Getuid() == 0 {
		dpkg = exec.Command("dpkg", "-i", debFile)
	} else {
		dpkg = exec.Command("sudo", "dpkg", "-i", debFile)
	}
	dpkg.Stdout = os.Stderr
	dpkg.Stderr = os.Stderr
	dpkg.Stdin = os.Stdin

	if err := dpkg.Run(); err != nil {
		return fmt.Errorf("failed to install delta: %v\n  Try manually: sudo dpkg -i %s", err, debFile)
	}

	if _, err := exec.LookPath("delta"); err != nil {
		return fmt.Errorf("delta was installed but not found in PATH\n  Try restarting your shell")
	}

	fmt.Fprintf(os.Stderr, "\n  %s\n\n", info.Render("delta installed successfully"))
	return nil
}

// ensureSSHHostKeys checks if the git remote uses SSH and ensures the host key
// is in known_hosts. This prevents an interactive "authenticity of host" prompt
// from breaking the TUI during git fetch.
func ensureSSHHostKeys() {
	// Get the origin remote URL
	cmd := exec.Command("git", "remote", "get-url", "origin")
	out, err := cmd.Output()
	if err != nil {
		return
	}
	url := strings.TrimSpace(string(out))

	// Only relevant for SSH remotes (git@host:... or ssh://...)
	var host string
	if strings.HasPrefix(url, "git@") {
		// git@github.com:user/repo.git
		parts := strings.SplitN(url, ":", 2)
		host = strings.TrimPrefix(parts[0], "git@")
	} else if after, ok := strings.CutPrefix(url, "ssh://"); ok {
		// ssh://git@github.com/user/repo.git
		trimmed := after
		if at := strings.Index(trimmed, "@"); at >= 0 {
			trimmed = trimmed[at+1:]
		}
		host = strings.SplitN(trimmed, "/", 2)[0]
		// Strip port if present
		if colon := strings.Index(host, ":"); colon >= 0 {
			host = host[:colon]
		}
	} else {
		return // HTTPS remote, no SSH host key needed
	}

	if host == "" {
		return
	}

	// Check if host is already in known_hosts
	if runSilent("ssh-keygen", "-F", host) == nil {
		return // Already trusted
	}

	// Scan the host key first so we can show it
	info := lipgloss.NewStyle().Foreground(lipgloss.Color("#89B4FA")).Bold(true)
	warn := lipgloss.NewStyle().Foreground(lipgloss.Color("#FAB387"))
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("#7F849C"))

	scanCmd := exec.Command("ssh-keyscan", "-t", "ed25519,rsa", host)
	keys, err := scanCmd.Output()
	if err != nil || len(keys) == 0 {
		fmt.Fprintf(os.Stderr, "  %s Could not scan SSH host key for %s, git fetch may prompt\n",
			warn.Render("warn:"), host)
		return
	}

	// Show the key fingerprints and ask the user
	fmt.Fprintf(os.Stderr, "\n  %s SSH host key for %s is not in known_hosts.\n\n",
		warn.Render("note:"), host)

	// Compute and display fingerprints
	for line := range strings.SplitSeq(strings.TrimSpace(string(keys)), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fpCmd := exec.Command("ssh-keygen", "-lf", "-")
		fpCmd.Stdin = strings.NewReader(line + "\n")
		fp, err := fpCmd.Output()
		if err == nil {
			fmt.Fprintf(os.Stderr, "  %s\n", dim.Render(strings.TrimSpace(string(fp))))
		}
	}

	fmt.Fprintf(os.Stderr, "\n  Add to ~/.ssh/known_hosts? %s ", info.Render("[y/N]"))

	reader := bufio.NewReader(os.Stdin)
	answer, _ := reader.ReadString('\n')
	answer = strings.TrimSpace(strings.ToLower(answer))

	if answer != "y" && answer != "yes" {
		fmt.Fprintf(os.Stderr, "\n  %s Skipped. git fetch may fail with a host key prompt.\n\n",
			warn.Render("warn:"))
		return
	}

	// Ensure ~/.ssh exists. Each failure is surfaced to stderr (not
	// just log.Printf) so the user can see WHY the host was not
	// added — otherwise they retry git, get the same prompt, and
	// have no idea the previous attempt failed on permissions or a
	// read-only home.
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "  %s could not resolve home dir: %v\n", warn.Render("err:"), err)
		return
	}
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0700); err != nil {
		fmt.Fprintf(os.Stderr, "  %s could not create %s: %v\n", warn.Render("err:"), sshDir, err)
		return
	}

	knownHosts := filepath.Join(sshDir, "known_hosts")
	f, err := os.OpenFile(knownHosts, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		fmt.Fprintf(os.Stderr, "  %s could not open %s: %v\n", warn.Render("err:"), knownHosts, err)
		return
	}
	defer f.Close()
	if _, err := f.Write(keys); err != nil {
		fmt.Fprintf(os.Stderr, "  %s could not write %s: %v\n", warn.Render("err:"), knownHosts, err)
		return
	}

	fmt.Fprintf(os.Stderr, "  %s %s added to %s\n\n", info.Render("done:"), host, knownHosts)
}

func runSilent(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdout = nil
	cmd.Stderr = nil
	return cmd.Run()
}

// ── Styled CLI output ──────────────────────────────────────────────────

// CLI output styles (shared between audit and review commands).
var (
	cliHeader = lipgloss.NewStyle().Foreground(lipgloss.Color("#89B4FA")).Bold(true)
	cliInfo   = lipgloss.NewStyle().Foreground(lipgloss.Color("#CDD6F4"))
	cliDim    = lipgloss.NewStyle().Foreground(lipgloss.Color("#7F849C"))
	cliWarn   = lipgloss.NewStyle().Foreground(lipgloss.Color("#FAB387"))
	sevStyles = map[string]lipgloss.Style{
		"critical": lipgloss.NewStyle().Foreground(lipgloss.Color("#F38BA8")).Bold(true),
		"high":     lipgloss.NewStyle().Foreground(lipgloss.Color("#FAB387")).Bold(true),
		"medium":   lipgloss.NewStyle().Foreground(lipgloss.Color("#F9E2AF")),
		"low":      lipgloss.NewStyle().Foreground(lipgloss.Color("#A6E3A1")),
	}
)

// sevStyle returns the lipgloss style for a severity level.
func sevStyle(severity string) lipgloss.Style {
	if s, ok := sevStyles[severity]; ok {
		return s
	}
	return sevStyles["low"]
}

// renderDeepFindings prints DeepFinding entries to stderr.
func renderDeepFindings(findings []state.DeepFinding) {
	for _, f := range findings {
		fmt.Fprintf(os.Stderr, "  %s %s\n",
			sevStyle(f.Severity).Render("["+f.Severity+"]"),
			cliInfo.Render(f.Title))
		fmt.Fprintf(os.Stderr, "    %s:%s (%s/%s)\n",
			f.File, f.Lines, f.Category, f.Subcategory)
		if f.Description != "" {
			fmt.Fprintf(os.Stderr, "    %s\n", cliDim.Render(f.Description))
		}
		if !f.Trigger.IsZero() {
			if f.Trigger.Repro != "" {
				fmt.Fprintf(os.Stderr, "    Trigger: %s\n", cliDim.Render(f.Trigger.Repro))
			}
			if f.Trigger.Observable != "" {
				fmt.Fprintf(os.Stderr, "    Observable: %s\n", cliDim.Render(f.Trigger.Observable))
			}
		}
		if f.Suggestion != "" {
			fmt.Fprintf(os.Stderr, "    Fix: %s\n", cliDim.Render(f.Suggestion))
		}
		fmt.Fprintln(os.Stderr)
	}
}

// loadConfigAndLogger loads the config (file + PRR_*_MODEL overrides),
// sets debug mode, and initializes the logger. An unusable config is an
// error in a non-interactive run; in a terminal the user is offered the
// model selector first (see resolveRunConfig).
func loadConfigAndLogger(debug bool) (*config.Config, error) {
	path, err := config.DefaultConfigPath()
	if err != nil {
		return nil, err
	}
	cfg, err := resolveRunConfig(path, isInteractive(), os.Stdin, os.Stderr, runModelSetup)
	if err != nil {
		return nil, err
	}
	cfg.Debug = debug

	if err := initLogger(); err != nil {
		return nil, fmt.Errorf("failed to initialize logger: %w", err)
	}
	return cfg, nil
}

// resolveAOIModelName determines the AOI model name for display/profile lookup.
// Returns "disabled" if aoiClient is nil.
func resolveAOIModelName(aoiClient ai.Client, cfg *config.Config) string {
	if aoiClient == nil {
		return "disabled"
	}
	if mi, ok := aoiClient.(ai.ModelInfo); ok {
		return mi.ModelName()
	}
	if ref, err := config.ParseModelRef(cfg.FastModel); err == nil {
		return ref.ModelID
	}
	return "disabled"
}

// resolveAOIContextLines returns the AOI context lines for the given model ID
// from the model config. Falls back to 3.
func resolveAOIContextLines(modelID string) int {
	if modelID == "disabled" {
		return 3
	}
	models, err := config.LoadModels()
	if err != nil {
		return 3
	}
	return config.GetModelConfig(models, modelID).ResolvedAOIContextLines()
}

func printUsage() {
	logo := lipgloss.NewStyle().Foreground(lipgloss.Color("#89B4FA")).Bold(true)
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("#7F849C"))

	fmt.Fprintf(os.Stderr, "\n  %s %s  %s\n\n",
		logo.Render("prr"),
		dim.Render(version.Current()),
		dim.Render("— review PRs in your terminal"))
	fmt.Fprintf(os.Stderr, "  %s  prr [pr_number]\n",
		dim.Render("Usage:"))
	fmt.Fprintf(os.Stderr, "  %s  prr review <number> [flags]\n",
		dim.Render("      "))
	fmt.Fprintf(os.Stderr, "  %s  prr audit [flags]\n",
		dim.Render("      "))
	fmt.Fprintf(os.Stderr, "  %s  prr config\n",
		dim.Render("      "))
	fmt.Fprintf(os.Stderr, "  %s  prr update [--check] [--force]\n\n",
		dim.Render("      "))
	fmt.Fprintf(os.Stderr, "  %s  prr 42            Review PR #42 (interactive TUI)\n",
		dim.Render(""))
	fmt.Fprintf(os.Stderr, "  %s  prr               Pick from open PRs\n",
		dim.Render(""))
	fmt.Fprintf(os.Stderr, "  %s  prr review 42     Headless PR review (prints to terminal)\n",
		dim.Render(""))
	fmt.Fprintf(os.Stderr, "  %s  prr audit         Full-project code audit\n",
		dim.Render(""))
	fmt.Fprintf(os.Stderr, "  %s  prr config        Choose models and set up provider credentials\n",
		dim.Render(""))
	fmt.Fprintf(os.Stderr, "  %s  prr update        Install the latest release (verified)\n",
		dim.Render(""))
	fmt.Fprintf(os.Stderr, "  %s  prr --chroma      Use experimental chroma renderer (no delta needed)\n\n",
		dim.Render(""))
}

func printError(err error) {
	errLabel := lipgloss.NewStyle().
		Foreground(lipgloss.Color("#F38BA8")).
		Bold(true)
	msg := lipgloss.NewStyle().
		Foreground(lipgloss.Color("#CDD6F4"))
	hint := lipgloss.NewStyle().
		Foreground(lipgloss.Color("#7F849C"))

	lines := strings.Split(err.Error(), "\n")
	fmt.Fprintf(os.Stderr, "\n  %s %s\n",
		errLabel.Render("error:"),
		msg.Render(lines[0]))
	for _, line := range lines[1:] {
		fmt.Fprintf(os.Stderr, "         %s\n", hint.Render(line))
	}
	fmt.Fprintln(os.Stderr)
}

// ── Logger ─────────────────────────────────────────────────────────────

func initLogger() error {
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		cacheDir = os.TempDir()
	}
	logDir := filepath.Join(cacheDir, "prr")

	if err := os.MkdirAll(logDir, 0755); err != nil {
		return err
	}

	logFile := filepath.Join(logDir, "debug.log")
	// NOTE: We intentionally don't close the log file; the OS reclaims it on exit.
	// tea.LogToFile sets log output globally, so it must stay open for the process lifetime.
	_, err = tea.LogToFile(logFile, "debug")
	return err
}
