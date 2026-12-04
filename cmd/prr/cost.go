package main

import (
	"fmt"
	"strings"

	"github.com/andreujuanc/prr/internal/ai"
	"github.com/andreujuanc/prr/internal/audit"
	"github.com/andreujuanc/prr/internal/config"
)

// laneCost is what prr can say about one lane's (fast or strong) spend.
type laneCost struct {
	USD      float64
	KnownUSD bool    // false: no honest dollar figure exists for this lane
	Credits  float64 // Copilot AI credits reported by the provider
	Idle     bool    // the lane made no calls and spent nothing
}

// laneCostOf prices one lane's usage. A provider-reported cost wins
// over the token-price estimate. GitHub Copilot providers (copilot-cli,
// github-copilot) bill against a subscription or in AI credits, and
// their known-models entries are priced 0 (an unlisted copilot-cli
// model would even hit DefaultPricing's generic fallback), so without a
// reported cost their dollar figure is unknown rather than $0 — printing
// one would be fabricated.
//
// For the claude-code provider the estimate uses the shadow API price
// (see config.EstimateCost); the call counts are the number to steer by.
//
// A lane that spent nothing is Idle whatever its provider: there is no
// unknown cost to flag, so it must neither print "n/a" nor mark the
// total as partial.
func laneCostOf(u ai.TokenUsage, ref config.ModelRef) laneCost {
	if u.Calls == 0 && u.InputTokens == 0 && u.OutputTokens == 0 &&
		u.AICredits == 0 && u.ReportedCostUSD == 0 {
		return laneCost{Idle: true}
	}
	c := laneCost{Credits: u.AICredits}
	if u.ReportedCostUSD > 0 {
		c.USD, c.KnownUSD = u.ReportedCostUSD, true
		return c
	}
	if ref.Provider == "copilot-cli" || ref.Provider == "github-copilot" {
		return c
	}
	p := audit.DefaultPricing(ref.ModelID)
	c.USD = float64(u.InputTokens)/1_000_000*p.InputPerMTok +
		float64(u.OutputTokens)/1_000_000*p.OutputPerMTok
	c.KnownUSD = true
	return c
}

// String renders the lane's cost: a dollar estimate, AI credits, both,
// or an explicit "n/a" — never a $ figure prr does not know.
func (c laneCost) String() string {
	if c.Idle {
		return "no cost"
	}
	var parts []string
	if c.KnownUSD {
		parts = append(parts, fmt.Sprintf("~$%.4f", c.USD))
	}
	if c.Credits > 0 {
		parts = append(parts, fmt.Sprintf("%.2f AI credits", c.Credits))
	}
	if len(parts) == 0 {
		return "cost n/a (Copilot subscription)"
	}
	return strings.Join(parts, " + ")
}

// formatCostTotal sums dollars over the lanes that have a known dollar
// cost and AI credits separately, keeping the two units apart. A lane
// that spent something but has neither is called out so the total does
// not pass for the whole run; an Idle lane is skipped. ok is false
// when no lane has either, so callers print no total at all instead of
// a misleading $0.
func formatCostTotal(lanes ...laneCost) (s string, ok bool) {
	var sum laneCost
	partial := false
	for _, l := range lanes {
		if l.Idle {
			continue
		}
		if l.KnownUSD {
			sum.USD += l.USD
			sum.KnownUSD = true
		} else if l.Credits <= 0 {
			partial = true
		}
		sum.Credits += l.Credits
	}
	if !sum.KnownUSD && sum.Credits <= 0 {
		return "", false
	}
	s = sum.String()
	if partial {
		s += " (excl. Copilot subscription)"
	}
	return s, true
}
