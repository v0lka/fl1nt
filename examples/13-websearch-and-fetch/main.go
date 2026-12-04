// Command example13 demonstrates the web tools:
//
//   - fl1nt/tools/builtins/websearch: a web_search tool over a pluggable
//     SearchProvider — here a custom in-process provider and the built-in
//     SearXNG backend talking to a fake HTTP endpoint;
//   - fl1nt/tools/builtins: the web_fetch tool, converting an HTML page to
//     markdown and surfacing HTTP errors as tool errors.
//
// Fully offline: no real network, two httptest servers stand in for SearXNG and
// an arbitrary web page.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/v0lka/fl1nt/tools"
	"github.com/v0lka/fl1nt/tools/builtins"
	"github.com/v0lka/fl1nt/tools/builtins/websearch"
)

// staticProvider is a custom SearchProvider with canned results.
type staticProvider struct{ name string }

func (p staticProvider) Name() string { return p.name }
func (p staticProvider) Search(_ context.Context, query string, maxResults int) ([]websearch.SearchResult, error) {
	all := []websearch.SearchResult{
		{Title: "fl1nt overview", URL: "https://example.com/fl1nt", Snippet: "A library of LLM/agent primitives."},
		{Title: "Getting started", URL: "https://example.com/docs", Snippet: "Install and build your first loop."},
		{Title: "Tool system", URL: "https://example.com/tools", Snippet: "Registry, policy, judges."},
	}
	if maxResults > 0 && maxResults < len(all) {
		all = all[:maxResults]
	}
	for i := range all {
		all[i].Snippet += " (query: " + query + ")"
	}
	return all, nil
}

func main() {
	ctx := context.Background()

	fmt.Println("=== 1. web_search over a custom provider ===")
	custom := websearch.NewTool(staticProvider{name: "static"}, websearch.Limits{})
	res := execute(ctx, custom, json.RawMessage(`{"query":"fl1nt agent","max_results":2}`))
	fmt.Printf("  isError=%v\n%s\n", res.IsError, indent(res.Content, "    "))

	fmt.Println("\n=== 2. web_search over a SearXNG endpoint ===")
	searx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []any{
				map[string]any{"title": "SearXNG hit 1", "url": "https://example.org/a", "content": "first result"},
				map[string]any{"title": "SearXNG hit 2", "url": "https://example.org/b", "content": "second result"},
			},
		})
	}))
	defer searx.Close()

	provider := websearch.NewSearXNGProviderWithClient(searx.URL, 5*time.Second, searx.Client())
	searxTool := websearch.NewTool(provider, websearch.Limits{})
	res = execute(ctx, searxTool, json.RawMessage(`{"query":"primitives"}`))
	fmt.Printf("  isError=%v\n%s\n", res.IsError, indent(res.Content, "    "))

	fmt.Println("=== 3. web_fetch: SSRF guard refuses private addresses ===")
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!DOCTYPE html><html><head><title>Demo</title></head>
<body><h1>Hello, web_fetch</h1><p>A paragraph fetched over HTTP.</p>
<a href="https://example.com">a link</a></body></html>`))
	}))
	defer page.Close()

	// The default SSRF-safe dialer refuses 127.0.0.1 — a security property.
	guarded := builtins.NewWebFetchToolWithClient(builtins.DefaultWebFetchLimits(), page.Client())
	res = execute(ctx, guarded, mustJSON(map[string]string{"url": page.URL}))
	fmt.Printf("  default client: isError=%v content=%q\n", res.IsError, firstLine(res.Content))

	fmt.Println("\n=== 4. web_fetch converts HTML to markdown (test client) ===")
	// A non-*http.Transport RoundTripper is left as-is (no SSRF wrap); this is
	// the documented escape hatch for a local test harness only.
	local := &http.Client{Transport: rawTransport{base: page.Client().Transport}}
	fetch := builtins.NewWebFetchToolWithClient(builtins.DefaultWebFetchLimits(), local)
	res = execute(ctx, fetch, mustJSON(map[string]string{"url": page.URL}))
	fmt.Printf("  isError=%v content:\n%s\n", res.IsError, indent(trim(res.Content, 400), "    "))

	fmt.Println("\n=== 5. web_fetch surfaces HTTP errors ===")
	res = execute(ctx, fetch, mustJSON(map[string]string{"url": page.URL + "/missing"}))
	fmt.Printf("  isError=%v content=%q\n", res.IsError, firstLine(res.Content))
}

// rawTransport hides the underlying *http.Transport type so NewWebFetchTool-
// WithClient does not wrap it with the SSRF-safe dialer. Local demonstration
// only — never use this to reach untrusted hosts.
type rawTransport struct{ base http.RoundTripper }

func (r rawTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return r.base.RoundTrip(req)
}

func execute(ctx context.Context, t tools.Tool, input json.RawMessage) tools.ToolResult {
	res, err := t.Execute(ctx, input)
	if err != nil {
		log.Fatalf("%s: %v", t.Name(), err)
	}
	return res
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		log.Fatal(err)
	}
	return b
}

func trim(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func indent(s, pad string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i := range lines {
		lines[i] = pad + lines[i]
	}
	return strings.Join(lines, "\n")
}
