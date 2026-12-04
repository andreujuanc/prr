package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// setTestHome overrides $HOME so DefaultConfigPath() and friends
// resolve to a temp directory. Returns the fake home path.
func setTestHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	return home
}

// writeTestConfig writes a JSON config file under the fake home.
func writeTestConfig(t *testing.T, home string, data any) string {
	t.Helper()
	dir := filepath.Join(home, ".config", "prr")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.json")
	b, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

// ── DefaultConfigPath ───────────────────────────────────────────────────

func TestDefaultConfigPath(t *testing.T) {
	home := setTestHome(t)
	path, err := DefaultConfigPath()
	if err != nil {
		t.Fatalf("DefaultConfigPath() error: %v", err)
	}
	expected := filepath.Join(home, ".config", "prr", "config.json")
	if path != expected {
		t.Errorf("path = %q, want %q", path, expected)
	}
}

// ── Load ────────────────────────────────────────────────────────────────

// First run must not write anything: the maintainer's rule is "no
// defaults ever written without user consent". A missing file is
// reported as ErrNoModel so callers can point the user at prr config.
func TestLoad_MissingFileWritesNothing(t *testing.T) {
	home := setTestHome(t)

	_, err := Load()
	if !errors.Is(err, ErrNoModel) {
		t.Fatalf("Load() error = %v, want ErrNoModel", err)
	}

	dir := filepath.Join(home, ".config", "prr")
	if _, statErr := os.Stat(dir); !os.IsNotExist(statErr) {
		t.Errorf("Load() created %s (err=%v); first run must not write anything", dir, statErr)
	}
}

func TestLoad_ValidConfig(t *testing.T) {
	home := setTestHome(t)
	writeTestConfig(t, home, map[string]any{
		"strong_model": "github-copilot/claude-sonnet-4.6",
		"fast_model":   "gemini/gemini-3.1-flash-lite",
		"providers": map[string]any{
			"github-copilot": map[string]any{"api_key": "ghp-test"},
			"gemini":         map[string]any{"api_key": "AIza-test"},
		},
	})

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if cfg.StrongModel != "github-copilot/claude-sonnet-4.6" {
		t.Errorf("StrongModel = %q, want %q", cfg.StrongModel, "github-copilot/claude-sonnet-4.6")
	}
	if cfg.FastModel != "gemini/gemini-3.1-flash-lite" {
		t.Errorf("FastModel = %q, want %q", cfg.FastModel, "gemini/gemini-3.1-flash-lite")
	}
	if cfg.ParallelReviews != 3 {
		t.Errorf("ParallelReviews = %d, want 3", cfg.ParallelReviews)
	}
}

// Providers without models used to be silently filled with built-in
// defaults. Now the user must choose, so this is "no model configured".
func TestLoad_NoModelsIsNotConfigured(t *testing.T) {
	home := setTestHome(t)
	writeTestConfig(t, home, map[string]any{
		"providers": map[string]any{
			"gemini": map[string]any{"api_key": "test-key"},
		},
	})

	_, err := Load()
	if !errors.Is(err, ErrNoModel) {
		t.Fatalf("Load() error = %v, want ErrNoModel", err)
	}
}

func TestLoad_InvalidModelRef(t *testing.T) {
	home := setTestHome(t)
	writeTestConfig(t, home, map[string]any{
		"strong_model": "no-slash-here",
		"fast_model":   "gemini/gemini-3.1-flash-lite",
		"providers": map[string]any{
			"gemini": map[string]any{"api_key": "key"},
		},
	})

	_, err := Load()
	if err == nil {
		t.Fatal("expected error for invalid model ref")
	}
	if !strings.Contains(err.Error(), "provider/model-id") {
		t.Errorf("expected format hint in error, got: %v", err)
	}
}

func TestLoad_MissingAPIKey(t *testing.T) {
	home := setTestHome(t)
	writeTestConfig(t, home, map[string]any{
		"strong_model": "gemini/gemini-3.5-flash",
		"fast_model":   "gemini/gemini-3.1-flash-lite",
		"providers":    map[string]any{},
	})

	_, err := Load()
	if err == nil {
		t.Fatal("expected error for missing api_key")
	}
	if !strings.Contains(err.Error(), "no credentials for provider gemini") {
		t.Errorf("expected error about gemini credentials, got: %v", err)
	}
}

func TestLoad_InvalidJSON(t *testing.T) {
	home := setTestHome(t)
	dir := filepath.Join(home, ".config", "prr")
	os.MkdirAll(dir, 0755)
	os.WriteFile(filepath.Join(dir, "config.json"), []byte("{bad json"), 0600)

	_, err := Load()
	if err == nil {
		t.Fatal("expected error for invalid JSON")
	}
	if !strings.Contains(err.Error(), "invalid config JSON") {
		t.Errorf("expected 'invalid config JSON' message, got: %v", err)
	}
}

func TestLoad_ParallelReviewsPreserved(t *testing.T) {
	home := setTestHome(t)
	writeTestConfig(t, home, map[string]any{
		"strong_model":     "gemini/gemini-3.5-flash",
		"fast_model":       "gemini/gemini-3.1-flash-lite",
		"parallel_reviews": 5,
		"providers": map[string]any{
			"gemini": map[string]any{"api_key": "key"},
		},
	})

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if cfg.ParallelReviews != 5 {
		t.Errorf("ParallelReviews = %d, want 5", cfg.ParallelReviews)
	}
}

// ── Legacy Migration ────────────────────────────────────────────────────

// Legacy configs are migrated in memory so prr keeps working, but the
// file on disk must stay byte-for-byte untouched until the user saves.
func TestLoad_MigratesLegacyConfigInMemoryOnly(t *testing.T) {
	home := setTestHome(t)
	path := writeTestConfig(t, home, map[string]any{
		"provider":  "gemini",
		"api_key":   "AIzaSy_test",
		"model":     "gemini-3.1-pro-preview",
		"aoi_model": "gemini-3.1-flash-lite",
	})
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if cfg.StrongModel != "gemini/gemini-3.1-pro-preview" {
		t.Errorf("StrongModel = %q, want %q", cfg.StrongModel, "gemini/gemini-3.1-pro-preview")
	}
	if cfg.FastModel != "gemini/gemini-3.1-flash-lite" {
		t.Errorf("FastModel = %q, want %q", cfg.FastModel, "gemini/gemini-3.1-flash-lite")
	}
	if cfg.APIKeyFor("gemini") != "AIzaSy_test" {
		t.Errorf("legacy api_key not migrated into providers.gemini")
	}

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Errorf("Load() rewrote the legacy config without consent:\nbefore: %s\nafter:  %s", before, after)
	}
	if _, err := LoadRawFrom(path); err != nil {
		t.Fatal(err)
	}
	if again, _ := os.ReadFile(path); string(again) != string(before) {
		t.Errorf("LoadRawFrom() rewrote the legacy config without consent")
	}
}

