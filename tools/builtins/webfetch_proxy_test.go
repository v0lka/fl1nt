package builtins

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/v0lka/fl1nt/proxy"
)

func TestWebFetchTool_ConfiguredLoopbackProxy(t *testing.T) {
	const publicHost = "93.184.216.34"
	const publicURL = "http://" + publicHost
	const body = "served by the configured proxy"
	var requests, connections atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.ProtoMajor != 1 {
			t.Errorf("forwarding protocol = %s; want HTTP/1", r.Proto)
		}
		if !r.URL.IsAbs() || r.URL.Host != publicHost {
			t.Errorf("proxy request URL = %q, want absolute URL for %s", r.URL, publicHost)
			http.Error(w, "unexpected destination", http.StatusBadRequest)
			return
		}
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "http://10.0.0.1/", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, body)
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)

	const timeout = 3 * time.Second
	client, err := proxy.BuildClient(proxy.Config{
		Enabled: true, URL: server.URL, BypassList: []string{"127.0.0.1"},
	}, timeout, nil)
	if err != nil {
		t.Fatalf("BuildClient: %v", err)
	}
	limits := WebFetchLimits{Timeout: timeout}
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport = %T", client.Transport)
	}
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12, ServerName: "wrong.example.invalid"}
	transport.Protocols = new(http.Protocols)
	transport.Protocols.SetHTTP1(true)
	selectConfigured := transport.Proxy
	transport.Proxy = func(req *http.Request) (*url.URL, error) {
		selected, err := selectConfigured(req)
		if selected != nil && req.URL.Path == "/unconfigured" {
			copyOfEndpoint := *selected
			return &copyOfEndpoint, err
		}
		return selected, err
	}
	configured := NewWebFetchToolWithClient(limits, client)
	t.Cleanup(configured.client.CloseIdleConnections)
	parsedProxy, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("Parse test proxy URL: %v", err)
	}
	unconfigured := NewWebFetchToolWithClient(limits, &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(parsedProxy)},
	})

	for _, tc := range []struct {
		name     string
		tool     *WebFetchTool
		target   string
		want     string
		wantErr  bool
		wantHits int32
	}{
		{name: "public destination", tool: configured, target: publicURL + "/", want: body, wantHits: 1},
		{name: "public destination reuse", tool: configured, target: publicURL + "/again", want: body, wantHits: 1},
		{name: "same endpoint without configured selection", tool: configured, target: publicURL + "/unconfigured", want: "private/reserved address refused", wantErr: true},
		{name: "private destination", tool: configured, target: "http://10.0.0.1/", want: "private/reserved address refused", wantErr: true},
		{name: "link-local destination", tool: configured, target: "http://169.254.169.254/", want: "private/reserved address refused", wantErr: true},
		{name: "IPv6 loopback destination", tool: configured, target: "http://[::1]/", want: "private/reserved address refused", wantErr: true},
		{name: "private redirect", tool: configured, target: publicURL + "/redirect", want: "redirect to private/reserved address refused", wantErr: true, wantHits: 1},
		{name: "bypass cannot dial proxy as origin", tool: configured, target: server.URL + "/", want: "private/reserved address refused", wantErr: true},
		{name: "unconfigured proxy gets no exception", tool: unconfigured, target: publicURL + "/", want: "private/reserved address refused", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := requests.Load()
			input, err := json.Marshal(webFetchInput{URL: tc.target})
			if err != nil {
				t.Fatalf("marshal input: %v", err)
			}
			got, err := tc.tool.Execute(t.Context(), input)
			if err != nil || got.IsError != tc.wantErr || !strings.Contains(got.Content, tc.want) {
				t.Errorf("Execute(%q) = %q (IsError=%t, err=%v), want substring %q (IsError=%t)", tc.target, got.Content, got.IsError, err, tc.want, tc.wantErr)
			}
			if hits := requests.Load() - before; hits != tc.wantHits {
				t.Errorf("Execute(%q) made %d requests to the proxy, want %d", tc.target, hits, tc.wantHits)
			}
		})
	}
	if got := connections.Load(); got != 1 {
		t.Errorf("opened %d proxy connections for two successful requests, want one reusable connection", got)
	}
}

