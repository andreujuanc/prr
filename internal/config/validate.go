package config

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
)

// ErrNoModel reports that neither model slot is configured — the normal
// state on first run, before the user has gone through prr config.
var ErrNoModel = errors.New("no model configured")

// legacyPlaceholderKey is the API key the old auto-generated config
// shipped with. It is treated as "no key" so those files are flagged.
const legacyPlaceholderKey = "YOUR_API_KEY"

// Validate checks that both model slots name a usable model: the ref is
// well formed, the provider and model are known, and the provider has the
// credentials it needs. It returns ErrNoModel when nothing is configured,
// otherwise an error listing every problem found (one per line).
func (c *Config) Validate() error {
	if c.StrongModel == "" && c.FastModel == "" {
		return ErrNoModel
	}
	var problems []string
	if p := c.slotProblem("strong_model", c.StrongModel, false); p != "" {
		problems = append(problems, p)
	}
	if p := c.slotProblem("fast_model", c.FastModel, true); p != "" {
		problems = append(problems, p)
	}
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("invalid model configuration:\n%s", strings.Join(problems, "\n"))
}

// slotProblem returns a one-line description of what is wrong with one
// model slot, or "" when it is usable.
func (c *Config) slotProblem(field, ref string, fast bool) string {
	if ref == "" {
		return field + " is not set"
	}
	r, err := ParseModelRef(ref)
	if err != nil {
		return fmt.Sprintf("%s %q is not in \"provider/model-id\" form", field, ref)
	}
	if !slices.Contains(KnownProviders(), r.Provider) {
		return fmt.Sprintf("%s %q: unknown provider %q (known: %s)", field, ref, r.Provider, strings.Join(KnownProviders(), ", "))
	}
	if _, ok := GetKnownModelForProvider(r.Provider, r.ModelID); !ok && !c.acceptsUnlistedModels(r.Provider) {
		return fmt.Sprintf("%s %q: unknown or retired model for provider %s", field, ref, r.Provider)
	}
	if IsKeylessProvider(r.Provider) {
		// Only flag when a detector says so; without one (e.g. in tests
		// that don't import internal/ai) availability is unknown.
		if detect, ok := KeylessProviderAvailable[r.Provider]; ok && detect != nil && !detect() {
			return fmt.Sprintf("%s %q: the %s CLI was not found on PATH", field, ref, r.Provider)
		}
		return ""
	}
	key := c.APIKeyFor(r.Provider)
	if fast && os.Getenv("PRR_AOI_API_KEY") != "" {
		key = os.Getenv("PRR_AOI_API_KEY")
	}
	if key == "" || key == legacyPlaceholderKey {
		return fmt.Sprintf("%s %q: no credentials for provider %s", field, ref, r.Provider)
	}
	return ""
}

// acceptsUnlistedModels reports whether a provider may serve models that
// are not in the known-models table: opencode routes to arbitrary
// sub-providers, copilot-cli serves whatever the org's Copilot model
// policies enable, and a base_url override points at an endpoint whose
// catalogue prr cannot know.
func (c *Config) acceptsUnlistedModels(provider string) bool {
	return provider == "opencode" || provider == "copilot-cli" || c.ProviderConfigFor(provider).BaseURL != ""
}

// ModelRefs returns the parsed strong and fast model refs. Call it only
// on a config that passed Validate; malformed refs come back zero-valued.
func (c *Config) ModelRefs() (strong, fast ModelRef) {
	strong, _ = ParseModelRef(c.StrongModel)
	fast, _ = ParseModelRef(c.FastModel)
	return strong, fast
}
