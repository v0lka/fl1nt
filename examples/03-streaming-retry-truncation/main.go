// Command example03 demonstrates three llm behaviours that matter in real
// agent traffic:
//
//  1. opt-in streaming: ChatRequest.DeltaSink receives incremental text as it
//     arrives, while the assembled ChatResponse is identical to the sync path;
//  2. retry with exponential backoff: the Router retries transient 5xx errors
//     (SDK-internal retries are disabled here with a static TokenSource so the
//     Router owns the policy);
//  3. the advisory truncation signal ChatResponse.TruncatedByTokenLimit,
//     which stays independent of StopReason.
//
// Everything runs offline against in-process fake endpoints. Pass -live to use
// OPENAI_API_KEY against the real OpenAI API (streaming + truncation parts).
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
	"sync/atomic"
	"time"

	"github.com/v0lka/fl1nt/llm"
)

// staticTokenSource pins one bearer token. Supplying a TokenSource makes the
// OpenAI SDK hand retry policy to the Router (option.WithMaxRetries(0)).
type staticTokenSource struct{}

func (staticTokenSource) Token(context.Context) (llm.BearerToken, error) {
	return llm.BearerToken{AccessToken: "fake-token", TokenType: "Bearer"}, nil
}

func main() {
	live := flag.Bool("live", false, "use the real OpenAI API instead of the in-process fakes")
	flag.Parse()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	if *live {
		runLive(ctx)
		return
	}

	streaming(ctx)
	retry(ctx)
	truncation(ctx)
}

func newRouter(ctx context.Context, baseURL string, cfg llm.RouterConfig) *llm.Router {
	cfg.Providers = []llm.ProviderEntry{{
		Name:         "openai",
		ProviderType: "openai",
		APIKey:       "k",
		BaseURL:      baseURL,
		Models:       []string{"gpt-4o"},
		TokenSource:  staticTokenSource{},
	}}
	r, err := llm.NewRouter(ctx, cfg, llm.NewModelRegistry(nil))
	if err != nil {
		log.Fatalf("NewRouter: %v", err)
	}
	return r
}

// --- 1. Streaming -----------------------------------------------------------

func streaming(ctx context.Context) {
	fmt.Println("=== 1. streaming via DeltaSink ===")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		chunks := []string{
			`{"id":"1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","content":"fl1nt "},"finish_reason":""}]}`,
			`{"id":"1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{"content":"streams "},"finish_reason":""}]}`,
			`{"id":"1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{"content":"deltas."},"finish_reason":""}]}`,
			`{"id":"1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
			`{"id":"1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[],"usage":{"prompt_tokens":8,"completion_tokens":4,"total_tokens":12}}`,
		}
		for _, c := range chunks {
			fmt.Fprintf(w, "data: %s\n\n", c)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	router := newRouter(ctx, srv.URL, llm.RouterConfig{MaxRetries: -1})
	var pieces []string
	resp, err := router.Call(ctx, llm.ChatRequest{
		Messages:  []llm.Message{{Role: "user", Content: "stream please"}},
		MaxTokens: 32,
		DeltaSink: func(d llm.StreamDelta) error {
			pieces = append(pieces, d.Text)
			fmt.Printf("  delta: %q\n", d.Text)
			return nil
		},
	})
	if err != nil {
		log.Fatalf("stream call: %v", err)
	}
	fmt.Printf("  assembled content: %q (stop=%s, usage=%d/%d)\n\n",
		resp.Message.Content, resp.StopReason, resp.Usage.InputTokens, resp.Usage.OutputTokens)
}

// --- 2. Retry with backoff --------------------------------------------------

func retry(ctx context.Context) {
	fmt.Println("=== 2. retry on transient 503 ===")
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n <= 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprintf(w, `{"error":{"message":"try again","type":"server_error"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "ok", "object": "chat.completion", "created": 1, "model": "gpt-4o",
			"choices": []any{map[string]any{
				"index": 0, "message": map[string]any{"role": "assistant", "content": "recovered"},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{"prompt_tokens": 5, "completion_tokens": 2, "total_tokens": 7},
		})
	}))
	defer srv.Close()

	router := newRouter(ctx, srv.URL, llm.RouterConfig{
		MaxRetries:     3,
		InitialBackoff: 30 * time.Millisecond,
		MaxBackoff:     100 * time.Millisecond,
	})

	start := time.Now()
	resp, err := router.Call(ctx, llm.ChatRequest{
		Messages:  []llm.Message{{Role: "user", Content: "hi"}},
		MaxTokens: 16,
	})
	if err != nil {
		log.Fatalf("retry call: %v", err)
	}
	fmt.Printf("  http attempts: %d, elapsed: %v\n", attempts.Load(), time.Since(start).Round(time.Millisecond))
	fmt.Printf("  result: %q\n", resp.Message.Content)

	// IsRetryable inspects the typed *llm.Error classification.
	typed := llm.NewError("openai", http.StatusTooManyRequests, true, nil)
	fmt.Printf("  IsRetryable(%d-class error) = %v\n\n", typed.StatusCode, llm.IsRetryable(typed))
}

// --- 3. Truncation signal ---------------------------------------------------

func truncation(ctx context.Context) {
	fmt.Println("=== 3. truncation signal ===")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// finish_reason "length" = the model hit its output-token cap.
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "t", "object": "chat.completion", "created": 1, "model": "gpt-4o",
			"choices": []any{map[string]any{
				"index": 0, "message": map[string]any{"role": "assistant", "content": "A very long answer that was cut off mid-"},
				"finish_reason": "length",
			}},
			"usage": map[string]any{"prompt_tokens": 5, "completion_tokens": 16, "total_tokens": 21},
		})
	}))
	defer srv.Close()

	router := newRouter(ctx, srv.URL, llm.RouterConfig{MaxRetries: -1})
	resp, err := router.Call(ctx, llm.ChatRequest{
		Messages:  []llm.Message{{Role: "user", Content: "write a lot"}},
		MaxTokens: 16,
	})
	if err != nil {
		log.Fatalf("truncation call: %v", err)
	}
	fmt.Printf("  stop=%s truncated_by_token_limit=%v content=%q\n",
		resp.StopReason, resp.TruncatedByTokenLimit, resp.Message.Content)
}

// --- live mode --------------------------------------------------------------

func runLive(ctx context.Context) {
	key := os.Getenv("OPENAI_API_KEY")
	if key == "" {
		log.Fatal("-live requires OPENAI_API_KEY")
	}
	router, err := llm.NewRouter(ctx, llm.RouterConfig{
		Providers: []llm.ProviderEntry{{
			Name: "openai", ProviderType: "openai", APIKey: key, Models: []string{"gpt-4o-mini"},
		}},
		MaxRetries: 3,
	}, llm.NewModelRegistry(nil))
	if err != nil {
		log.Fatal(err)
	}
	resp, err := router.Call(ctx, llm.ChatRequest{
		Messages:  []llm.Message{{Role: "user", Content: "Count from 1 to 5."}},
		MaxTokens: 32,
		DeltaSink: func(d llm.StreamDelta) error { fmt.Print(d.Text); return nil },
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("\n(live) assembled=%q truncated=%v\n", resp.Message.Content, resp.TruncatedByTokenLimit)
}