// Saving (the user's explicit consent) is what writes the migrated form
// and drops the legacy keys.
func TestSave_PersistsMigratedLegacyConfig(t *testing.T) {
	home := setTestHome(t)
	path := writeTestConfig(t, home, map[string]any{
		"provider": "gemini",
		"api_key":  "AIzaSy_test",
		"model":    "gemini-3.1-pro-preview",
	})

	cfg, err := LoadRawFrom(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := SaveTo(cfg, path); err != nil {
		t.Fatal(err)
	}

	data, _ := os.ReadFile(path)
	var raw map[string]any
	json.Unmarshal(data, &raw)
	for _, legacy := range []string{"provider", "api_key", "model"} {
		if _, ok := raw[legacy]; ok {
			t.Errorf("legacy %q field should have been removed on save", legacy)
		}
	}
	if raw["strong_model"] != "gemini/gemini-3.1-pro-preview" {
		t.Errorf("strong_model = %v, want gemini/gemini-3.1-pro-preview", raw["strong_model"])
	}
}

func TestLoad_MigratesLegacyWithProvidersMap(t *testing.T) {
	home := setTestHome(t)
	writeTestConfig(t, home, map[string]any{
		"provider": "github-copilot",
		"model":    "claude-sonnet-4.6",
		"providers": map[string]any{
			"github-copilot": map[string]any{"api_key": "ghp-test"},
		},
	})

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if cfg.StrongModel != "github-copilot/claude-sonnet-4.6" {
		t.Errorf("StrongModel = %q, want %q", cfg.StrongModel, "github-copilot/claude-sonnet-4.6")
	}
}

func TestLoad_NoMigrationIfNewFormat(t *testing.T) {
	home := setTestHome(t)
	// Config has both old and new fields — new fields should take precedence
	writeTestConfig(t, home, map[string]any{
		"strong_model": "openai/gpt-5.4",
		"fast_model":   "openai/gpt-5.4-mini",
		"provider":     "gemini",
		"model":        "gemini-3.5-flash",
		"providers": map[string]any{
			"openai": map[string]any{"api_key": "sk-test"},
			"gemini": map[string]any{"api_key": "AIza-test"},
		},
	})

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	// Should use new-format field, not legacy
	if cfg.StrongModel != "openai/gpt-5.4" {
		t.Errorf("StrongModel = %q, want %q (should not migrate when new fields exist)", cfg.StrongModel, "openai/gpt-5.4")
	}
}

// ── Save ────────────────────────────────────────────────────────────────

func TestSave_RoundTrip(t *testing.T) {
	home := setTestHome(t)
	writeTestConfig(t, home, map[string]any{
		"strong_model": "gemini/gemini-3.5-flash",
		"providers": map[string]any{
			"gemini":         map[string]any{"api_key": "old-key"},
			"github-copilot": map[string]any{"api_key": "ghp-key"},
		},
	})

	err := Save(&Config{
		StrongModel:     "github-copilot/claude-sonnet-4.6",
		FastModel:       "gemini/gemini-3.1-flash-lite",
		ParallelReviews: 5,
		Providers: map[string]ProviderConfig{
			"github-copilot": {APIKey: "ghp-key"},
			"gemini":         {APIKey: "old-key"},
		},
	})
	if err != nil {
		t.Fatalf("Save() error: %v", err)
	}

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() after Save() error: %v", err)
	}
	if cfg.StrongModel != "github-copilot/claude-sonnet-4.6" {
		t.Errorf("StrongModel = %q, want %q", cfg.StrongModel, "github-copilot/claude-sonnet-4.6")
	}
	if cfg.FastModel != "gemini/gemini-3.1-flash-lite" {
		t.Errorf("FastModel = %q, want %q", cfg.FastModel, "gemini/gemini-3.1-flash-lite")
	}
	if cfg.ParallelReviews != 5 {
		t.Errorf("ParallelReviews = %d, want 5", cfg.ParallelReviews)
	}
}

