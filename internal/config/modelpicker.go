package config

import (
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
)

// Model selection helpers shared by the interactive selector (prr config,
// and the first-run prompt of the TUI / prr review / prr audit) and the
// non-interactive env-var override. The selector UI itself lives in
// cmd/prr: it needs provider sign-in code from internal/ai, which this
// package cannot import.

// ApplyEnvOverrides lets PRR_REVIEW_MODEL / PRR_AOI_MODEL override the
// strong / fast slot for this process — the no-config path for headless
// use (CI). Each variable overrides its own slot; either may be a bare
// model ID or a full "provider/model-id" ref. Bare IDs are resolved
// against the configured providers (so CI can pin a model without
// knowing which provider it lives under).
//
// PRR_REVIEW_EFFORT / PRR_AOI_EFFORT do the same for the slots' effort
// (validated against the provider when its client is built), and
// PRR_COPILOT_MAX_AI_CREDITS sets providers.copilot-cli.max_ai_credits.
//
// The overrides are never persisted: callers must not Save a config
// they applied them to.
func (c *Config) ApplyEnvOverrides() {
	if v := os.Getenv("PRR_REVIEW_MODEL"); v != "" {
		c.StrongModel = c.qualifyModelRef(v)
	}
	if v := os.Getenv("PRR_AOI_MODEL"); v != "" {
		c.FastModel = c.qualifyModelRef(v)
	}
	if v := strings.TrimSpace(os.Getenv("PRR_REVIEW_EFFORT")); v != "" {
		c.StrongEffort = v
	}
	if v := strings.TrimSpace(os.Getenv("PRR_AOI_EFFORT")); v != "" {
		c.FastEffort = v
	}
	if v := strings.TrimSpace(os.Getenv("PRR_COPILOT_MAX_AI_CREDITS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			log.Printf("Warning: ignoring PRR_COPILOT_MAX_AI_CREDITS=%q — expected a whole number of AI credits (0 = no cap)", v)
		} else {
			if c.Providers == nil {
				c.Providers = make(map[string]ProviderConfig)
			}
			pc := c.Providers["copilot-cli"]
			pc.MaxAICredits = n
			c.Providers["copilot-cli"] = pc
		}
	}
}

func (c *Config) qualifyModelRef(s string) string {
	if strings.Contains(s, "/") {
		return s
	}
	return c.resolveModelProvider(s)
}

// resolveModelProvider resolves a bare model ID to "provider/model"
// format, preferring a provider the user has actually configured with
// an API key — or, for keyless providers like claude-code, one that's
// detected on PATH.
func (c *Config) resolveModelProvider(modelID string) string {
	for provName, pc := range c.Providers {
		if pc.APIKey == "" && !IsKeylessProvider(provName) {
			continue
		}
		if _, ok := GetKnownModelForProvider(provName, modelID); ok {
			return provName + "/" + modelID
		}
	}
	if km, ok := GetKnownModel(modelID); ok {
		return km.Provider + "/" + modelID
	}
	return modelID
}

// FormatModelLabel renders a strong-model option for the selector.
func FormatModelLabel(m KnownModel, bench *BenchmarkResults) string {
	thinking := ""
	if m.Thinking {
		thinking = "[thinking]"
	}
	return fmt.Sprintf("%-16s %-24s %-10s %s  $%.2f/$%.2f per 1M tok",
		"["+m.Provider+"]", m.Label, thinking, m.SpeedIcon(), m.InputPricePer1M, m.OutputPricePer1M)
}

// FormatAOIModelLabel renders a fast-model option for the selector,
// showing AOI benchmark numbers when available.
func FormatAOIModelLabel(m KnownModel, bench *BenchmarkResults) string {
	if bm := bench.GetModelBenchmark(m.ID); bm != nil {
		return fmt.Sprintf("%-16s %-24s %.0f%% recall  %.1fs  $%.3f/scan",
			"["+m.Provider+"]", m.Label, bm.RecallPct, float64(bm.LatencyMs)/1000, bm.CostPerScan)
	}
	return fmt.Sprintf("%-16s %-24s %s  $%.2f/$%.2f per 1M tok",
		"["+m.Provider+"]", m.Label, m.SpeedIcon(), m.InputPricePer1M, m.OutputPricePer1M)
}
