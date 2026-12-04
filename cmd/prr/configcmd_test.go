package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/andreujuanc/prr/internal/config"
)

// noSetup fails the test if the selector is opened.
func noSetup(t *testing.T) modelSetupFunc {
	return func(*config.Config, string, bool) (*config.Config, error) {
		t.Fatal("selector must not be opened")
		return nil, nil
	}
}

func clearModelEnv(t *testing.T) {
	t.Setenv("PRR_REVIEW_MODEL", "")
	t.Setenv("PRR_AOI_MODEL", "")
	t.Setenv("PRR_AOI_API_KEY", "")
}

// CI has no TTY: a missing config must fail with a message that names the
// fix, and must not create anything on disk.
func TestResolveRunConfig_NonTTYNoConfigFails(t *testing.T) {
	clearModelEnv(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "prr", "config.json")

	_, err := resolveRunConfig(path, false, strings.NewReader(""), &bytes.Buffer{}, noSetup(t))
	if err == nil {
		t.Fatal("resolveRunConfig() = nil error, want failure without a config")
	}
	if !errors.Is(err, config.ErrNoModel) {
		t.Errorf("error = %v, want it to wrap ErrNoModel", err)
	}
	if !strings.Contains(err.Error(), "prr config") {
		t.Errorf("error %q does not tell the user to run `prr config`", err)
	}
	if _, statErr := os.Stat(filepath.Dir(path)); !os.IsNotExist(statErr) {
		t.Errorf("config directory was created (err=%v); nothing may be written without consent", statErr)
	}
}

