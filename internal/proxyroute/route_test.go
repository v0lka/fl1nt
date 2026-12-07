package proxyroute

import (
	"errors"
	"net/http"
	"net/url"
	"testing"
)

// testRequest builds a GET request for Select, standing in for the
// webFetchProxyTransport's per-request call.
func testRequest(t *testing.T) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://example.invalid/", http.NoBody)
	if err != nil {
		t.Fatalf("NewRequestWithContext: %v", err)
	}
	return req
}

// configuredEndpoint is the proxy endpoint the configured selector hands out.
func configuredEndpoint() url.URL {
	return url.URL{Scheme: "http", Host: "127.0.0.1:8080"}
}

// TestSelect pins the provenance contract: only the unmodified result of the
// configured selector qualifies, while an equal copy, an in-place mutation,
// a caller-defined selection, a bypass, and a selector error do not.
func TestSelect(t *testing.T) {
	sentinel := errors.New("selector failed")
	for _, tc := range []struct {
		name           string
		selector       func(*http.Request) (*url.URL, error)
		want           *url.URL
		wantConfigured bool
		wantErr        error
	}{
		{
			name: "configured selection qualifies",
			selector: func(req *http.Request) (*url.URL, error) {
				return Configured(req, configuredEndpoint()), nil
			},
			want:           &url.URL{Scheme: "http", Host: "127.0.0.1:8080"},
			wantConfigured: true,
		},
		{
			name: "equal copy of the configured endpoint does not qualify",
			selector: func(req *http.Request) (*url.URL, error) {
				selected := Configured(req, configuredEndpoint())
				equalCopy := *selected
				return &equalCopy, nil
			},
			want: &url.URL{Scheme: "http", Host: "127.0.0.1:8080"},
		},
		{
			name: "in-place mutation of the configured result does not qualify",
			selector: func(req *http.Request) (*url.URL, error) {
				selected := Configured(req, configuredEndpoint())
				selected.Host = "10.0.0.1:8080"
				return selected, nil
			},
			want: &url.URL{Scheme: "http", Host: "10.0.0.1:8080"},
		},
		{
			name: "caller-defined selection does not qualify",
			selector: func(*http.Request) (*url.URL, error) {
				return &url.URL{Scheme: "http", Host: "127.0.0.1:8080"}, nil
			},
			want: &url.URL{Scheme: "http", Host: "127.0.0.1:8080"},
		},
		{
			name:     "bypass returns no selection",
			selector: func(*http.Request) (*url.URL, error) { return nil, nil },
		},
		{
			name:     "selector error propagates unconfigured",
			selector: func(*http.Request) (*url.URL, error) { return nil, sentinel },
			wantErr:  sentinel,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			selected, configured, err := Select(testRequest(t), tc.selector)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Select error = %v; want %v", err, tc.wantErr)
			}
			if configured != tc.wantConfigured {
				t.Errorf("Select configured = %t; want %t", configured, tc.wantConfigured)
			}
			if tc.want == nil {
				if selected != nil {
					t.Errorf("Select returned %v; want nil", *selected)
				}
				return
			}
			if selected == nil {
				t.Fatalf("Select returned nil; want %v", *tc.want)
			}
			if *selected != *tc.want {
				t.Errorf("Select URL = %v; want %v", *selected, *tc.want)
			}
		})
	}
}

// TestSelectReturnsStableCopy pins that Select hands back its own copy of
// the selection, so a later in-place mutation of the selector's result
// cannot retroactively change the route the caller dispatches on.
func TestSelectReturnsStableCopy(t *testing.T) {
	var selectorResult *url.URL
	selected, configured, err := Select(testRequest(t), func(req *http.Request) (*url.URL, error) {
		selectorResult = Configured(req, configuredEndpoint())
		return selectorResult, nil
	})
	if err != nil {
		t.Fatalf("Select error = %v; want nil", err)
	}
	if !configured {
		t.Fatal("Select configured = false; want true")
	}
	if selected == selectorResult {
		t.Fatal("Select returned the selector's pointer; want its own copy")
	}
	selectorResult.Host = "mutated.invalid:9"
	if selected.Host != "127.0.0.1:8080" {
		t.Errorf("Select URL host = %q after mutating the selector's result; want %q", selected.Host, "127.0.0.1:8080")
	}
}

// TestConfiguredWithoutMark exercises the ordinary-request path: a selector
// built around Configured runs for every non-Select caller (the shared
// proxy transport serving LLM traffic), where the request context carries
// no mark. Configured must be a no-op passthrough that returns the endpoint
// without storing anything or sharing state between calls.
func TestConfiguredWithoutMark(t *testing.T) {
	req := testRequest(t)
	endpoint := configuredEndpoint()
	got := Configured(req, endpoint)
	if got == nil {
		t.Fatal("Configured = nil; want the configured endpoint")
	}
	if *got != endpoint {
		t.Errorf("Configured URL = %v; want %v", *got, endpoint)
	}
	if mark := req.Context().Value(configuredKey{}); mark != nil {
		t.Errorf("Configured stored %v on an unmarked request; want no mark", mark)
	}
	again := Configured(req, endpoint)
	if got == again {
		t.Error("Configured returned the same pointer twice; want independent results per call")
	}
}
