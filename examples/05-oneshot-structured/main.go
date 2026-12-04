// Command example05 demonstrates fl1nt/oneshot: one-shot structured-output LLM
// calls with a built-in parse-repair loop.
//
// It shows:
//   - oneshot.Do[T] + ParseJSON extracting a typed value from a reply;
//   - the two-nudge repair ladder (an invalid first reply is re-asked with a
//     corrective [System] nudge, not a crash);
//   - the failure policies (error vs. fallback value) after the final refusal;
//   - the KeyLineParser / ParseKeyLines toolkit for JUDGE-style text formats.
//
// Offline by default against an in-process fake OpenAI endpoint. Pass -live to
// use OPENAI_API_KEY.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"time"

	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/oneshot"
)

type weather struct {
	City    string  `json:"city"`
	Celsius float64 `json:"celsius"`
	Source  string  `json:"source"`
}

func main() {
	live := flag.Bool("live", false, "use the real OpenAI API")
	flag.Parse()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	if *live {
		runLive(ctx)
		return
	}

	repairLoop(ctx)
	fallbackPolicy(ctx)
	keyLines()
}

// replyServer answers /chat/completions with the body produced by reply(n),
// where n is the 1-based attempt number.
func replyServer(reply func(n int) string) (*httptest.Server, *atomic.Int32) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := n.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "c", "object": "chat.completion", "created": 1, "model": "gpt-4o-mini",
			"choices": []any{map[string]any{
				"index": 0, "message": map[string]any{"role": "assistant", "content": reply(int(cur))},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 8, "total_tokens": 18},
		})
	}))
	return srv, &n
}

func routerFor(ctx context.Context, baseURL string) *llm.Router {
	r, err := llm.NewRouter(ctx, llm.RouterConfig{
		Providers: []llm.ProviderEntry{{
			Name: "openai", ProviderType: "openai", APIKey: "k", BaseURL: baseURL, Models: []string{"gpt-4o-mini"},
		}},
		MaxRetries: -1,
	}, llm.NewModelRegistry(nil))
	if err != nil {
		log.Fatalf("router: %v", err)
	}
	return r
}

// --- 1. The repair ladder ---------------------------------------------------

func repairLoop(ctx context.Context) {
	fmt.Println("=== 1. parse-repair ladder ===")
	srv, attempts := replyServer(func(n int) string {
		if n == 1 {
			return "Sure! Here is the weather: it is mild." // unparseable
		}
		return "```json\n{\"city\":\"Paris\",\"celsius\":21.5,\"source\":\"weather-api\"}\n```" // fenced JSON
	})
	defer srv.Close()

	router := routerFor(ctx, srv.URL)
	got, err := oneshot.Do(ctx, router,
		llm.ChatRequest{
			Messages:  []llm.Message{{Role: "user", Content: "Return JSON: city, celsius, source."}},
			MaxTokens: 128,
		},
		oneshot.ParseJSON[weather],
		oneshot.Options[weather]{
			Kind:      "weather",
			OnFailure: oneshot.OnFailureError,
			RetryHint: `Reply with ONLY a JSON object: {"city":string,"celsius":number,"source":string}`,
		})
	if err != nil {
		log.Fatalf("Do: %v", err)
	}
	fmt.Printf("  attempts: %d\n", attempts.Load())
	fmt.Printf("  parsed: %+v\n\n", got)
}

// --- 2. Failure policies ----------------------------------------------------

func fallbackPolicy(ctx context.Context) {
	fmt.Println("=== 2. failure policies ===")
	srv, attempts := replyServer(func(int) string { return "no JSON here, ever" })
	defer srv.Close()
	router := routerFor(ctx, srv.URL)

	req := llm.ChatRequest{
		Messages:  []llm.Message{{Role: "user", Content: "Return JSON."}},
		MaxTokens: 32,
	}

	// (a) propagate an error after the third consecutive parse failure.
	_, err := oneshot.Do(ctx, router, req, oneshot.ParseJSON[weather],
		oneshot.Options[weather]{Kind: "weather", OnFailure: oneshot.OnFailureError})
	fmt.Printf("  OnFailureError -> err=%v (attempts=%d)\n", err != nil, attempts.Load())

	// (b) return a typed fallback value instead of failing.
	fallback := weather{City: "unknown", Source: "fallback"}
	got, err := oneshot.Do(ctx, router, req, oneshot.ParseJSON[weather],
		oneshot.Options[weather]{
			Kind:          "weather",
			OnFailure:     oneshot.OnFailureFallback,
			FallbackValue: fallback,
		})
	fmt.Printf("  OnFailureFallback -> value=%+v errIsNil=%v\n\n", got, err == nil)

	// A transport error is never retried here — the router owns that policy.
	deadRouter := routerFor(ctx, "http://127.0.0.1:1")
	_, terr := oneshot.Do(ctx, deadRouter, req, oneshot.ParseJSON[weather],
		oneshot.Options[weather]{OnFailure: oneshot.OnFailureError})
	var le *llm.Error
	fmt.Printf("  transport error surfaced immediately: %v (typed=%v)\n\n",
		terr != nil, errors.As(terr, &le))
}

// --- 3. Key-line parsing toolkit -------------------------------------------

func keyLines() {
	fmt.Println("=== 3. key-line parsing ===")
	judge := "**VERDICT:** ALLOW\n- REASON: the command only lists files\nReasoning: no mutation"
	p := oneshot.NewKeyLineParser("verdict", "reason")
	for _, kv := range p.Parse(judge) {
		fmt.Printf("  %s = %q\n", kv.Key, oneshot.Unquote(oneshot.TrimEmphasis(kv.Value)))
	}

	fmt.Printf("  StripFence: %q\n", oneshot.StripFence("```json\n{\"a\":1}\n```"))
	start, end := "[RESULT]", "[/RESULT]"
	fmt.Printf("  BetweenMarkers: %q\n", mustBetween("[RESULT]42[/RESULT]", start, end))
}

func mustBetween(s, a, b string) string {
	v, _ := oneshot.BetweenMarkers(s, a, b)
	return v
}

func runLive(ctx context.Context) {
	key := os.Getenv("OPENAI_API_KEY")
	if key == "" {
		log.Fatal("-live requires OPENAI_API_KEY")
	}
	router, err := llm.NewRouter(ctx, llm.RouterConfig{
		Providers: []llm.ProviderEntry{{Name: "openai", ProviderType: "openai", APIKey: key, Models: []string{"gpt-4o-mini"}}},
	}, llm.NewModelRegistry(nil))
	if err != nil {
		log.Fatal(err)
	}
	got, err := oneshot.Do(ctx, router, llm.ChatRequest{
		Messages:  []llm.Message{{Role: "user", Content: "Return JSON with city Paris and celsius 21."}},
		MaxTokens: 128,
	}, oneshot.ParseJSON[weather], oneshot.Options[weather]{Kind: "live"})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("(live) %+v\n", got)
}
