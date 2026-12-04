package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/andreujuanc/prr/internal/ai"
	"github.com/andreujuanc/prr/internal/config"

	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
)

// Model configuration: the `prr config` command and the first-run check
// shared by the TUI, `prr review` and `prr audit`.
//
// The rule throughout: nothing is written to ~/.config/prr unless the
// user picks "Save" in the selector's final step. Env overrides
// (PRR_REVIEW_MODEL / PRR_AOI_MODEL) and in-memory legacy migration are
// never persisted on their own.

// errSetupCancelled is returned when the user backs out of the selector.
var errSetupCancelled = errors.New("setup cancelled — nothing was saved")

// claudeCodeEffortLevels are the --effort values offered for claude-code
// slots (see ai.ValidClaudeCodeEffort).
var claudeCodeEffortLevels = []string{"low", "medium", "high", "xhigh", "max"}

// copilotCLIEffortLevels are the --reasoning-effort values offered for
// copilot-cli slots (see ai.ValidCopilotCLIEffort).
var copilotCLIEffortLevels = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// effortLevels returns the effort values the provider of a model ref
// accepts, or nil when it has no effort setting.
func effortLevels(ref string) []string {
	switch {
	case strings.HasPrefix(ref, "claude-code/"):
		return claudeCodeEffortLevels
	case strings.HasPrefix(ref, "copilot-cli/"):
		return copilotCLIEffortLevels
	}
	return nil
}

// modelSetupFunc runs the interactive selector on cfg and returns the
// config to use. allowRunOnly adds a "use for this run only" choice next
// to "save".
type modelSetupFunc func(cfg *config.Config, path string, allowRunOnly bool) (*config.Config, error)

// isInteractive reports whether prr can prompt: both stdin and stdout
// must be terminals (huh renders to stdout and reads stdin).
func isInteractive() bool {
	for _, f := range []*os.File{os.Stdin, os.Stdout} {
		st, err := f.Stat()
		if err != nil || st.Mode()&os.ModeCharDevice == 0 {
			return false
		}
	}
	return true
}

// withConfigHint appends the "how to fix it" pointer to a config problem.
func withConfigHint(err error) error {
	return fmt.Errorf("%w\nRun `prr config` to fix it (headless/CI: set PRR_REVIEW_MODEL and PRR_AOI_MODEL).", err)
}

// resolveRunConfig loads the configuration for a run (TUI, review,
// audit): the config file, then the env overrides, then validation.
//
// When the result is unusable it reports what is wrong and how to fix
// it. Non-interactive callers get that as an error (the caller exits
// non-zero). Interactive callers are offered the selector right away;
// whether its choice is saved is still the user's call.
func resolveRunConfig(path string, interactive bool, in io.Reader, out io.Writer, setup modelSetupFunc) (*config.Config, error) {
	raw, err := config.LoadRawFrom(path)
	if err != nil {
		// The selector could only save by overwriting a file it cannot
		// parse, so point at the file instead of offering it.
		return nil, fmt.Errorf("%w\nFix or remove %s, then run `prr config`.", err, path)
	}

	cfg := cloneConfig(raw)
	cfg.ApplyEnvOverrides()
	verr := cfg.Validate()
	if verr == nil {
		return cfg, nil
	}
	if !interactive {
		return nil, withConfigHint(verr)
	}

	printError(withConfigHint(verr))
	if !askYesNo(in, out, "  Run `prr config` now? [Y/n] ") {
		return nil, errors.New("no usable model configuration\nRun `prr config` when you are ready.")
	}
	// The selector starts from the file's values, not the env
	// overrides, so a save never captures PRR_*_MODEL.
	chosen, err := setup(raw, path, true)
	if err != nil {
		return nil, err
	}
	if err := chosen.Validate(); err != nil {
		return nil, withConfigHint(err)
	}
	return chosen, nil
}

// askYesNo prints prompt and reads one line; empty input means yes.
func askYesNo(in io.Reader, out io.Writer, prompt string) bool {
	fmt.Fprint(out, prompt)
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && line == "" {
		fmt.Fprintln(out)
		return false
	}
	ans := strings.ToLower(strings.TrimSpace(line))
	return ans == "" || ans == "y" || ans == "yes"
}

