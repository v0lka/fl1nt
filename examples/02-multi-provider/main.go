// Command example02 demonstrates multi-provider routing with fl1nt/llm:
//
//   - three wire protocols (OpenAI Chat Completions, Anthropic Messages,
//     Google generateContent) reached through a Router,
//   - runtime model switching with SetModel,
//   - composite ("provider/model") vs bare model identifiers,
//   - a per-request provider override (ChatRequest.Provider),
//   - protocol detection and a shared usage tracker.
//
// Offline by default: one in-process fake endpoint serves all three protocols
// by dispatching on the request path. Pass -live to use the real providers
// named by OPENAI_API_KEY / ANTHROPIC_API_KEY / GEMINI_API_KEY.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"time"

	"github.com/v0lka/fl1nt/llm"
)

func main() {
	live := flag.Bool("live", false, "use the real providers from env keys instead of the in-process fake")
	flag.Parse()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	registry := llm.NewModelRegistry(nil)

	providers, closeFn := buildProviders(*live)
	defer closeFn()

	router, err := llm.NewRouter(ctx, llm.RouterConfig{
		Providers:  providers,
		MaxRetries: -1,
	}, registry)
	if err != nil {
		log.Fatalf("NewRouter: %v", err)
	}

	// --- Protocol detection is pure model-name inspection. ---
	for _, m := range []string{"gpt-4o", "claude-3-5-sonnet", "gemini-1.5-pro", "grok-2"} {
		fmt.Printf("DetectProtocol(%q) = %s\n", m, llm.DetectProtocol(m))
	}

	tracker := llm.NewUsageTracker()
	caller := llm.NewTrackingCaller(router, tracker)

	// --- 1. Default (first provider, first model). ---
	fmt.Printf("\n[1] active = %s\n", router.ActiveModel())
	ask(ctx, caller, "Which provider am I on? Answer tersely.")

	// --- 2. Switch to the Anthropic provider by composite ID. ---
	if *live {
		mustSet(ctx, router, "anthropic/claude-3-5-sonnet-latest")
	} else {
		mustSet(ctx, router, "anthropic/claude-3-5-sonnet")
	}
	fmt.Printf("\n[2] switched to %s (provider %s)\n", router.ActiveModel(), router.ActiveProviderName())
	ask(ctx, caller, "Which provider am I on now?")

	// --- 3. Switch to the Google protocol through an openai-typed entry. ---
	if *live {
		mustSet(ctx, router, "google/gemini-1.5-pro")
	} else {
		mustSet(ctx, router, "google/gemini-1.5-pro")
	}
	fmt.Printf("\n[3] switched to %s\n", router.ActiveModel())
	ask(ctx, caller, "Which provider am I on now?")

	// --- 4. Per-request override: keep the router on Gemini, but route this ---
	// one call to the OpenAI provider. The model must exist on that provider.
	fmt.Printf("\n[4] active stays %s, but this request pins provider=openai\n", router.ActiveModel())
	resp, err := caller.Call(ctx, llm.ChatRequest{
		Provider:  "openai",
		Model:     "gpt-4o",
		Messages:  []llm.Message{{Role: "user", Content: "Pinned to OpenAI for one call."}},
		MaxTokens: 32,
	})
	if err != nil {
		log.Fatalf("pinned call: %v", err)
	}
	fmt.Printf("    -> %s\n", resp.Message.Content)

	// --- 5. Composite identifier helpers. ---
	id := llm.CompositeModelID("openai", "gpt-4o")
	prov, bare, ok := llm.ParseCompositeModelID(id)
	fmt.Printf("\n[5] id=%q -> provider=%q model=%q ok=%v composite=%v bareOf(%q)=%q\n",
		id, prov, bare, ok, llm.IsCompositeModelID(id), id, llm.BareModel(id))

	in, out := tracker.Totals()
	fmt.Printf("\nsession totals: in=%d out=%d\n", in, out)
}

func mustSet(ctx context.Context, r *llm.Router, model string) {
	if err := r.SetModel(ctx, model); err != nil {
		log.Fatalf("SetModel(%q): %v", model, err)
	}
}

func ask(ctx context.Context, c llm.Caller, question string) {
	resp, err := c.Call(ctx, llm.ChatRequest{
		Messages:  []llm.Message{{Role: "user", Content: question}},
		MaxTokens: 32,
	})
	if err != nil {
		log.Fatalf("Call: %v", err)
	}
	fmt.Printf("    -> %s (stop=%s)\n", resp.Message.Content, resp.StopReason)
}

// buildProviders returns the provider entries and a cleanup for the fake server.
func buildProviders(live bool) ([]llm.ProviderEntry, func()) {
	if live {
		var entries []llm.ProviderEntry
		if k := os.Getenv("OPENAI_API_KEY"); k != "" {
			entries = append(entries, llm.ProviderEntry{Name: "openai", ProviderType: "openai", APIKey: k, Models: []string{"gpt-4o"}})
		}
		if k := os.Getenv("ANTHROPIC_API_KEY"); k != "" {
			entries = append(entries, llm.ProviderEntry{Name: "anthropic", ProviderType: "anthropic", APIKey: k, Models: []string{"claude-3-5-sonnet-latest"}})
		}
		if k := os.Getenv("GEMINI_API_KEY"); k != "" {
			entries = append(entries, llm.ProviderEntry{Name: "google", ProviderType: "openai", APIKey: k, Models: []string{"gemini-1.5-pro"}})
		}
		if len(entries) == 0 {
			log.Fatal("-live needs at least one of OPENAI_API_KEY, ANTHROPIC_API_KEY, GEMINI_API_KEY")
		}
		return entries, func() {}
	}

	srv := newMultiProtocolServer()
	return []llm.ProviderEntry{
		{Name: "openai", ProviderType: "openai", APIKey: "k", BaseURL: srv.URL, Models: []string{"gpt-4o"}},
		{Name: "anthropic", ProviderType: "anthropic", APIKey: "k", BaseURL: srv.URL, Models: []string{"claude-3-5-sonnet"}},
		{Name: "google", ProviderType: "openai", APIKey: "k", BaseURL: srv.URL, Models: []string{"gemini-1.5-pro"}},
	}, srv.Close
}

// newMultiProtocolServer serves the three wire protocols from one endpoint.
func newMultiProtocolServer() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "c1", "object": "chat.completion", "created": 1, "model": "gpt-4o",
				"choices": []any{map[string]any{
					"index": 0, "message": map[string]any{"role": "assistant", "content": "I am the OpenAI-compatible (Chat Completions) provider."},
					"finish_reason": "stop",
				}},
				"usage": map[string]any{"prompt_tokens": 12, "completion_tokens": 9, "total_tokens": 21},
			})
		case strings.HasSuffix(r.URL.Path, "/messages"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "msg_1", "type": "message", "role": "assistant", "model": "claude-3-5-sonnet",
				"content":     []any{map[string]any{"type": "text", "text": "I am the Anthropic Messages provider."}},
				"stop_reason": "end_turn", "stop_sequence": nil,
				"usage": map[string]any{"input_tokens": 14, "output_tokens": 8},
			})
		case strings.Contains(r.URL.Path, ":generateContent"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"candidates": []any{map[string]any{
					"content":      map[string]any{"role": "model", "parts": []any{map[string]any{"text": "I am the Google generateContent provider."}}},
					"finishReason": "STOP",
				}},
				"usageMetadata": map[string]any{"promptTokenCount": 11, "candidatesTokenCount": 7, "totalTokenCount": 18},
			})
		default:
			http.NotFound(w, r)
		}
	}))
}
