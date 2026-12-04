package config

import (
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/andreujuanc/prr/internal/pipe"
)

// ModelRef is a parsed "provider/model-id" reference.
type ModelRef struct {
	Provider string // e.g. "gemini", "openai", "github-copilot"
	ModelID  string // e.g. "gemini-3.1-flash-lite"
}

// String returns the canonical "provider/model-id" format.
func (r ModelRef) String() string {
	return r.Provider + "/" + r.ModelID
}

// ParseModelRef parses a "provider/model-id" string into a ModelRef.
// Returns an error if the format is invalid.
func ParseModelRef(s string) (ModelRef, error) {
	idx := strings.Index(s, "/")
	if idx <= 0 || idx == len(s)-1 {
		return ModelRef{}, fmt.Errorf("invalid model reference %q — expected \"provider/model-id\" format (e.g. \"gemini/gemini-3.1-flash-lite\")", s)
	}
	return ModelRef{
		Provider: s[:idx],
		ModelID:  s[idx+1:],
	}, nil
}

// DefaultFastEffort pins the reasoning effort for the AOI pre-scan when
// Config.FastEffort is unset.
//
// A 4-rep AOI benchmark on Opus 5 found low and medium tied on coverage —
// 87.0% mean each, both swinging 76-96% run to run — while low was cheaper
// and ~25% quicker in every paired rep. AOI is a recall-biased pre-filter,
// so the cheaper setting wins when coverage is a wash. Only Opus 5 was
// measured; other Claude models inherit this untested.
//
// The strong slot has no equivalent constant: leaving it empty falls
// through to claude-code's per-model default (medium for Opus), which
// carries its own measured rationale in internal/ai/claudecode.go.
const DefaultFastEffort = "low"

// DefaultParallelReviews is the number of concurrent batch reviews used
// when parallel_reviews is unset. It is applied in memory only.
const DefaultParallelReviews = 3

// Config holds the application configuration.
//
// Models are specified in "provider/model-id" format (e.g. "gemini/gemini-3.1-pro-preview").
// This allows mixing providers — e.g. a Gemini fast model with a GitHub Copilot strong model.
type Config struct {
	// StrongModel is the "provider/model" ref for deep review, re-review, and synthesis phases.
	StrongModel string `json:"strong_model"`
	// FastModel is the "provider/model" ref for discovery and AOI phases.
	FastModel string `json:"fast_model,omitempty"`

	// StrongEffort and FastEffort pin the reasoning-effort level for the
	// corresponding model slot, on providers that expose one (currently
	// claude-code's --effort: low, medium, high, xhigh, max; and
	// copilot-cli's --reasoning-effort: none, minimal, low, medium, high,
	// xhigh, max).
	//
	// Effort belongs to the slot rather than the provider because the two
	// lanes want different values for the same model: deep review pays for
	// depth, while the AOI pre-scan is a recall-biased pre-filter that
	// measured no better at medium than at low. A single provider-level
	// setting could not express that.
	//
	// Empty means "use the built-in default for that slot" — see
	// DefaultFastEffort and, for the strong slot, claude-code's per-model
	// default. PRR_REVIEW_EFFORT / PRR_AOI_EFFORT override them per run
	// (the no-config path for CI); PRR_CLAUDE_EFFORT overrides both for
	// claude-code.
	StrongEffort string `json:"strong_effort,omitempty"`
	FastEffort   string `json:"fast_effort,omitempty"`

	// PostMinSeverity is the posting threshold for `prr review --post` /
	// `--ci`: findings below it go into a collapsed list in the review
	// body instead of inline comments. Empty posts everything inline.
	// The --post-min-severity flag and PRR_POST_MIN_SEVERITY override it.
	PostMinSeverity string `json:"post_min_severity,omitempty"`

	Theme           string                    `json:"theme,omitempty"`            // UI theme ID
	ParallelReviews int                       `json:"parallel_reviews,omitempty"` // number of concurrent batch reviews (default 3)
	Pipes           []pipe.Target             `json:"pipes,omitempty"`            // external process pipe targets
	Providers       map[string]ProviderConfig `json:"providers,omitempty"`        // per-provider configs
	Debug           bool                      `json:"-"`                          // set via --debug flag, not persisted
}