func TestSave_PreservesUnknownFields(t *testing.T) {
	home := setTestHome(t)
	writeTestConfig(t, home, map[string]any{
		"strong_model": "gemini/gemini-3.5-flash",
		"custom_field": "should survive",
		"providers": map[string]any{
			"gemini": map[string]any{"api_key": "key"},
		},
	})

	err := Save(&Config{
		StrongModel: "gemini/gemini-3.5-flash",
		Providers: map[string]ProviderConfig{
			"gemini": {APIKey: "key"},
		},
	})
	if err != nil {
		t.Fatalf("Save() error: %v", err)
	}

	path := filepath.Join(home, ".config", "prr", "config.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	var raw map[string]any
	json.Unmarshal(data, &raw)
	if raw["custom_field"] != "should survive" {
		t.Errorf("custom_field lost after Save, got: %v", raw["custom_field"])
	}
}

func TestSave_Theme(t *testing.T) {
	home := setTestHome(t)
	writeTestConfig(t, home, map[string]any{
		"strong_model": "gemini/gemini-3.5-flash",
		"providers": map[string]any{
			"gemini": map[string]any{"api_key": "key"},
		},
	})

	err := Save(&Config{
		StrongModel: "gemini/gemini-3.5-flash",
		Theme:       "dracula",
		Providers: map[string]ProviderConfig{
			"gemini": {APIKey: "key"},
		},
	})
	if err != nil {
		t.Fatalf("Save() error: %v", err)
	}

	path := filepath.Join(home, ".config", "prr", "config.json")
	data, _ := os.ReadFile(path)
	var raw map[string]any
	json.Unmarshal(data, &raw)
	if raw["theme"] != "dracula" {
		t.Errorf("theme = %v, want %q", raw["theme"], "dracula")
	}
}

func TestSaveTo_PersistsProviders(t *testing.T) {
	tmpFile := filepath.Join(t.TempDir(), "config.json")
	initial := map[string]any{
		"strong_model": "gemini/gemini-3.5-flash",
		"providers": map[string]any{
			"gemini": map[string]any{"api_key": "AIza-test"},
		},
	}
	b, _ := json.MarshalIndent(initial, "", "  ")
	os.WriteFile(tmpFile, b, 0600)

	cfg := &Config{
		StrongModel: "github-copilot/claude-sonnet-4.6",
		Providers: map[string]ProviderConfig{
			"github-copilot": {APIKey: "github_pat_abc123"},
		},
	}

	if err := SaveTo(cfg, tmpFile); err != nil {
		t.Fatalf("SaveTo() error: %v", err)
	}

	data, err := os.ReadFile(tmpFile)
	if err != nil {
		t.Fatalf("ReadFile error: %v", err)
	}

	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("Unmarshal error: %v", err)
	}

	if raw["strong_model"] != "github-copilot/claude-sonnet-4.6" {
		t.Errorf("strong_model = %v, want %q", raw["strong_model"], "github-copilot/claude-sonnet-4.6")
	}

	providers, ok := raw["providers"].(map[string]any)
	if !ok {
		t.Fatalf("providers not saved in config file; raw keys: %v", raw)
	}

	ghCopilot, ok := providers["github-copilot"].(map[string]any)
	if !ok {
		t.Fatalf("providers.github-copilot missing; providers = %v", providers)
	}

	if ghCopilot["api_key"] != "github_pat_abc123" {
		t.Errorf("providers.github-copilot.api_key = %v, want %q", ghCopilot["api_key"], "github_pat_abc123")
	}
}

