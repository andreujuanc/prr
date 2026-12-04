package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func validConfig() *Config {
	return &Config{
		StrongModel: "gemini/gemini-3.1-pro-preview",
		FastModel:   "gemini/gemini-3.1-flash-lite",
		Providers:   map[string]ProviderConfig{"gemini": {APIKey: "AIza-test"}},
	}
}

func TestValidate_OK(t *testing.T) {
	if err := validConfig().Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil", err)
	}
}

// Each message must name the slot and the reason, because it is what the
// user sees at startup before being sent to prr config.
func TestValidate_Messages(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(c *Config)
		want   string
	}{
		{"fast slot unset", func(c *Config) { c.FastModel = "" }, "fast_model is not set"},
		{"malformed ref", func(c *Config) { c.StrongModel = "gemini-3.1-pro-preview" }, `strong_model "gemini-3.1-pro-preview" is not in "provider/model-id" form`},
		{"unknown provider", func(c *Config) { c.StrongModel = "anthropic/claude-opus-5" }, `unknown provider "anthropic"`},
		// A config saved before the Claude model list was refreshed must be
		// flagged, not crash later inside the provider.
		{"retired model", func(c *Config) { c.StrongModel = "claude-code/claude-opus-5" }, "unknown or retired model for provider claude-code"},
		{"missing key", func(c *Config) { c.Providers = nil }, "no credentials for provider gemini"},
		// The old auto-generated file shipped this placeholder.
		{"placeholder key", func(c *Config) { c.Providers["gemini"] = ProviderConfig{APIKey: "YOUR_API_KEY"} }, "no credentials for provider gemini"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := validConfig()
			tt.mutate(c)
			err := c.Validate()
			if err == nil {
				t.Fatal("Validate() = nil, want an error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Validate() = %q, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestValidate_NothingConfigured(t *testing.T) {
	if err := (&Config{}).Validate(); !errors.Is(err, ErrNoModel) {
		t.Errorf("Validate() = %v, want ErrNoModel", err)
	}
}

func TestValidate_KeylessProviderNotInstalled(t *testing.T) {
	old := KeylessProviderAvailable
	t.Cleanup(func() { KeylessProviderAvailable = old })
	KeylessProviderAvailable = map[string]func() bool{"claude-code": func() bool { return false }}

	c := &Config{StrongModel: "claude-code/claude-opus-5-5", FastModel: "claude-code/claude-haiku-5-5"}
	err := c.Validate()
	if err == nil || !strings.Contains(err.Error(), "CLI was not found on PATH") {
		t.Errorf("Validate() = %v, want a 'CLI was not found' error", err)
	}

	KeylessProviderAvailable = map[string]func() bool{"claude-code": func() bool { return true }}
	if err := c.Validate(); err != nil {
		t.Errorf("Validate() with claude detected = %v, want nil", err)
	}
}

// A base_url override points at an endpoint whose catalogue prr cannot
// know, so unlisted model IDs must be accepted there.
func TestValidate_UnlistedModelAllowedWithBaseURL(t *testing.T) {
	c := validConfig()
	c.StrongModel = "openai/my-local-model"
	c.Providers["openai"] = ProviderConfig{APIKey: "sk", BaseURL: "http://localhost:8080/v1"}
	if err := c.Validate(); err != nil {
		t.Errorf("Validate() = %v, want nil", err)
	}
}

func TestValidate_AOIKeyFromEnv(t *testing.T) {
	c := validConfig()
	c.FastModel = "openai/gpt-5.4-mini"
	t.Setenv("PRR_AOI_API_KEY", "")
	if err := c.Validate(); err == nil {
		t.Fatal("Validate() = nil, want missing openai credentials")
	}
	t.Setenv("PRR_AOI_API_KEY", "sk-env")
	if err := c.Validate(); err != nil {
		t.Errorf("Validate() with PRR_AOI_API_KEY = %v, want nil", err)
	}
}

// The env vars are the headless (CI) path: they must make an empty config
// usable, each overriding its own slot.
func TestApplyEnvOverrides(t *testing.T) {
	t.Setenv("PRR_REVIEW_MODEL", "claude-code/claude-opus-5-5")
	t.Setenv("PRR_AOI_MODEL", "claude-haiku-5-5") // bare ID, resolved to its provider
	c := &Config{}
	c.ApplyEnvOverrides()
	if c.StrongModel != "claude-code/claude-opus-5-5" {
		t.Errorf("StrongModel = %q", c.StrongModel)
	}
	if c.FastModel != "claude-code/claude-haiku-5-5" {
		t.Errorf("FastModel = %q", c.FastModel)
	}
	if err := c.Validate(); err != nil {
		t.Errorf("Validate() after env overrides = %v, want nil", err)
	}
}

func TestApplyEnvOverrides_OneSlotOnly(t *testing.T) {
	t.Setenv("PRR_REVIEW_MODEL", "")
	t.Setenv("PRR_AOI_MODEL", "gemini/gemini-3.5-flash")
	c := validConfig()
	c.ApplyEnvOverrides()
	if c.StrongModel != "gemini/gemini-3.1-pro-preview" {
		t.Errorf("StrongModel changed to %q without PRR_REVIEW_MODEL", c.StrongModel)
	}
	if c.FastModel != "gemini/gemini-3.5-flash" {
		t.Errorf("FastModel = %q, want the PRR_AOI_MODEL value", c.FastModel)
	}
}

// The CI workflow has no config file: models, per-slot effort and the
// Copilot credit cap must all be settable from the environment, and an
// org-specific Copilot model ID must validate even though prr does not
// list it.
func TestApplyEnvOverrides_CopilotCLIHeadless(t *testing.T) {
	t.Setenv("PRR_REVIEW_MODEL", "copilot-cli/gpt-6.2-sol")
	t.Setenv("PRR_AOI_MODEL", "copilot-cli/some-org-only-model")
	t.Setenv("PRR_REVIEW_EFFORT", "medium")
	t.Setenv("PRR_AOI_EFFORT", "low")
	t.Setenv("PRR_COPILOT_MAX_AI_CREDITS", "60")
	c := &Config{}
	c.ApplyEnvOverrides()
	if c.StrongEffort != "medium" || c.FastEffort != "low" {
		t.Errorf("efforts = %q/%q, want medium/low", c.StrongEffort, c.FastEffort)
	}
	if got := c.ProviderConfigFor("copilot-cli").MaxAICredits; got != 60 {
		t.Errorf("MaxAICredits = %d, want 60", got)
	}
	if err := c.Validate(); err != nil {
		t.Errorf("Validate() = %v, want nil (copilot-cli is keyless and accepts unlisted models)", err)
	}

	// A malformed cap is ignored (with a warning), like PRR_CLAUDE_EFFORT.
	t.Setenv("PRR_COPILOT_MAX_AI_CREDITS", "lots")
	c = &Config{}
	c.ApplyEnvOverrides()
	if got := c.ProviderConfigFor("copilot-cli").MaxAICredits; got != 0 {
		t.Errorf("MaxAICredits = %d, want 0 for a malformed value", got)
	}
}

// Saving a fresh config must not write values the user never chose: the
// in-memory parallel_reviews default stays out of the file.
func TestSaveTo_DoesNotWriteParallelReviewsDefault(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	cfg, err := LoadRawFrom(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.StrongModel, cfg.FastModel = "claude-code/claude-opus-5-5", "claude-code/claude-haiku-5-5"
	if err := SaveTo(cfg, path); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if strings.Contains(string(b), "parallel_reviews") {
		t.Errorf("default parallel_reviews was written: %s", b)
	}
}

// The selector writes effort per slot; choosing "default" must remove a
// previously saved value rather than leave it behind.
func TestSaveTo_Effort(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	cfg := &Config{StrongModel: "claude-code/claude-opus-5-5", StrongEffort: "high", FastModel: "claude-code/claude-haiku-5-5", FastEffort: "low"}
	if err := SaveTo(cfg, path); err != nil {
		t.Fatal(err)
	}
	got, err := LoadRawFrom(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.StrongEffort != "high" || got.FastEffort != "low" {
		t.Fatalf("efforts after save = %q/%q, want high/low", got.StrongEffort, got.FastEffort)
	}

	cfg.StrongEffort = ""
	if err := SaveTo(cfg, path); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if strings.Contains(string(b), "strong_effort") {
		t.Errorf("strong_effort should be removed when reset to default: %s", b)
	}
}