// ProviderConfig holds credentials and settings for a single provider.
type ProviderConfig struct {
	APIKey  string `json:"api_key,omitempty"`
	BaseURL string `json:"base_url,omitempty"` // optional endpoint override

	// UseCLI marks providers whose auth and invocation are delegated to
	// an external CLI binary (claude-code, copilot-cli). It's a
	// documentation marker rather than a switch — the actual detection
	// uses exec.LookPath at runtime via KeylessProviderAvailable. The
	// wizard writes UseCLI:true so the user sees their selection
	// persisted in config.json instead of an empty {} object.
	UseCLI bool `json:"use_cli,omitempty"`

	// MaxTurns caps the internal tool loop for providers that run their
	// own (currently claude-code's --max-turns). 0 means "use prr's
	// per-phase default"; -1 (ai.MaxTurnsUncapped) means "no cap",
	// which is the CLI's own behaviour and lets one review call explore
	// without bound. Raise this if a run reports truncated calls.
	MaxTurns int `json:"max_turns,omitempty"`

	// MaxAICredits caps the AI credits of one copilot-cli call (one CLI
	// session) via --max-ai-credits. 0 means no cap; the CLI rejects
	// values below 30. PRR_COPILOT_MAX_AI_CREDITS overrides it.
	MaxAICredits int `json:"max_ai_credits,omitempty"`
}

// ProviderConfigFor returns the ProviderConfig for the given provider name, if any.
func (c *Config) ProviderConfigFor(provider string) ProviderConfig {
	if c.Providers != nil {
		if pc, ok := c.Providers[provider]; ok {
			return pc
		}
	}
	return ProviderConfig{}
}

// APIKeyFor returns the API key for the given provider.
// Returns empty string if no key is configured.
func (c *Config) APIKeyFor(provider string) string {
	if c.Providers != nil {
		if pc, ok := c.Providers[provider]; ok {
			return pc.APIKey
		}
	}
	return ""
}

// DefaultConfigPath returns ~/.config/prr/config.json
func DefaultConfigPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot determine home directory: %w", err)
	}
	return filepath.Join(home, ".config", "prr", "config.json"), nil
}

// Load reads the config from the default path and validates it.
// It never writes: a missing file is reported (see Validate), not created.
func Load() (*Config, error) {
	path, err := DefaultConfigPath()
	if err != nil {
		return nil, err
	}
	return LoadFrom(path)
}