func TestSaveTo_MergesProviders(t *testing.T) {
	tmpFile := filepath.Join(t.TempDir(), "config.json")
	initial := map[string]any{
		"strong_model": "gemini/gemini-3.5-flash",
		"providers": map[string]any{
			"gemini": map[string]any{"api_key": "AIzaSy_test"},
		},
	}
	b, _ := json.MarshalIndent(initial, "", "  ")
	os.WriteFile(tmpFile, b, 0600)

	cfg := &Config{
		StrongModel: "openai/gpt-5.4",
		Providers: map[string]ProviderConfig{
			"openai": {APIKey: "sk-new"},
		},
	}
	if err := SaveTo(cfg, tmpFile); err != nil {
		t.Fatalf("SaveTo() error: %v", err)
	}

	data, _ := os.ReadFile(tmpFile)
	var raw map[string]any
	json.Unmarshal(data, &raw)

	providers, ok := raw["providers"].(map[string]any)
	if !ok {
		t.Fatalf("providers missing from saved config")
	}

	// gemini should still be there
	gemini, ok := providers["gemini"].(map[string]any)
	if !ok {
		t.Fatalf("gemini provider was wiped! providers = %v", providers)
	}
	if gemini["api_key"] != "AIzaSy_test" {
		t.Errorf("gemini api_key = %v, want AIzaSy_test", gemini["api_key"])
	}

	// openai should be added
	openai, ok := providers["openai"].(map[string]any)
	if !ok {
		t.Fatalf("openai provider not added! providers = %v", providers)
	}
	if openai["api_key"] != "sk-new" {
		t.Errorf("openai api_key = %v, want sk-new", openai["api_key"])
	}
}

// ── ParseModelRef ───────────────────────────────────────────────────────

func TestParseModelRef_Valid(t *testing.T) {
	tests := []struct {
		input    string
		provider string
		modelID  string
	}{
		{"gemini/gemini-3.5-flash", "gemini", "gemini-3.5-flash"},
		{"openai/gpt-5.4", "openai", "gpt-5.4"},
		{"github-copilot/claude-sonnet-4.6", "github-copilot", "claude-sonnet-4.6"},
	}
	for _, tt := range tests {
		ref, err := ParseModelRef(tt.input)
		if err != nil {
			t.Errorf("ParseModelRef(%q) error: %v", tt.input, err)
			continue
		}
		if ref.Provider != tt.provider {
			t.Errorf("ParseModelRef(%q).Provider = %q, want %q", tt.input, ref.Provider, tt.provider)
		}
		if ref.ModelID != tt.modelID {
			t.Errorf("ParseModelRef(%q).ModelID = %q, want %q", tt.input, ref.ModelID, tt.modelID)
		}
	}
}

func TestParseModelRef_Invalid(t *testing.T) {
	tests := []string{
		"no-slash",
		"/no-provider",
		"no-model/",
		"",
	}
	for _, input := range tests {
		_, err := ParseModelRef(input)
		if err == nil {
			t.Errorf("ParseModelRef(%q) expected error, got nil", input)
		}
	}
}

func TestModelRef_String(t *testing.T) {
	ref := ModelRef{Provider: "gemini", ModelID: "gemini-3.5-flash"}
	if got := ref.String(); got != "gemini/gemini-3.5-flash" {
		t.Errorf("String() = %q, want %q", got, "gemini/gemini-3.5-flash")
	}
}

