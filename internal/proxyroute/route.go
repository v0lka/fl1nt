// Package proxyroute identifies routes selected by the SDK's configured proxy.
package proxyroute

import (
	"context"
	"net/http"
	"net/url"
	"sync/atomic"
)

// configuredKey is the context key carrying the per-selection mark that
// Configured stores and Select reads back. It is absent from every ordinary
// request context, so non-WebFetch callers of the SDK selector are no-ops.
type configuredKey struct{}

// selection records one configured-selector invocation: the endpoint it was
// handed plus the pointer it returned, so Select can require pointer
// identity (the selector returned its own result, not an equal copy) and
// value equality (it did not mutate the result in place).
type selection struct {
	endpoint url.URL
	result   *url.URL
}

// Configured records that the proxy selector chose the configured endpoint.
func Configured(req *http.Request, endpoint url.URL) *url.URL {
	if mark, ok := req.Context().Value(configuredKey{}).(*atomic.Pointer[selection]); ok {
		mark.Store(&selection{endpoint: endpoint, result: &endpoint})
	}
	return &endpoint
}

// Select runs the selector once and reports whether it returned the unmodified
// result of the configured selector, not merely an equal URL.
func Select(req *http.Request, selector func(*http.Request) (*url.URL, error)) (*url.URL, bool, error) {
	var mark atomic.Pointer[selection]
	selected, err := selector(req.WithContext(context.WithValue(req.Context(), configuredKey{}, &mark)))
	if err != nil || selected == nil {
		return selected, false, err
	}
	endpoint := *selected
	configured := mark.Load()
	return &endpoint, configured != nil && selected == configured.result && endpoint == configured.endpoint, nil
}