// cloneConfig copies cfg deeply enough that edits to the copy (model
// slots, provider credentials) leave the original untouched.
func cloneConfig(cfg *config.Config) *config.Config {
	c := *cfg
	c.Providers = make(map[string]config.ProviderConfig, len(cfg.Providers))
	for k, v := range cfg.Providers {
		c.Providers[k] = v
	}
	return &c
}

// ── prr config ─────────────────────────────────────────────────────────

func runConfig() {
	logo := lipgloss.NewStyle().Foreground(lipgloss.Color("#89B4FA")).Bold(true)
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("#7F849C"))
	info := lipgloss.NewStyle().Foreground(lipgloss.Color("#CDD6F4"))

	fmt.Fprintf(os.Stderr, "\n  %s %s\n\n",
		logo.Render("prr config"),
		dim.Render("— choose models and set up providers"))

	path, err := config.DefaultConfigPath()
	if err != nil {
		printError(err)
		os.Exit(1)
	}
	cfg, err := config.LoadRawFrom(path)
	if err != nil {
		printError(fmt.Errorf("%w\nFix or remove the file, then run `prr config` again.", err))
		os.Exit(1)
	}
	if !isInteractive() {
		printError(errors.New("prr config needs an interactive terminal\nFor headless/CI runs, set PRR_REVIEW_MODEL and PRR_AOI_MODEL instead."))
		os.Exit(1)
	}

	// Show current state
	orUnset := func(s string) string {
		if s == "" {
			return dim.Render("(not set)")
		}
		return logo.Render(s)
	}
	fmt.Fprintf(os.Stderr, "  %s %s\n", info.Render("Config file: "), dim.Render(path))
	fmt.Fprintf(os.Stderr, "  %s %s%s\n", info.Render("Strong model:"), orUnset(cfg.StrongModel), effortSuffix(cfg.StrongEffort))
	fmt.Fprintf(os.Stderr, "  %s %s%s\n", info.Render("Fast model:  "), orUnset(cfg.FastModel), effortSuffix(cfg.FastEffort))
	fmt.Fprintf(os.Stderr, "  %s\n", dim.Render("Configured providers:"))
	if len(cfg.Providers) == 0 {
		fmt.Fprintf(os.Stderr, "    %s\n", dim.Render("(none)"))
	} else {
		for name, pc := range cfg.Providers {
			fmt.Fprintf(os.Stderr, "    %s %s\n", info.Render(name), dim.Render(providerCredentialSummary(pc)))
		}
	}
	fmt.Fprintf(os.Stderr, "\n")

	verr := cfg.Validate()
	if verr != nil && !errors.Is(verr, config.ErrNoModel) {
		printError(verr)
	}

	// With a working setup, the user may only want to rotate a key;
	// otherwise go straight to choosing models.
	action := "models"
	if verr == nil {
		actionForm := huh.NewForm(
			huh.NewGroup(
				huh.NewSelect[string]().
					Title("What would you like to do?").
					Options(
						huh.NewOption("Choose models (strong / fast)", "models"),
						huh.NewOption("Add or update a provider credential", "creds"),
					).
					Value(&action),
			),
		).WithTheme(darkCatppuccin)
		if err := actionForm.Run(); err != nil {
			fmt.Fprintf(os.Stderr, "  %s\n\n", dim.Render("Nothing was saved."))
			return
		}
	}

	switch action {
	case "models":
		_, err = runModelSetup(cfg, path, false)
	case "creds":
		updated := cloneConfig(cfg)
		if !runConfigAdd(updated) {
			err = errSetupCancelled
		} else {
			_, err = confirmAndSave(cfg, updated, path, false)
		}
	}
	if errors.Is(err, errSetupCancelled) {
		fmt.Fprintf(os.Stderr, "\n  %s\n\n", dim.Render("Nothing was saved."))
		return
	}
	if err != nil {
		printError(err)
		os.Exit(1)
	}
}

func effortSuffix(effort string) string {
	if effort == "" {
		return ""
	}
	return lipgloss.NewStyle().Foreground(lipgloss.Color("#7F849C")).Render("  (effort: " + effort + ")")
}

func providerCredentialSummary(pc config.ProviderConfig) string {
	switch {
	case pc.APIKey != "":
		return maskKey(pc.APIKey)
	case pc.UseCLI:
		return "(uses its own CLI auth)"
	default:
		return "(no key)"
	}
}