// LoadFrom reads and validates config from a specific path. Legacy
// fields are migrated in memory only; the file is left untouched until
// the user saves (prr config, or an explicit choice in the TUI).
func LoadFrom(path string) (*Config, error) {
	cfg, err := LoadRawFrom(path)
	if err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// migrateIfNeeded checks for old-format config fields (provider, model, api_key, etc.)
// and migrates them to the new strong_model/fast_model format.
// Returns true if migration occurred.
func migrateIfNeeded(data []byte, cfg *Config) (bool, error) {
	// Parse raw JSON to check for legacy fields
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return false, err
	}

	// Check if legacy fields exist
	_, hasProvider := raw["provider"]
	_, hasModel := raw["model"]
	_, hasAPIKey := raw["api_key"]

	if !hasProvider && !hasModel && !hasAPIKey {
		return false, nil // Not a legacy config
	}

	// Already has new-format fields — no migration needed
	_, hasStrong := raw["strong_model"]
	_, hasFast := raw["fast_model"]
	if hasStrong || hasFast {
		return false, nil
	}

	// Parse legacy fields
	var legacy struct {
		Provider  string                    `json:"provider"`
		APIKey    string                    `json:"api_key"`
		Model     string                    `json:"model"`
		AOIModel  string                    `json:"aoi_model"`
		AOIAPIKey string                    `json:"aoi_api_key"`
		Providers map[string]ProviderConfig `json:"providers"`
	}
	if err := json.Unmarshal(data, &legacy); err != nil {
		return false, err
	}

	provider := legacy.Provider
	if provider == "" {
		// Try to infer from providers map
		if legacy.Providers != nil {
			for name, pc := range legacy.Providers {
				if pc.APIKey != "" {
					provider = name
					break
				}
			}
		}
	}
	if provider == "" {
		return false, fmt.Errorf("cannot migrate: no provider configured")
	}

	// Migrate providers map: ensure the provider has its API key
	if cfg.Providers == nil {
		cfg.Providers = make(map[string]ProviderConfig)
	}
	if legacy.Providers != nil {
		maps.Copy(cfg.Providers, legacy.Providers)
	}
	// If top-level api_key exists and no providers entry for this provider, add it
	if legacy.APIKey != "" && legacy.APIKey != "YOUR_API_KEY" {
		if _, ok := cfg.Providers[provider]; !ok {
			cfg.Providers[provider] = ProviderConfig{APIKey: legacy.APIKey}
		}
	}

	// Build model refs
	model := legacy.Model
	if model == "" {
		model = defaultModelForProvider(provider)
	}
	cfg.StrongModel = provider + "/" + model

	aoiModel := legacy.AOIModel
	if aoiModel == "" {
		aoiModel = defaultFastModelForProvider(provider)
	}
	aoiProvider := provider
	// If AOI has a separate API key, it might use a different provider
	if legacy.AOIAPIKey != "" {
		// Keep same provider but ensure key is stored
		if _, ok := cfg.Providers[aoiProvider]; !ok || cfg.Providers[aoiProvider].APIKey == "" {
			cfg.Providers[aoiProvider] = ProviderConfig{APIKey: legacy.AOIAPIKey}
		}
	}
	cfg.FastModel = aoiProvider + "/" + aoiModel

	return true, nil
}

// defaultModelForProvider returns the legacy default model ID for a provider (used during migration only).
func defaultModelForProvider(provider string) string {
	switch provider {
	case "gemini":
		return "gemini-3.1-pro-preview"
	case "openai":
		return "gpt-5.4"
	case "github-copilot":
		return "claude-opus-4.6"
	default:
		return ""
	}
}

// defaultFastModelForProvider returns the legacy default fast/AOI model for a provider (used during migration only).
func defaultFastModelForProvider(provider string) string {
	switch provider {
	case "gemini":
		return "gemini-3.1-flash-lite"
	case "openai":
		return "gpt-5.4-mini"
	case "github-copilot":
		return "gpt-4.1"
	default:
		return ""
	}
}

// LoadRaw reads the config from the default path without validation.
// Used by the config wizard to work with incomplete configs.
func LoadRaw() (*Config, error) {
	path, err := DefaultConfigPath()
	if err != nil {
		return nil, err
	}
	return LoadRawFrom(path)
}

// LoadRawFrom reads config from a specific path without validation.
// A missing file yields an empty config (nothing is created). Legacy
// fields are migrated in memory only — the migrated form reaches disk
// only when the user saves.
func LoadRawFrom(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &Config{
				Providers:       make(map[string]ProviderConfig),
				ParallelReviews: DefaultParallelReviews,
			}, nil
		}
		return nil, fmt.Errorf("failed to read config: %w", err)
	}

	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("invalid config JSON in %s: %w", path, err)
	}
	if cfg.Providers == nil {
		cfg.Providers = make(map[string]ProviderConfig)
	}
	if cfg.ParallelReviews <= 0 {
		cfg.ParallelReviews = DefaultParallelReviews
	}

	// A failed migration leaves the models unset; Validate then reports
	// "no model configured" and points at prr config.
	_, _ = migrateIfNeeded(data, &cfg)

	return &cfg, nil
}

// KeylessProviderAvailable is set by other packages (e.g. internal/ai for
// claude-code) to report whether a keyless provider is usable on the
// current machine. Keys not in this map are treated as unavailable.
//
// Using a hook here avoids an import cycle: internal/config does not
// depend on internal/ai, but ConfiguredProviders needs to know whether
// claude-code is detected. Callers register their detector at init time.
var KeylessProviderAvailable = map[string]func() bool{}