func TestWebFetchTool_ProxiedHostnameNormalization(t *testing.T) {
	const timeout = 3 * time.Second
	for _, tc := range []struct {
		name     string
		host     string   // origin hostname exactly as written in the URL
		wireHost string   // hostname the origin sees after net/http's punycode conversion
		lookup   string   // name the preflight resolver must be queried with
		answers  []string // preflight DNS answers; empty forbids any lookup
		wantErr  error    // nil expects the served body
	}{
		{
			name:     "underscore hostname resolved as written",
			host:     "foo_bar.internal.corp",
			wireHost: "foo_bar.internal.corp",
			lookup:   "foo_bar.internal.corp",
			answers:  []string{"93.184.216.34"},
		},
		{
			name:     "underscore hostname with a private answer is refused",
			host:     "foo_bar.internal.corp",
			wireHost: "foo_bar.internal.corp",
			lookup:   "foo_bar.internal.corp",
			answers:  []string{"10.0.0.1"},
			wantErr:  errFetchPrivateDestination,
		},
		{
			name:     "non-ASCII hostname is queried as its A-label",
			host:     "bücher.example",
			wireHost: "xn--bcher-kva.example",
			lookup:   "xn--bcher-kva.example",
			answers:  []string{"93.184.216.34"},
		},
		{
			name:     "underscore label beside a non-ASCII label converts leniently",
			host:     "foo_bar.bücher.example",
			wireHost: "foo_bar.xn--bcher-kva.example",
			lookup:   "foo_bar.xn--bcher-kva.example",
			answers:  []string{"93.184.216.34"},
		},
		{
			// The URL's host is invalid UTF-8 (unescaped from %FF), so the
			// lenient punycode conversion itself fails and the origin is
			// refused before any lookup or connection.
			name:    "hostname punycode cannot represent is refused",
			host:    "xn--%FF.example",
			wantErr: errFetchInvalidProxyDestination,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const body = "served through the pinned tunnel"
			const pinned = "93.184.216.34"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodConnect || r.Host != net.JoinHostPort(pinned, "80") {
					t.Errorf("proxy request = %s %s, want CONNECT %s", r.Method, r.Host, net.JoinHostPort(pinned, "80"))
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				conn, rw, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Errorf("hijack CONNECT: %v", err)
					return
				}
				defer func() { _ = conn.Close() }()
				if err := conn.SetDeadline(time.Now().Add(timeout)); err != nil {
					t.Errorf("set tunnel deadline: %v", err)
					return
				}
				if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
					t.Errorf("write CONNECT response: %v", err)
					return
				}
				origin, err := http.ReadRequest(rw.Reader)
				if err != nil {
					t.Errorf("read origin request: %v", err)
					return
				}
				defer func() { _ = origin.Body.Close() }()
				if origin.Method != http.MethodGet || origin.Host != tc.wireHost || origin.RequestURI != "/" {
					t.Errorf("origin request = %s %s %s, want GET %s /", origin.Method, origin.Host, origin.RequestURI, tc.wireHost)
					return
				}
				if _, err := fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: %d\r\n\r\n%s", len(body), body); err != nil {
					t.Errorf("write origin response: %v", err)
				}
			}))
			t.Cleanup(server.Close)

			client, err := proxy.BuildClient(proxy.Config{Enabled: true, URL: server.URL}, timeout, nil)
			if err != nil {
				t.Fatalf("BuildClient: %v", err)
			}
			tool := NewWebFetchToolWithClient(WebFetchLimits{}, client)
			t.Cleanup(tool.client.CloseIdleConnections)
			guard, ok := tool.client.Transport.(*webFetchProxyTransport)
			if !ok {
				t.Fatalf("guard = %T", tool.client.Transport)
			}
			guard.lookupIP = func(_ context.Context, name string) ([]net.IPAddr, error) {
				if len(tc.answers) == 0 || name != tc.lookup {
					return nil, fmt.Errorf("unexpected lookup of %q", name)
				}
				addrs := make([]net.IPAddr, 0, len(tc.answers))
				for _, answer := range tc.answers {
					addrs = append(addrs, net.IPAddr{IP: net.ParseIP(answer)})
				}
				return addrs, nil
			}
			got, _, err := tool.fetchPage(context.WithoutCancel(t.Context()), "http://"+tc.host+"/")
			switch {
			case tc.wantErr != nil:
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("fetch error = %v; want %v", err, tc.wantErr)
				}
			case err != nil:
				t.Fatalf("fetch error = %v; want success", err)
			case string(got) != body:
				t.Fatalf("fetch = %q; want %q", got, body)
			}
		})
	}
}

func TestWebFetchTool_SameHostRedirectRefreshesCONNECTPin(t *testing.T) {
	t.Run("changed public pin", func(t *testing.T) { checkWebFetchRedirectPin(t, false) })
	t.Run("mixed public and private answers", func(t *testing.T) { checkWebFetchRedirectPin(t, true) })
}

