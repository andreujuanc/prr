package ai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// TestGeminiThinkingBudget_PerCall pins that a budget carried on the
// context wins over the provider's configured one for that call only,
// and only for the client it was set for. The TUI runs a review and
// several chats at once on one provider; each must keep its own budget
// (review high, chat low) without writing the shared provider config,
// which a concurrent run reads. A PR review hands the same context to
// the AOI client, which must keep its own configured budget.
func TestGeminiThinkingBudget_PerCall(t *testing.T) {
	var mu sync.Mutex
	var budgets []int // thinkingBudget per request, -1 = no thinkingConfig
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req geminiRequest
		if err := json.Unmarshal(body, &req); err != nil {
			t.Errorf("bad request body: %v", err)
		}
		b := -1
		if req.GenerationConfig != nil && req.GenerationConfig.ThinkingConfig != nil {
			b = req.GenerationConfig.ThinkingConfig.ThinkingBudget
		}
		mu.Lock()
		budgets = append(budgets, b)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"ok\"}]},\"finishReason\":\"STOP\"}]}\n\n")
	}))
	defer srv.Close()

	provider := &GeminiProvider{APIKey: "k", Model: "m", BaseURL: srv.URL}
	provider.ModelConfig.ThinkingBudget = 8192
	main := NewAgent(provider, nil)
	aoiProvider := &GeminiProvider{APIKey: "k", Model: "m", BaseURL: srv.URL}
	aoiProvider.ModelConfig.ThinkingBudget = 512
	aoi := NewAgent(aoiProvider, nil)

	call := func(ctx context.Context, c Client) {
		if _, err := c.ChatStream(ctx, "", []Message{{Role: "user", Content: "hi"}}, nil); err != nil {
			t.Fatalf("ChatStream: %v", err)
		}
	}

	call(WithThinkingBudget(context.Background(), main, 1024), main) // chat budget
	call(WithThinkingBudget(context.Background(), main, 0), main)    // thinking off
	call(context.Background(), main)                                 // configured budget
	call(WithThinkingBudget(context.Background(), main, 1024), aoi)  // not aoi's budget

	want := []int{1024, -1, 8192, 512}
	if len(budgets) != len(want) {
		t.Fatalf("got %d requests, want %d (%v)", len(budgets), len(want), budgets)
	}
	for i := range want {
		if budgets[i] != want[i] {
			t.Errorf("request %d thinkingBudget = %d, want %d (all: %v)", i, budgets[i], want[i], budgets)
		}
	}
	if provider.ModelConfig.ThinkingBudget != 8192 {
		t.Errorf("per-call budget leaked into provider config: %d", provider.ModelConfig.ThinkingBudget)
	}
}