// ConfiguredProviders returns providers that are usable. A provider is
// usable if it has an API key set, or if it is a keyless provider (e.g.
// claude-code) whose detector reports it as available.
func (c *Config) ConfiguredProviders() []string {
	var result []string
	if c.Providers != nil {
		for name, pc := range c.Providers {
			if pc.APIKey != "" {
				result = append(result, name)
			}
		}
	}
	for name, detect := range KeylessProviderAvailable {
		if detect == nil || !detect() {
			continue
		}
		// De-dupe in case the keyless provider also has an entry in the
		// providers map (e.g. user manually added a placeholder).
		already := slices.Contains(result, name)
		if !already {
			result = append(result, name)
		}
	}
	return result
}

// Save writes the config back to the default path, preserving any fields
// the user may have set manually. It re-reads the file first so that
// only known fields are overwritten (provider, model, parallel_reviews).
func Save(cfg *Config) error {
	path, err := DefaultConfigPath()
	if err != nil {
		return err
	}
	return SaveTo(cfg, path)
}

// SaveTo saves config to a specific path. Exported for testing.
func SaveTo(cfg *Config, path string) error {
	// Read existing file to preserve unknown/extra fields and formatting
	existing := make(map[string]any)
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &existing)
	}

	// Remove legacy fields if present (migration cleanup)
	delete(existing, "provider")
	delete(existing, "api_key")
	delete(existing, "model")
	delete(existing, "aoi_model")
	delete(existing, "aoi_api_key")

	// Update only the fields we manage
	if cfg.StrongModel != "" {
		existing["strong_model"] = cfg.StrongModel
	}
	if cfg.FastModel != "" {
		existing["fast_model"] = cfg.FastModel
	}
	// Effort is per-slot and "" means "built-in default", so an empty
	// value removes the key instead of being written as "".
	for key, val := range map[string]string{"strong_effort": cfg.StrongEffort, "fast_effort": cfg.FastEffort} {
		if val != "" {
			existing[key] = val
		} else {
			delete(existing, key)
		}
	}
	if cfg.Theme != "" {
		existing["theme"] = cfg.Theme
	}
	// The in-memory default is not written unless the file already sets
	// the field: nothing the user did not choose ends up on disk.
	if _, had := existing["parallel_reviews"]; cfg.ParallelReviews > 0 && (had || cfg.ParallelReviews != DefaultParallelReviews) {
		existing["parallel_reviews"] = cfg.ParallelReviews
	}

	// Merge providers: preserve existing providers, add/update from cfg
	if len(cfg.Providers) > 0 {
		existingProviders := make(map[string]any)
		if ep, ok := existing["providers"]; ok {
			if m, ok := ep.(map[string]any); ok {
				existingProviders = m
			}
		}
		for name, pc := range cfg.Providers {
			existingProviders[name] = pc
		}
		existing["providers"] = existingProviders
	}

	data, err := json.MarshalIndent(existing, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal config: %w", err)
	}

	// 0700 — the directory holds the config.json which contains API
	// keys (mode 0600). A world-readable directory would let other
	// local users enumerate that the file exists and observe its
	// mtime even though they cannot read it.
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}

	// Atomic write: temp file in the same directory, then rename.
	// A direct os.WriteFile can leave config.json half-written if
	// the process crashes mid-write, and config.json holds API keys
	// — losing it forces the user to reconfigure from scratch.
	tmp, err := os.CreateTemp(dir, "config-*.tmp")
	if err != nil {
		return fmt.Errorf("creating temp config file: %w", err)
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("writing temp config file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		// Sync failure is recoverable — the rename still moves the
		// content. Log and continue.
		log.Printf("warning: fsync temp config: %v", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("closing temp config file: %w", err)
	}
	if err := os.Chmod(tmpPath, 0600); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("chmod temp config file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("renaming temp config file: %w", err)
	}
	return nil
}