func checkWebFetchRedirectPin(t *testing.T, mixedAnswer bool) {
	t.Helper()
	const (
		host     = "origin.invalid"
		start    = "http://" + host + "/start"
		redirect = "http://" + host + "/final"
		body     = "served through the second pin"
		timeout  = 3 * time.Second
	)
	ips := [...]string{"93.184.216.34", "1.1.1.1"}
	paths := [...]string{"/start", "/final"}
	var lookups, connects atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hop := int(connects.Add(1)) - 1
		if hop >= len(ips) {
			t.Errorf("unexpected proxy request: %s %s", r.Method, r.Host)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if want := net.JoinHostPort(ips[hop], "80"); r.Method != http.MethodConnect || r.Host != want {
			t.Errorf("proxy request %d = %s %s, want CONNECT %s", hop+1, r.Method, r.Host, want)
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		// Serve the origin on this socket; the fixture never forwards traffic.
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("hijack CONNECT: %v", err)
			return
		}
		defer func() { _ = conn.Close() }()
		if err := conn.SetDeadline(time.Now().Add(timeout)); err != nil {
			t.Errorf("set tunnel deadline: %v", err)
			return
		}
		if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			t.Errorf("write CONNECT response: %v", err)
			return
		}
		origin, err := http.ReadRequest(rw.Reader)
		if err != nil {
			t.Errorf("read origin request: %v", err)
			return
		}
		defer func() { _ = origin.Body.Close() }()
		if origin.Method != http.MethodGet || origin.Host != host || origin.RequestURI != paths[hop] {
			t.Errorf("origin request %d = %s %s %s, want GET %s %s", hop+1, origin.Method, origin.Host, origin.RequestURI, host, paths[hop])
			return
		}
		if hop == 0 {
			if _, err := io.WriteString(conn, "HTTP/1.1 302 Found\r\nLocation: "+redirect+"\r\nContent-Length: 0\r\n\r\n"); err != nil {
				t.Errorf("write redirect: %v", err)
				return
			}
			// Keep the first tunnel open so closing it cannot force a fresh CONNECT.
			if _, err := rw.ReadByte(); err == nil {
				t.Error("redirect reused the first CONNECT tunnel")
			}
			return
		}
		if _, err := fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: %d\r\n\r\n%s", len(body), body); err != nil {
			t.Errorf("write origin response: %v", err)
		}
	}))
	t.Cleanup(server.Close)

	client, err := proxy.BuildClient(proxy.Config{Enabled: true, URL: server.URL}, timeout, nil)
	if err != nil {
		t.Fatalf("BuildClient: %v", err)
	}
	tool := NewWebFetchToolWithClient(WebFetchLimits{}, client)
	t.Cleanup(tool.client.CloseIdleConnections)
	guard, ok := tool.client.Transport.(*webFetchProxyTransport)
	if !ok {
		t.Fatalf("guard = %T", tool.client.Transport)
	}
	guard.lookupIP = func(_ context.Context, name string) ([]net.IPAddr, error) {
		hop := int(lookups.Add(1)) - 1
		if name != host || hop >= len(ips) {
			return nil, fmt.Errorf("unexpected lookup %d of %q", hop+1, name)
		}
		addrs := []net.IPAddr{{IP: net.ParseIP(ips[hop])}}
		if hop == 1 && mixedAnswer {
			addrs = append(addrs, net.IPAddr{IP: net.IPv4(127, 0, 0, 1)})
		}
		return addrs, nil
	}
	// Override only this tool's redirect callback to avoid its real resolver.
	// TestWebFetchTool_ConfiguredLoopbackProxy covers production redirect refusal.
	tool.client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) != 1 || via[0].URL.String() != start || req.URL.String() != redirect {
			return fmt.Errorf("unexpected redirect to %s after %d requests", req.URL, len(via))
		}
		if deadline, ok := req.Context().Deadline(); !ok || time.Until(deadline) > timeout {
			return fmt.Errorf("redirect callback lacks the attempt deadline (deadline=%v, set=%t)", deadline, ok)
		}
		return nil
	}

	got, _, err := tool.fetchPage(context.WithoutCancel(t.Context()), start)
	if mixedAnswer {
		if !errors.Is(err, errFetchPrivateDestination) || connects.Load() != 1 || lookups.Load() != 2 {
			t.Fatalf("fetch error = %v; CONNECTs = %d, lookups = %d; want private-address refusal, one CONNECT and two lookups",
				err, connects.Load(), lookups.Load())
		}
		return
	}
	if err != nil || string(got) != body || connects.Load() != 2 || lookups.Load() != 2 {
		t.Fatalf("fetch = %q, %v; CONNECTs = %d, lookups = %d; want %q, nil, and two of each",
			got, err, connects.Load(), lookups.Load(), body)
	}
}