// runModelSetup is the model selector: strong slot, fast slot, effort
// for claude-code / copilot-cli slots, credentials for providers that need them, then
// a summary and an explicit save / run-only / cancel choice. Current
// values are preselected. It edits a copy; base is never modified.
func runModelSetup(base *config.Config, path string, allowRunOnly bool) (*config.Config, error) {
	cfg := cloneConfig(base)
	bench, _ := config.LoadBenchmarkResults("aoi")

	strongOpts := selectableModels(cfg, config.ReviewModels(), func(m config.KnownModel) string {
		return config.FormatModelLabel(m, bench)
	})
	fastOpts := selectableModels(cfg, config.AOIModels(), func(m config.KnownModel) string {
		return config.FormatAOIModelLabel(m, bench)
	})
	if len(strongOpts) == 0 || len(fastOpts) == 0 {
		return nil, errors.New("no models available to choose from")
	}

	strong := preselect(cfg, strongOpts, cfg.StrongModel, "strong_model")
	fast := preselect(cfg, fastOpts, cfg.FastModel, "fast_model")
	strongEffort := cfg.StrongEffort
	fastEffort := cfg.FastEffort

	isClaudeCode := func(ref string) bool { return strings.HasPrefix(ref, "claude-code/") }
	isCopilotCLI := func(ref string) bool { return strings.HasPrefix(ref, "copilot-cli/") }
	form := huh.NewForm(
		huh.NewGroup(
			huh.NewSelect[string]().
				Title("Strong model").
				Description("Deep review, re-review and synthesis").
				Options(strongOpts...).
				Value(&strong),
		),
		huh.NewGroup(
			huh.NewSelect[string]().
				Title("Strong model effort").
				Description("Claude Code --effort for deep review").
				Options(effortOptions("default (medium for Opus, low for Sonnet, CLI default otherwise)", claudeCodeEffortLevels)...).
				Value(&strongEffort),
		).WithHideFunc(func() bool { return !isClaudeCode(strong) }),
		huh.NewGroup(
			huh.NewSelect[string]().
				Title("Strong model effort").
				Description("Copilot CLI --reasoning-effort for deep review").
				Options(effortOptions("default (model default)", copilotCLIEffortLevels)...).
				Value(&strongEffort),
		).WithHideFunc(func() bool { return !isCopilotCLI(strong) }),
		huh.NewGroup(
			huh.NewSelect[string]().
				Title("Fast model").
				Description("Discovery and AOI pre-scan").
				Options(fastOpts...).
				Value(&fast),
		),
		huh.NewGroup(
			huh.NewSelect[string]().
				Title("Fast model effort").
				Description("Claude Code --effort for the AOI pre-scan").
				Options(effortOptions("default ("+config.DefaultFastEffort+")", claudeCodeEffortLevels)...).
				Value(&fastEffort),
		).WithHideFunc(func() bool { return !isClaudeCode(fast) }),
		huh.NewGroup(
			huh.NewSelect[string]().
				Title("Fast model effort").
				Description("Copilot CLI --reasoning-effort for the AOI pre-scan").
				Options(effortOptions("default ("+config.DefaultFastEffort+")", copilotCLIEffortLevels)...).
				Value(&fastEffort),
		).WithHideFunc(func() bool { return !isCopilotCLI(fast) }),
	).WithTheme(darkCatppuccin)
	if err := form.Run(); err != nil {
		return nil, errSetupCancelled
	}

	// Effort only applies to providers that have one, and the levels
	// differ; don't carry a stale value over to a provider that ignores
	// or rejects it.
	if !slices.Contains(effortLevels(strong), strongEffort) {
		strongEffort = ""
	}
	if !slices.Contains(effortLevels(fast), fastEffort) {
		fastEffort = ""
	}
	cfg.StrongModel, cfg.StrongEffort = strong, strongEffort
	cfg.FastModel, cfg.FastEffort = fast, fastEffort

	// Credentials for the chosen providers, only where missing.
	for _, ref := range []string{strong, fast} {
		r, err := config.ParseModelRef(ref)
		if err != nil {
			return nil, err
		}
		if !needsCredentials(cfg, r.Provider) {
			continue
		}
		fmt.Fprintf(os.Stderr, "\n  Provider %q needs credentials.\n", r.Provider)
		if !runConfigAddForProvider(cfg, r.Provider) {
			return nil, errSetupCancelled
		}
	}

	return confirmAndSave(base, cfg, path, allowRunOnly)
}

