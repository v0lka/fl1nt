// Command example15 demonstrates the transport-security primitives:
//
//   - fl1nt/proxy: the bypass matcher, URL masking, proxy env export, and
//     client/transport construction;
//   - fl1nt/llmtls: SPKI pinning — fetching a server's fingerprint and building
//     a client that accepts exactly that certificate (and rejects any other).
//
// Fully offline: a local TLS server stands in for an LLM endpoint.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"time"

	"github.com/v0lka/fl1nt/llmtls"
	"github.com/v0lka/fl1nt/proxy"
)

func main() {
	proxySection()
	tlsSection()
}

func proxySection() {
	fmt.Println("=== 1. proxy bypass matcher ===")
	m := proxy.NewBypassMatcher([]string{"*.internal", "localhost", "127.0.0.1"})
	for _, h := range []string{"api.internal", "deep.sub.internal", "localhost", "example.com"} {
		fmt.Printf("  Matches(%q)=%v\n", h, m.Matches(h))
	}

	fmt.Println("\n=== 2. URL masking ===")
	fmt.Printf("  MaskURL = %s\n", proxy.MaskURL("http://alice:s3cret@proxy.lan:3128"))
	fmt.Printf("  MaskURL = %s\n", proxy.MaskURL("https://example.com/path"))

	fmt.Println("\n=== 3. proxy env export/clear ===")
	cfg := proxy.Config{
		Enabled:      true,
		URL:          "http://alice:s3cret@proxy.lan:3128",
		BypassList:   []string{"*.internal"},
		SetGlobalEnv: true,
	}
	proxy.SetEnvVars(cfg)
	fmt.Printf("  HTTPS_PROXY=%q\n  NO_PROXY=%q\n", os.Getenv("HTTPS_PROXY"), os.Getenv("NO_PROXY"))
	proxy.ClearEnvVars()
	fmt.Printf("  after clear: HTTPS_PROXY=%q\n", os.Getenv("HTTPS_PROXY"))

	fmt.Println("\n=== 4. client/transport construction ===")
	if c, err := proxy.BuildClient(cfg, 5*time.Second, nil); err != nil {
		fmt.Printf("  BuildClient error: %v\n", err)
	} else {
		fmt.Printf("  BuildClient ok (timeout=%s)\n", c.Timeout)
		c.CloseIdleConnections()
	}
	if tr, err := proxy.BuildTransport(cfg, nil); err != nil {
		fmt.Printf("  BuildTransport error: %v\n", err)
	} else {
		fmt.Println("  BuildTransport ok")
		tr.CloseIdleConnections()
	}
	fmt.Println()
}

func tlsSection() {
	fmt.Println("=== 5. llmtls: SPKI pinning ===")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "pinned endpoint reached at %s", r.URL.Path)
	}))
	defer srv.Close()

	pin := llmtls.SPKIFingerprint(srv.Certificate())
	fmt.Printf("  SPKIFingerprint(server cert)=%s\n", pin)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	fetched, err := llmtls.FetchFingerprint(ctx, srv.URL, nil)
	if err != nil {
		fmt.Printf("  FetchFingerprint error: %v\n", err)
	} else {
		fmt.Printf("  FetchFingerprint matches cert: %v\n", fetched == pin)
	}

	// A pinned client that trusts the test certificate chain AND the pin.
	good := llmtls.Client(srv.Client(), pin, nil)
	if body, err := httpGet(good, srv.URL+"/ok"); err != nil {
		fmt.Printf("  pinned fetch error: %v\n", err)
	} else {
		fmt.Printf("  pinned fetch ok: %q\n", body)
	}

	// A wrong pin is rejected with ErrPinMismatch.
	wrong := base64.StdEncoding.EncodeToString(make([]byte, sha256.Size))
	bad := llmtls.Client(srv.Client(), wrong, nil)
	_, err = httpGet(bad, srv.URL+"/nope")
	fmt.Printf("  wrong pin rejected with ErrPinMismatch: %v\n", errors.Is(err, llmtls.ErrPinMismatch))

	// RouterEntryClient/DirectDialClient pick the pin policy from proxy state.
	policy := llmtls.DialPolicy{ProxyActive: true, TargetBypassed: true}
	fmt.Printf("  DialPolicy{HostThroughProxy} proxy=%v bypassed=%v\n",
		llmtls.DialPolicy{ProxyActive: true}.HostThroughProxy(), policy.HostThroughProxy())
	fmt.Printf("  TargetHost(%q)=%q\n", srv.URL+"/v1/models", llmtls.TargetHost(srv.URL+"/v1/models"))
	fmt.Printf("  RouterEntryClient non-nil=%v  DirectDialClient non-nil=%v\n",
		llmtls.RouterEntryClient(policy, srv.Client(), pin, nil) != nil,
		llmtls.DirectDialClient(srv.Client(), policy, pin, nil) != nil)

	// An empty pin means "system verification", never accept-any.
	plain := llmtls.Client(srv.Client(), "", nil)
	_, err = httpGet(plain, srv.URL+"/ok")
	fmt.Printf("  empty pin = system verification (test client trusts it): err=%v\n", err)
}

func httpGet(c *http.Client, url string) (string, error) {
	resp, err := c.Get(url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b), nil
}