// ── ConfiguredProviders ─────────────────────────────────────────────────

func TestConfiguredProviders_Empty(t *testing.T) {
	cfg := &Config{}
	if got := cfg.ConfiguredProviders(); len(got) != 0 {
		t.Errorf("ConfiguredProviders() = %v, want empty", got)
	}
}

func TestConfiguredProviders_FromProvidersMap(t *testing.T) {
	cfg := &Config{
		Providers: map[string]ProviderConfig{
			"gemini": {APIKey: "key1"},
			"openai": {APIKey: "key2"},
		},
	}
	got := cfg.ConfiguredProviders()
	if len(got) != 2 {
		t.Fatalf("ConfiguredProviders() len = %d, want 2", len(got))
	}
}

func TestConfiguredProviders_SkipsEmptyKey(t *testing.T) {
	cfg := &Config{
		Providers: map[string]ProviderConfig{
			"gemini": {APIKey: ""},
			"openai": {APIKey: "key"},
		},
	}
	got := cfg.ConfiguredProviders()
	if len(got) != 1 || got[0] != "openai" {
		t.Errorf("ConfiguredProviders() = %v, want [openai]", got)
	}
}

// ── LoadRaw ─────────────────────────────────────────────────────────────

func TestLoadRaw_NonexistentFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nonexistent.json")
	cfg, err := LoadRawFrom(path)
	if err != nil {
		t.Fatalf("LoadRawFrom() error: %v", err)
	}
	if cfg.Providers == nil {
		t.Error("expected non-nil Providers map")
	}
	if cfg.ParallelReviews != 3 {
		t.Errorf("ParallelReviews = %d, want 3", cfg.ParallelReviews)
	}
}

func TestLoadRaw_IncompleteConfig(t *testing.T) {
	tmpFile := filepath.Join(t.TempDir(), "config.json")
	data := []byte(`{"strong_model": "gemini/gemini-3.5-flash"}`)
	os.WriteFile(tmpFile, data, 0600)

	cfg, err := LoadRawFrom(tmpFile)
	if err != nil {
		t.Fatalf("LoadRawFrom() error: %v", err)
	}
	if cfg.StrongModel != "gemini/gemini-3.5-flash" {
		t.Errorf("StrongModel = %q, want %q", cfg.StrongModel, "gemini/gemini-3.5-flash")
	}
	if cfg.Providers == nil {
		t.Error("expected non-nil Providers map")
	}
}

func TestLoadRaw_InvalidJSON(t *testing.T) {
	tmpFile := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(tmpFile, []byte("{bad"), 0600)

	_, err := LoadRawFrom(tmpFile)
	if err == nil {
		t.Fatal("expected error for invalid JSON")
	}
}

// ── APIKeyFor ───────────────────────────────────────────────────────────

func TestAPIKeyFor(t *testing.T) {
	cfg := &Config{
		Providers: map[string]ProviderConfig{
			"gemini": {APIKey: "gemini-key"},
			"openai": {APIKey: "openai-key"},
		},
	}
	if got := cfg.APIKeyFor("gemini"); got != "gemini-key" {
		t.Errorf("APIKeyFor(gemini) = %q, want %q", got, "gemini-key")
	}
	if got := cfg.APIKeyFor("openai"); got != "openai-key" {
		t.Errorf("APIKeyFor(openai) = %q, want %q", got, "openai-key")
	}
	if got := cfg.APIKeyFor("missing"); got != "" {
		t.Errorf("APIKeyFor(missing) = %q, want empty", got)
	}
}

// ── Mixed provider config ──────────────────────────────────────────────

func TestLoad_MixedProviders(t *testing.T) {
	home := setTestHome(t)
	writeTestConfig(t, home, map[string]any{
		"strong_model": "openai/gpt-5.4",
		"fast_model":   "gemini/gemini-3.1-flash-lite",
		"providers": map[string]any{
			"openai": map[string]any{"api_key": "sk-test"},
			"gemini": map[string]any{"api_key": "AIza-test"},
		},
	})

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if cfg.StrongModel != "openai/gpt-5.4" {
		t.Errorf("StrongModel = %q, want %q", cfg.StrongModel, "openai/gpt-5.4")
	}
	if cfg.FastModel != "gemini/gemini-3.1-flash-lite" {
		t.Errorf("FastModel = %q, want %q", cfg.FastModel, "gemini/gemini-3.1-flash-lite")
	}
}