// selectableModels turns known models into selector options, dropping
// keyless providers that are not installed and flagging providers that
// still need credentials (the selector asks for them afterwards).
func selectableModels(cfg *config.Config, models []config.KnownModel, label func(config.KnownModel) string) []huh.Option[string] {
	opts := make([]huh.Option[string], 0, len(models))
	for _, m := range models {
		if config.IsKeylessProvider(m.Provider) {
			detect, ok := config.KeylessProviderAvailable[m.Provider]
			if !ok || detect == nil || !detect() {
				continue
			}
		}
		text := label(m)
		if needsCredentials(cfg, m.Provider) {
			if m.Provider == "github-copilot" {
				text += "  (needs GitHub sign-in)"
			} else {
				text += "  (needs API key)"
			}
		}
		opts = append(opts, huh.NewOption(text, m.Provider+"/"+m.ID))
	}
	return opts
}

func needsCredentials(cfg *config.Config, provider string) bool {
	if config.IsKeylessProvider(provider) {
		return false
	}
	key := cfg.APIKeyFor(provider)
	return key == "" || key == "YOUR_API_KEY"
}

// preselect returns current when it is one of opts, else the first
// option whose provider is ready to use (else simply the first) —
// telling the user when a configured model is no longer offered.
func preselect(cfg *config.Config, opts []huh.Option[string], current, field string) string {
	for _, o := range opts {
		if o.Value == current {
			return current
		}
	}
	if current != "" {
		fmt.Fprintf(os.Stderr, "  %s %q is not available any more; pick a replacement.\n", field, current)
	}
	for _, o := range opts {
		if r, err := config.ParseModelRef(o.Value); err == nil && !needsCredentials(cfg, r.Provider) {
			return o.Value
		}
	}
	return opts[0].Value
}

func effortOptions(defaultLabel string, levels []string) []huh.Option[string] {
	opts := []huh.Option[string]{huh.NewOption(defaultLabel, "")}
	for _, e := range levels {
		opts = append(opts, huh.NewOption(e, e))
	}
	return opts
}

// confirmAndSave shows what will be written and saves only when the user
// picks "Save". With allowRunOnly the user may instead use the choice
// for this run without touching the file.
func confirmAndSave(before, after *config.Config, path string, allowRunOnly bool) (*config.Config, error) {
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("#7F849C"))
	info := lipgloss.NewStyle().Foreground(lipgloss.Color("#CDD6F4"))
	success := lipgloss.NewStyle().Foreground(lipgloss.Color("#A6E3A1"))

	fmt.Fprintf(os.Stderr, "\n  %s %s\n", info.Render("To be saved in"), dim.Render(path))
	for _, line := range configSummary(before, after) {
		fmt.Fprintf(os.Stderr, "    %s\n", line)
	}
	fmt.Fprintln(os.Stderr)

	choice := "save"
	opts := []huh.Option[string]{huh.NewOption("Save", "save")}
	if allowRunOnly {
		opts = append(opts, huh.NewOption("Use for this run only (don't save)", "run"))
	}
	opts = append(opts, huh.NewOption("Cancel", "cancel"))
	form := huh.NewForm(huh.NewGroup(
		huh.NewSelect[string]().Title("Save this configuration?").Options(opts...).Value(&choice),
	)).WithTheme(darkCatppuccin)
	if err := form.Run(); err != nil {
		return nil, errSetupCancelled
	}

	switch choice {
	case "save":
		if err := config.SaveTo(after, path); err != nil {
			return nil, fmt.Errorf("saving config: %w", err)
		}
		fmt.Fprintf(os.Stderr, "  %s\n\n", success.Render("✓ Config saved"))
		return after, nil
	case "run":
		fmt.Fprintf(os.Stderr, "  %s\n\n", dim.Render("Using this choice for this run only; nothing was saved."))
		return after, nil
	default:
		return nil, errSetupCancelled
	}
}

