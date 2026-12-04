package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/andreujuanc/prr/internal/ai"
	"github.com/andreujuanc/prr/internal/audit"
	"github.com/andreujuanc/prr/internal/config"
)

// TestLaneCostFormatting pins the rule that a lane's dollar cost is only
// printed when prr actually knows it. Copilot providers are priced 0 in
// known_models (and unlisted copilot-cli IDs hit DefaultPricing's generic
// fallback), so a $ figure for them is fabricated — "$0.0000" reads as
// "free", the fallback as a real bill. Credits and dollars are different
// units and must never be summed into one number.
func TestLaneCostFormatting(t *testing.T) {
	mtok := ai.TokenUsage{InputTokens: 1_000_000, OutputTokens: 1_000_000, Calls: 3}
	var idle ai.TokenUsage
	withCredits := func(u ai.TokenUsage, c float64) ai.TokenUsage { u.AICredits = c; return u }
	withReported := func(u ai.TokenUsage, usd float64) ai.TokenUsage { u.ReportedCostUSD = usd; return u }

	gemini := config.ModelRef{Provider: "gemini", ModelID: "gemini-3.1-flash-lite"}
	gp := audit.DefaultPricing(gemini.ModelID)
	geminiUSD := gp.InputPerMTok + gp.OutputPerMTok
	if geminiUSD == 0 {
		t.Fatalf("test premise: %s must be a priced model", gemini.ModelID)
	}
	geminiStr := fmt.Sprintf("~$%.4f", geminiUSD)

	copilotCLI := config.ModelRef{Provider: "copilot-cli", ModelID: "gpt-6.2-sol"}
	unlistedCLI := config.ModelRef{Provider: "copilot-cli", ModelID: "some-future-model"}
	ghCopilot := config.ModelRef{Provider: "github-copilot", ModelID: "gpt-5-mini"}
	opencode := config.ModelRef{Provider: "opencode", ModelID: "opencode/big-pickle"}

	type lane struct {
		u   ai.TokenUsage
		ref config.ModelRef
	}
	tests := []struct {
		name      string
		fast      lane
		strong    lane
		wantFast  string
		wantStrng string
		wantTotal string // "" means no total line at all
	}{
		{
			name:      "copilot-cli with credits shows credits, not $",
			fast:      lane{withCredits(mtok, 1.2), copilotCLI},
			strong:    lane{withCredits(mtok, 2.2), copilotCLI},
			wantFast:  "1.20 AI credits",
			wantStrng: "2.20 AI credits",
			wantTotal: "3.40 AI credits",
		},
		{
			name:      "github-copilot has no known cost and no $0 total",
			fast:      lane{mtok, ghCopilot},
			strong:    lane{mtok, ghCopilot},
			wantFast:  "cost n/a (Copilot subscription)",
			wantStrng: "cost n/a (Copilot subscription)",
			wantTotal: "",
		},
		{
			name:      "unlisted copilot-cli model does not fall back to a fabricated price",
			fast:      lane{mtok, unlistedCLI},
			strong:    lane{withCredits(mtok, 0.5), unlistedCLI},
			wantFast:  "cost n/a (Copilot subscription)",
			wantStrng: "0.50 AI credits",
			wantTotal: "0.50 AI credits (excl. Copilot subscription)",
		},
		{
			name:      "priced provider is estimated from the price table",
			fast:      lane{mtok, gemini},
			strong:    lane{mtok, gemini},
			wantFast:  geminiStr,
			wantStrng: geminiStr,
			wantTotal: fmt.Sprintf("~$%.4f", 2*geminiUSD),
		},
		{
			name:      "reported cost wins over the price table",
			fast:      lane{withReported(mtok, 0.0123), opencode},
			strong:    lane{withReported(mtok, 0.5), gemini},
			wantFast:  "~$0.0123",
			wantStrng: "~$0.5000",
			wantTotal: "~$0.5123",
		},
		{
			name:      "reported cost on a copilot lane is a known $",
			fast:      lane{withReported(mtok, 0.25), ghCopilot},
			strong:    lane{mtok, ghCopilot},
			wantFast:  "~$0.2500",
			wantStrng: "cost n/a (Copilot subscription)",
			wantTotal: "~$0.2500 (excl. Copilot subscription)",
		},
		{
			name:      "mixed $ and credits are summed separately",
			fast:      lane{mtok, gemini},
			strong:    lane{withCredits(mtok, 3.4), copilotCLI},
			wantFast:  geminiStr,
			wantStrng: "3.40 AI credits",
			wantTotal: geminiStr + " + 3.40 AI credits",
		},
		{
			name:      "mixed $ and unknown lane says the total is partial",
			fast:      lane{mtok, gemini},
			strong:    lane{mtok, ghCopilot},
			wantFast:  geminiStr,
			wantStrng: "cost n/a (Copilot subscription)",
			wantTotal: geminiStr + " (excl. Copilot subscription)",
		},
		{
			name:      "idle copilot lane is no cost and does not taint a credits total",
			fast:      lane{idle, ghCopilot},
			strong:    lane{withCredits(mtok, 1.2), copilotCLI},
			wantFast:  "no cost",
			wantStrng: "1.20 AI credits",
			wantTotal: "1.20 AI credits",
		},
		{
			name:      "idle copilot lane does not taint a $ total",
			fast:      lane{mtok, gemini},
			strong:    lane{idle, copilotCLI},
			wantFast:  geminiStr,
			wantStrng: "no cost",
			wantTotal: geminiStr,
		},
		{
			name:      "idle priced lane is no cost, not $0",
			fast:      lane{idle, gemini},
			strong:    lane{withReported(mtok, 0.5), opencode},
			wantFast:  "no cost",
			wantStrng: "~$0.5000",
			wantTotal: "~$0.5000",
		},
		{
			name:      "all lanes idle prints no total",
			fast:      lane{idle, ghCopilot},
			strong:    lane{idle, gemini},
			wantFast:  "no cost",
			wantStrng: "no cost",
			wantTotal: "",
		},
		{
			name:      "copilot lane with tokens but no counted calls still spent something",
			fast:      lane{ai.TokenUsage{InputTokens: 10}, ghCopilot},
			strong:    lane{mtok, gemini},
			wantFast:  "cost n/a (Copilot subscription)",
			wantStrng: geminiStr,
			wantTotal: geminiStr + " (excl. Copilot subscription)",
		},
		{
			name:      "copilot lane with calls but no tokens still spent something",
			fast:      lane{ai.TokenUsage{Calls: 1}, ghCopilot},
			strong:    lane{idle, ghCopilot},
			wantFast:  "cost n/a (Copilot subscription)",
			wantStrng: "no cost",
			wantTotal: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fast := laneCostOf(tt.fast.u, tt.fast.ref)
			strong := laneCostOf(tt.strong.u, tt.strong.ref)
			if got := fast.String(); got != tt.wantFast {
				t.Errorf("fast = %q, want %q", got, tt.wantFast)
			}
			if got := strong.String(); got != tt.wantStrng {
				t.Errorf("strong = %q, want %q", got, tt.wantStrng)
			}
			total, ok := formatCostTotal(fast, strong)
			if ok != (tt.wantTotal != "") || total != tt.wantTotal {
				t.Errorf("total = %q, %v; want %q", total, ok, tt.wantTotal)
			}
			for _, s := range []string{fast.String(), strong.String(), total} {
				if strings.Contains(s, "$0.0000") {
					t.Errorf("printed a $0 figure: %q", s)
				}
			}
		})
	}
}