// PRR_REVIEW_MODEL / PRR_AOI_MODEL are the no-config override for headless
// runs, and they must not be persisted.
func TestResolveRunConfig_EnvOverrideWithoutConfig(t *testing.T) {
	clearModelEnv(t)
	t.Setenv("PRR_REVIEW_MODEL", "gemini/gemini-3.1-pro-preview")
	t.Setenv("PRR_AOI_MODEL", "gemini/gemini-3.1-flash-lite")
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"providers":{"gemini":{"api_key":"AIza-test"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)

	cfg, err := resolveRunConfig(path, false, strings.NewReader(""), &bytes.Buffer{}, noSetup(t))
	if err != nil {
		t.Fatalf("resolveRunConfig() error: %v", err)
	}
	if cfg.StrongModel != "gemini/gemini-3.1-pro-preview" || cfg.FastModel != "gemini/gemini-3.1-flash-lite" {
		t.Errorf("models = %q / %q, want the env values", cfg.StrongModel, cfg.FastModel)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Errorf("config file changed: %s", after)
	}
}

// A legacy config keeps working, but the run must not rewrite it.
func TestResolveRunConfig_LegacyConfigNotPersisted(t *testing.T) {
	clearModelEnv(t)
	path := filepath.Join(t.TempDir(), "config.json")
	legacy := []byte(`{"provider":"gemini","api_key":"AIza-test","model":"gemini-3.1-pro-preview","aoi_model":"gemini-3.1-flash-lite"}`)
	if err := os.WriteFile(path, legacy, 0600); err != nil {
		t.Fatal(err)
	}

	cfg, err := resolveRunConfig(path, false, strings.NewReader(""), &bytes.Buffer{}, noSetup(t))
	if err != nil {
		t.Fatalf("resolveRunConfig() error: %v", err)
	}
	if cfg.StrongModel != "gemini/gemini-3.1-pro-preview" {
		t.Errorf("StrongModel = %q, want the migrated value", cfg.StrongModel)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(legacy, after) {
		t.Errorf("legacy config was rewritten without consent: %s", after)
	}
}

// An unparseable file is not offered to the selector (saving would
// clobber it); the user is told to fix or remove it.
func TestResolveRunConfig_InvalidJSON(t *testing.T) {
	clearModelEnv(t)
	path := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(path, []byte("{bad"), 0600)

	_, err := resolveRunConfig(path, true, strings.NewReader("y\n"), &bytes.Buffer{}, noSetup(t))
	if err == nil || !strings.Contains(err.Error(), "Fix or remove") {
		t.Errorf("error = %v, want a fix-or-remove hint", err)
	}
}

func TestResolveRunConfig_InteractiveDeclined(t *testing.T) {
	clearModelEnv(t)
	path := filepath.Join(t.TempDir(), "config.json")

	_, err := resolveRunConfig(path, true, strings.NewReader("n\n"), &bytes.Buffer{}, noSetup(t))
	if err == nil {
		t.Fatal("declining the selector must fail the run")
	}
}

// Accepting opens the selector on the file's values (never the env
// overrides, so a save cannot capture them) and uses what it returns.
func TestResolveRunConfig_InteractiveOpensSelector(t *testing.T) {
	clearModelEnv(t)
	t.Setenv("PRR_REVIEW_MODEL", "not-a-model") // invalid override forces the prompt
	path := filepath.Join(t.TempDir(), "config.json")

	var gotBase *config.Config
	var gotRunOnly bool
	setup := func(base *config.Config, p string, allowRunOnly bool) (*config.Config, error) {
		gotBase, gotRunOnly = base, allowRunOnly
		c := cloneConfig(base)
		c.StrongModel = "gemini/gemini-3.1-pro-preview"
		c.FastModel = "gemini/gemini-3.1-flash-lite"
		c.Providers["gemini"] = config.ProviderConfig{APIKey: "AIza-test"}
		return c, nil
	}

	cfg, err := resolveRunConfig(path, true, strings.NewReader("\n"), &bytes.Buffer{}, setup)
	if err != nil {
		t.Fatalf("resolveRunConfig() error: %v", err)
	}
	if gotBase == nil {
		t.Fatal("selector was not opened")
	}
	if gotBase.StrongModel != "" {
		t.Errorf("selector got StrongModel %q; it must start from the file, not PRR_REVIEW_MODEL", gotBase.StrongModel)
	}
	if !gotRunOnly {
		t.Error("startup selector must offer 'use for this run only'")
	}
	if cfg.StrongModel != "gemini/gemini-3.1-pro-preview" {
		t.Errorf("StrongModel = %q, want the selector's choice", cfg.StrongModel)
	}
}

func TestWrapList(t *testing.T) {
	lines := wrapList([]string{"alpha", "beta", "gamma", "delta"}, 12)
	want := []string{"alpha, beta,", "gamma, delta"}
	if strings.Join(lines, "|") != strings.Join(want, "|") {
		t.Errorf("wrapList = %q, want %q", lines, want)
	}
}

// The audit help derives its category list from the embedded prompts,
// so newly added categories (ai-slop) cannot go missing again.
func TestPrintAuditUsage_ListsAllCategories(t *testing.T) {
	out := captureStderr(t, printAuditUsage)
	for _, slug := range []string{"ai-slop", "authentication", "web-security"} {
		if !strings.Contains(out, slug) {
			t.Errorf("audit usage is missing category %q", slug)
		}
	}
}

func TestPrintUsage_ListsConfig(t *testing.T) {
	out := captureStderr(t, printUsage)
	if !strings.Contains(out, "prr config") {
		t.Error("usage does not mention `prr config`")
	}
}

func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	fn()
	os.Stderr = old
	w.Close()
	var buf bytes.Buffer
	buf.ReadFrom(r)
	return buf.String()
}

// The selector offers (and keeps) only effort levels the slot's provider
// accepts: copilot-cli takes none/minimal, claude-code would reject them.
func TestEffortLevels(t *testing.T) {
	if got := effortLevels("copilot-cli/gpt-6.2-sol"); !slices.Contains(got, "none") || !slices.Contains(got, "max") {
		t.Errorf("copilot-cli levels = %v", got)
	}
	if got := effortLevels("claude-code/claude-opus-5-5"); slices.Contains(got, "none") || !slices.Contains(got, "low") {
		t.Errorf("claude-code levels = %v", got)
	}
	if got := effortLevels("gemini/gemini-3.5-flash"); got != nil {
		t.Errorf("gemini has no effort setting, got %v", got)
	}
}