func TestLoad_MissingProviderKey_ForFastModel(t *testing.T) {
	home := setTestHome(t)
	writeTestConfig(t, home, map[string]any{
		"strong_model": "gemini/gemini-3.5-flash",
		"fast_model":   "openai/gpt-5.4-mini",
		"providers": map[string]any{
			"gemini": map[string]any{"api_key": "key"},
			// openai key missing
		},
	})

	_, err := Load()
	if err == nil {
		t.Fatal("expected error for missing openai API key")
	}
	if !strings.Contains(err.Error(), "openai") {
		t.Errorf("expected error about openai, got: %v", err)
	}
}

// TestProviderConfig_UseCLI_RoundTrip pins the wizard's claude-code
// placeholder contract: a ProviderConfig{UseCLI: true} survives Save →
// Load intact, the saved JSON contains "use_cli": true, and it does NOT
// contain an empty api_key (the json:"api_key,omitempty" tag ensures
// the field is omitted when empty so we don't ship misleading blanks).
//
// Why this matters (Rule 9): the marker exists so a user inspecting
// config.json can see the wizard's claude-code selection. A regression
// that strips the field on save or accidentally re-adds an empty key
// would break that visibility — silently. This test fails loudly.
func TestProviderConfig_UseCLI_RoundTrip(t *testing.T) {
	home := setTestHome(t)
	path := filepath.Join(home, ".config", "prr", "config.json")

	cfg := &Config{
		StrongModel: "claude-code/claude-opus-5-5",
		FastModel:   "claude-code/claude-haiku-5-5",
		Providers: map[string]ProviderConfig{
			"claude-code": {UseCLI: true},
		},
	}
	if err := SaveTo(cfg, path); err != nil {
		t.Fatalf("SaveTo: %v", err)
	}

	// Inspect the raw JSON bytes — both presence of use_cli and absence
	// of an empty api_key matter.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if !strings.Contains(string(raw), `"use_cli": true`) {
		t.Errorf("saved config missing \"use_cli\": true; got:\n%s", string(raw))
	}
	if strings.Contains(string(raw), `"api_key": ""`) {
		t.Errorf("saved config contains empty api_key (should be omitted via omitempty); got:\n%s", string(raw))
	}

	// Load and verify the field deserializes back. Bypass the full
	// validator path (Load enforces real model refs / api keys); use
	// raw decode against the actual file we just wrote.
	loaded, err := LoadRawFrom(path)
	if err != nil {
		t.Fatalf("LoadRawFrom: %v", err)
	}
	pc, ok := loaded.Providers["claude-code"]
	if !ok {
		t.Fatal("claude-code provider missing after round-trip")
	}
	if !pc.UseCLI {
		t.Errorf("UseCLI = false after round-trip, want true")
	}
	if pc.APIKey != "" {
		t.Errorf("APIKey = %q after round-trip, want empty", pc.APIKey)
	}
}

// Effort is a per-slot setting: the two lanes want different values for
// the same model, so a round-trip must keep them independent.
func TestConfig_PerSlotEffort(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	raw := `{
	  "strong_model": "claude-code/claude-opus-5-5",
	  "strong_effort": "xhigh",
	  "fast_model": "claude-code/claude-opus-5-5",
	  "fast_effort": "low"
	}`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadFrom(path)
	if err != nil {
		t.Fatalf("LoadFrom: %v", err)
	}
	if cfg.StrongEffort != "xhigh" {
		t.Errorf("StrongEffort = %q, want xhigh", cfg.StrongEffort)
	}
	if cfg.FastEffort != "low" {
		t.Errorf("FastEffort = %q, want low", cfg.FastEffort)
	}
}

// Both fields are omitempty so an existing config needs no migration —
// and an absent value must stay absent rather than being written back as
// an empty string that later reads as "explicitly unset".
func TestConfig_EffortOmittedWhenUnset(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := SaveTo(&Config{StrongModel: "claude-code/claude-opus-5-5"}, path); err != nil {
		t.Fatalf("SaveTo: %v", err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"strong_effort", "fast_effort"} {
		if strings.Contains(string(b), key) {
			t.Errorf("unset %s was serialised: %s", key, b)
		}
	}
}

// The AOI default is a measured choice, not an accident — pin it so a
// silent change to the constant shows up as a test failure.
func TestDefaultFastEffort(t *testing.T) {
	if DefaultFastEffort != "low" {
		t.Errorf("DefaultFastEffort = %q, want low (see the 4-rep AOI benchmark)", DefaultFastEffort)
	}
}