// configSummary lists the managed values of after, marking what changed
// relative to before. Credentials are masked.
func configSummary(before, after *config.Config) []string {
	mark := func(changed bool) string {
		if changed {
			return "  (changed)"
		}
		return ""
	}
	var lines []string
	add := func(key, oldVal, newVal string) {
		if newVal == "" && oldVal == "" {
			return
		}
		shown := newVal
		if shown == "" {
			shown = "(default)"
		}
		lines = append(lines, fmt.Sprintf("%-14s %s%s", key, shown, mark(oldVal != newVal)))
	}
	add("strong_model", before.StrongModel, after.StrongModel)
	add("strong_effort", before.StrongEffort, after.StrongEffort)
	add("fast_model", before.FastModel, after.FastModel)
	add("fast_effort", before.FastEffort, after.FastEffort)
	for name, pc := range after.Providers {
		old := before.Providers[name]
		if pc == old {
			continue
		}
		lines = append(lines, fmt.Sprintf("%-14s %s  (changed)", "providers."+name, providerCredentialSummary(pc)))
	}
	return lines
}

func runConfigAdd(cfg *config.Config) bool {
	providers := config.KnownProviders()
	opts := make([]huh.Option[string], 0, len(providers))
	for _, p := range providers {
		// Hide keyless providers whose detector reports them as
		// unavailable (e.g. claude-code without the CLI on PATH).
		if config.IsKeylessProvider(p) {
			detect, ok := config.KeylessProviderAvailable[p]
			if !ok || detect == nil || !detect() {
				continue
			}
			opts = append(opts, huh.NewOption(p+" (detected, no key needed)", p))
			continue
		}
		opts = append(opts, huh.NewOption(p, p))
	}

	var selected string
	form := huh.NewForm(
		huh.NewGroup(
			huh.NewSelect[string]().
				Title("Which provider?").
				Options(opts...).
				Value(&selected),
		),
	).WithTheme(darkCatppuccin)

	if err := form.Run(); err != nil {
		return false
	}

	return runConfigAddForProvider(cfg, selected)
}

func runConfigAddForProvider(cfg *config.Config, provider string) bool {
	// GitHub Copilot uses OAuth device flow instead of API key input
	if provider == "github-copilot" {
		return runCopilotOAuth(cfg)
	}

	// Claude Code authenticates via its own CLI (subscription / OAuth /
	// ANTHROPIC_API_KEY). We just confirm the binary is available; no
	// key needs to be stored in prr's config. We do write a small
	// marker entry so the user's selection is visible in config.json
	// (otherwise the wizard appears to save nothing for this provider).
	if provider == "claude-code" {
		detect, ok := config.KeylessProviderAvailable[provider]
		if !ok || detect == nil || !detect() {
			printError(fmt.Errorf("claude CLI not found on PATH — install Claude Code first (https://docs.claude.com/claude-code)"))
			return false
		}
		if cfg.Providers == nil {
			cfg.Providers = make(map[string]config.ProviderConfig)
		}
		cfg.Providers["claude-code"] = config.ProviderConfig{UseCLI: true}
		fmt.Fprintf(os.Stderr, "  ✓ claude detected — using its own auth (subscription / OAuth / ANTHROPIC_API_KEY)\n")
		return true
	}

	// Copilot CLI reads a GitHub token from its environment
	// (COPILOT_GITHUB_TOKEN / GH_TOKEN / GITHUB_TOKEN) or its own login.
	if provider == "copilot-cli" {
		detect, ok := config.KeylessProviderAvailable[provider]
		if !ok || detect == nil || !detect() {
			printError(fmt.Errorf("copilot CLI not found on PATH — install it first: npm i -g @github/copilot"))
			return false
		}
		if cfg.Providers == nil {
			cfg.Providers = make(map[string]config.ProviderConfig)
		}
		pc := cfg.Providers["copilot-cli"]
		pc.UseCLI = true
		cfg.Providers["copilot-cli"] = pc
		fmt.Fprintf(os.Stderr, "  ✓ copilot detected — using its own auth (COPILOT_GITHUB_TOKEN / GH_TOKEN / GITHUB_TOKEN, or `copilot login`)\n")
		return true
	}

	// opencode manages its own credentials (`opencode providers`).
	if config.IsKeylessProvider(provider) {
		fmt.Fprintf(os.Stderr, "  %s manages its own credentials; nothing to set up here.\n", provider)
		return true
	}

	var apiKey string
	hint := ""
	switch provider {
	case "gemini":
		hint = "Get your key at https://aistudio.google.com/apikey"
	case "openai":
		hint = "Get your key at https://platform.openai.com/api-keys"
	}

	form := huh.NewForm(
		huh.NewGroup(
			huh.NewInput().
				Title("API Key for " + provider).
				Description(hint).
				Value(&apiKey).
				EchoMode(huh.EchoModePassword),
		),
	).WithTheme(darkCatppuccin)

	if err := form.Run(); err != nil || apiKey == "" {
		return false
	}

	// Validate the key by making a small API request
	fmt.Fprintf(os.Stderr, "  Validating API key...")
	if err := validateAPIKey(provider, apiKey); err != nil {
		fmt.Fprintf(os.Stderr, " ✗\n")
		printError(fmt.Errorf("API key validation failed: %w", err))
		return false
	}
	fmt.Fprintf(os.Stderr, " ✓\n")

	if cfg.Providers == nil {
		cfg.Providers = make(map[string]config.ProviderConfig)
	}
	pc := cfg.Providers[provider]
	pc.APIKey = apiKey
	cfg.Providers[provider] = pc
	return true
}

