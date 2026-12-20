// Command example16 demonstrates fl1nt/llmbudget: adaptive, per-model request
// deadlines learned from live traffic.
//
// It shows:
//   - provider classification and the class floor/ceiling envelopes;
//   - a BudgetTable accumulating timed samples and resolving a deadline;
//   - escalation after a budget expiry;
//   - model extraction from the wire;
//   - a Transport wrapping an http.RoundTripper to arm the deadline and record
//     the single-attempt duration.
//
// Fully offline: the underlying RoundTripper is an in-process stub.
package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/v0lka/fl1nt/llmbudget"
)

func main() {
	fmt.Println("=== 1. provider classes ===")
	for _, p := range []struct{ name, baseURL, override string }{
		{"openai", "https://api.openai.com/v1", ""},
		{"lmstudio", "http://127.0.0.1:1234/v1", ""},
		{"ollama", "http://localhost:11434/v1", ""},
		{"custom", "https://example.com", "local"},
	} {
		c := llmbudget.Classify(p.baseURL, p.override)
		fmt.Printf("  %-9s -> %-8s floor=%-6s ceiling=%s\n", p.name, c, c.Floor(), c.Ceiling())
	}

	fmt.Println("\n=== 2. learning a budget from samples ===")
	table := llmbudget.NewBudgetTable()
	for i := 0; i < 6; i++ {
		// 1000 input + 500 output tokens took 4s each.
		table.Ingest("gpt-4o", 1000, 500, 4*time.Second)
	}
	fmt.Printf("  samples for gpt-4o: %d\n", table.SampleCount("gpt-4o"))

	in := llmbudget.ResolverInput{
		Class:           llmbudget.ClassRemote,
		Key:             "gpt-4o",
		BodyBytes:       4096,
		OutputLimit:     1024,
		AdaptiveEnabled: true,
	}
	before := table.ResolveDeadline(in)
	fmt.Printf("  ResolveDeadline = %s\n", before)

	// An expiry escalates the budget (x2, capped at the ceiling).
	table.Escalate("gpt-4o")
	after := table.ResolveDeadline(in)
	fmt.Printf("  after Escalate  = %s (escalated=%v)\n", after, after > before)

	// A fixed global timeout bypasses the adaptive budget entirely.
	fixed := in
	fixed.GlobalRequestTimeout = 7 * time.Second
	fmt.Printf("  with GlobalRequestTimeout=7s -> %s\n", table.ResolveDeadline(fixed))

	// Warmup: a fresh model has no fit and falls back to the class envelope.
	fresh := llmbudget.ResolverInput{Class: llmbudget.ClassLocal, Key: "never-seen", BodyBytes: 1024, AdaptiveEnabled: true}
	fmt.Printf("  unseen local model -> %s (floor=%s)\n", table.ResolveDeadline(fresh), llmbudget.ClassLocal.Floor())

	fmt.Println("\n=== 3. extracting the model from the wire ===")
	u, _ := url.Parse("https://api.openai.com/v1/chat/completions")
	for _, body := range []string{`{"model":"gpt-4o","messages":[]}`, `{"messages":[]}`} {
		m, ok := llmbudget.ExtractModel(llmbudget.WireJSONModel, u, []byte(body))
		fmt.Printf("  ExtractModel(%s) = %q ok=%v\n", body, m, ok)
	}

	fmt.Println("\n=== 4. budget Transport ===")
	base := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		time.Sleep(5 * time.Millisecond) // simulate a fast provider
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
			Request:    req,
		}, nil
	})

	tr := llmbudget.NewTransport(base, llmbudget.TransportOptions{
		Table:           table,
		Class:           llmbudget.ClassRemote,
		Wire:            llmbudget.WireJSONModel,
		ProviderName:    "openai",
		AdaptiveEnabled: true,
	})
	client := &http.Client{Transport: tr}

	recorder := llmbudget.NewAttemptRecorder()
	ctx := llmbudget.WithAttemptRecorder(context.Background(), recorder)

	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.openai.com/v1/chat/completions",
		strings.NewReader(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		fmt.Printf("  transport error: %v\n", err)
	} else {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		fmt.Printf("  status=%d\n", resp.StatusCode)
	}
	if d, ok := recorder.Duration(); ok {
		fmt.Printf("  recorder captured attempt duration: %s\n", d.Round(time.Millisecond))
	}
	fmt.Printf("  IsOwnBudgetExpiry(normal error)=%v\n", llmbudget.IsOwnBudgetExpiry(context.Canceled))
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
