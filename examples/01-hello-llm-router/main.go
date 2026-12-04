// Command example01 is the simplest end-to-end fl1nt program: it routes a
// single chat request through llm.Router to an OpenAI-compatible endpoint,
// resolves model metadata from the model registry, counts tokens, and tracks
// usage.
//
// By default it runs fully offline against an in-process fake
// OpenAI-compatible server (no API key, deterministic). Pass -live to talk to
// the real OpenAI API instead (requires OPENAI_API_KEY).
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
	"time"

	"github.com/v0lka/fl1nt/llm"
)

func main() {
	live := flag.Bool("live", false, "call the real OpenAI API (needs OPENAI_API_KEY) instead of the in-process fake")
	flag.Parse()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// --- 1. Choose an endpoint: fake (offline) or the real provider (live). ---
	var (
		baseURL  string
		apiKey   = "fake-key"
		closeSrv func()
	)
	if *live {
		apiKey = os.Getenv("OPENAI_API_KEY")
		if apiKey == "" {
			log.Fatal("-live requires OPENAI_API_KEY")
		}
		baseURL = "" // empty = the provider's default OpenAI endpoint
		closeSrv = func() {}
	} else {
		srv := newFakeOpenAIServer()
		baseURL = srv.URL
		closeSrv = srv.Close
	}
	defer closeSrv()

	// --- 2. The model registry supplies metadata (context window, limits). ---
	// nil means "built-in catalog only"; overrides would be passed here.
	registry := llm.NewModelRegistry(nil)
	meta, known := registry.Resolve(ctx, "gpt-4o-mini")
	fmt.Printf("model gpt-4o-mini: known=%v context_window=%d output_limit=%d\n",
		known, meta.ContextWindow, meta.OutputLimit)

	// --- 3. Build a router with one OpenAI-compatible provider. ---
	router, err := llm.NewRouter(ctx, llm.RouterConfig{
		Providers: []llm.ProviderEntry{{
			Name:         "openai",
			ProviderType: "openai",
			APIKey:       apiKey,
			BaseURL:      baseURL,
			Models:       []string{"gpt-4o-mini"},
		}},
		MaxRetries: -1, // this example is deterministic; no retries
	}, registry)
	if err != nil {
		log.Fatalf("NewRouter: %v", err)
	}
	fmt.Printf("active model: %s (provider: %s)\n", router.ActiveModel(), router.ActiveProviderName())

	// --- 4. Token counting is layered on top, for context budgeting. ---
	counter := llm.NewSimpleTokenCounter()
	msgs := []llm.Message{
		{Role: "system", Content: "You answer in one short sentence."},
		{Role: "user", Content: "Say hello and name the library you are running through."},
	}
	fmt.Printf("estimated prompt tokens: %d\n", counter.CountMessages(msgs))

	// --- 5. Wrap the router so token usage is accumulated across calls. ---
	tracker := llm.NewUsageTracker()
	caller := llm.NewTrackingCaller(router, tracker)

	resp, err := caller.Call(ctx, llm.ChatRequest{
		Messages:  msgs,
		MaxTokens: 64,
	})
	if err != nil {
		log.Fatalf("Call: %v", err)
	}

	fmt.Printf("assistant: %s\n", resp.Message.Content)
	fmt.Printf("stop reason: %s\n", resp.StopReason)
	fmt.Printf("usage this call: in=%d out=%d\n", resp.Usage.InputTokens, resp.Usage.OutputTokens)

	in, out := tracker.Totals()
	fmt.Printf("session totals: in=%d out=%d\n", in, out)
}

// newFakeOpenAIServer returns an httptest server answering the OpenAI Chat
// Completions wire format. It is intentionally tiny: one assistant message and
// a usage block, which is all the provider needs to build a ChatResponse.
func newFakeOpenAIServer() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		body := map[string]any{
			"id":      "chatcmpl-example",
			"object":  "chat.completion",
			"created": 1,
			"model":   "gpt-4o-mini",
			"choices": []any{map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "Hello! I am running through the fl1nt library."},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{"prompt_tokens": 21, "completion_tokens": 11, "total_tokens": 32},
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
}