func runCopilotOAuth(cfg *config.Config) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	fmt.Fprintf(os.Stderr, "\n  Starting GitHub Copilot login...\n")

	auth, err := ai.CopilotRequestDeviceCode(ctx)
	if err != nil {
		printError(fmt.Errorf("failed to start Copilot login: %w", err))
		return false
	}

	fmt.Fprintf(os.Stderr, "\n  1. Open:  %s\n", auth.VerificationURI)
	fmt.Fprintf(os.Stderr, "  2. Enter: %s\n\n", auth.UserCode)
	fmt.Fprintf(os.Stderr, "  Waiting for authorization...")

	token, err := ai.CopilotPollForToken(ctx, auth.DeviceCode, auth.Interval)
	if err != nil {
		fmt.Fprintf(os.Stderr, " ✗\n")
		printError(fmt.Errorf("Copilot login failed: %w", err))
		return false
	}

	fmt.Fprintf(os.Stderr, " ✓\n")

	// Validate the token
	fmt.Fprintf(os.Stderr, "  Validating token...")
	if err := ai.CopilotValidateToken(ctx, token); err != nil {
		fmt.Fprintf(os.Stderr, " ✗\n")
		printError(fmt.Errorf("token validation failed: %w", err))
		return false
	}
	fmt.Fprintf(os.Stderr, " ✓\n")

	if cfg.Providers == nil {
		cfg.Providers = make(map[string]config.ProviderConfig)
	}
	pc := cfg.Providers["github-copilot"]
	pc.APIKey = token
	cfg.Providers["github-copilot"] = pc
	return true
}

func maskKey(key string) string {
	if len(key) <= 8 {
		return "***"
	}
	return key[:4] + "..." + key[len(key)-4:]
}

// validateAPIKey makes a lightweight API call to verify the key is valid.
// Uses the "list models" endpoint which requires auth but no inference.
func validateAPIKey(provider, apiKey string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var url string
	var authHeader string
	var authValue string

	switch provider {
	case "gemini":
		url = "https://generativelanguage.googleapis.com/v1beta/models"
		authHeader = "x-goog-api-key"
		authValue = apiKey
	case "openai":
		url = "https://api.openai.com/v1/models"
		authHeader = "Authorization"
		authValue = "Bearer " + apiKey
	case "github-copilot":
		// Copilot validation is handled in runCopilotOAuth, not here.
		return nil
	default:
		return fmt.Errorf("unknown provider %q", provider)
	}

	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	req.Header.Set(authHeader, authValue)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusOK {
		return nil
	}

	// Surface only the status code in the user-visible error. Raw
	// provider response bodies sometimes echo back the rejected API
	// key, account metadata, or internal IDs — none of which we want
	// printed to stderr. The body is drained into a debug log only.
	_, _ = io.Copy(io.Discard, resp.Body)
	return fmt.Errorf("HTTP %d (response body suppressed; check provider dashboard for details)", resp.StatusCode)
}
