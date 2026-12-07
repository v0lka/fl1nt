package builtins

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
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

func TestWebFetchTool_PinnedCONNECT(t *testing.T) {
	const host = "example.com"
	const ip = "93.184.216.34"
	const body = "served through the pinned tunnel"
	certFixture := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(certFixture.Close)
	for _, scheme := range []string{"http", "https"} {
		for _, proxyScheme := range []string{"http", "https"} {
			t.Run(scheme+"_via_"+proxyScheme, func(t *testing.T) {
				var connects atomic.Int32
				var reject atomic.Bool
				veto := errors.New("test CONNECT veto")
				proxyServer := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					connects.Add(1)
					port := "80"
					if scheme == "https" {
						port = "443"
					}
					if want := net.JoinHostPort(ip, port); r.Method != http.MethodConnect || r.Host != want {
						t.Errorf("proxy request = %s %s; want CONNECT %s", r.Method, r.Host, want)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if got := r.Header.Get("Proxy-Authorization"); got != "Basic Zm9vOmJhcg==" {
						t.Error("missing CONNECT proxy authentication")
						w.WriteHeader(http.StatusProxyAuthRequired)
						return
					}
					if got := r.Header.Get("X-Test-Proxy"); got != proxyScheme {
						t.Errorf("CONNECT header = %q; want %q", got, proxyScheme)
					}
					conn, _, err := http.NewResponseController(w).Hijack()
					if err != nil {
						t.Errorf("hijack CONNECT: %v", err)
						return
					}
					defer func() { _ = conn.Close() }()
					_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
					if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
						t.Errorf("write CONNECT response: %v", err)
						return
					}
					if reject.Load() {
						return
					}
					stream := conn
					if scheme == "https" {
						tlsConn := tls.Server(conn, certFixture.TLS)
						if err := tlsConn.HandshakeContext(r.Context()); err != nil {
							t.Errorf("origin TLS handshake: %v", err)
							return
						}
						if got := tlsConn.ConnectionState().ServerName; got != host {
							t.Errorf("origin SNI = %q; want %q", got, host)
						}
						stream = tlsConn
					}
					origin, err := http.ReadRequest(bufio.NewReader(stream))
					if err != nil {
						t.Errorf("read origin request: %v", err)
						return
					}
					defer func() { _ = origin.Body.Close() }()
					if origin.Host != host || origin.RequestURI != "/resource" || origin.Header.Get("Proxy-Authorization") != "" {
						t.Errorf("origin request has wrong authority or target, or carries proxy credentials: %s %s", origin.Host, origin.RequestURI)
					}
					if _, err := fmt.Fprintf(stream, "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: %d\r\n\r\n%s", len(body), body); err != nil {
						t.Errorf("write origin response: %v", err)
					}
				}))
				if proxyScheme == "https" {
					proxyServer.StartTLS()
				} else {
					proxyServer.Start()
				}
				t.Cleanup(proxyServer.Close)
				client, err := proxy.BuildClient(proxy.Config{
					Enabled: true, URL: proxyScheme + "://foo:bar@" + proxyServer.Listener.Addr().String(),
				}, 3*time.Second, nil)
				if err != nil {
					t.Fatal(err)
				}
				roots := x509.NewCertPool()
				roots.AddCert(certFixture.Certificate())
				transport, ok := client.Transport.(*http.Transport)
				if !ok {
					t.Fatalf("transport = %T", client.Transport)
				}
				transport.TLSClientConfig = &tls.Config{
					RootCAs: roots, MinVersion: tls.VersionTLS12, ServerName: "wrong.example.invalid",
				}
				transport.ProxyConnectHeader = http.Header{"X-Test-Proxy": {"http"}}
				if proxyScheme == "https" {
					transport.GetProxyConnectHeader = func(_ context.Context, endpoint *url.URL, target string) (http.Header, error) {
						if endpoint.Scheme != proxyScheme || !strings.HasPrefix(target, ip+":") {
							return nil, errors.New("unexpected CONNECT route")
						}
						return http.Header{"X-Test-Proxy": {"https"}}, nil
					}
				}
				transport.OnProxyConnectResponse = func(_ context.Context, _ *url.URL, req *http.Request, resp *http.Response) error {
					if req.Method != http.MethodConnect || !strings.HasPrefix(req.Host, ip+":") || resp.StatusCode != http.StatusOK {
						return errors.New("unexpected CONNECT response")
					}
					if reject.Load() {
						return veto
					}
					return nil
				}
				tool := NewWebFetchToolWithClient(WebFetchLimits{Retries: 1}, client)
				t.Cleanup(tool.client.CloseIdleConnections)
				guard, ok := tool.client.Transport.(*webFetchProxyTransport)
				if !ok {
					t.Fatalf("guard = %T", tool.client.Transport)
				}
				guard.lookupIP = func(_ context.Context, name string) ([]net.IPAddr, error) {
					if name != host {
						return nil, fmt.Errorf("unexpected lookup of %q", name)
					}
					return []net.IPAddr{{IP: net.ParseIP(ip)}}, nil
				}
				got, _, err := tool.fetchPage(t.Context(), scheme+"://"+host+"/resource")
				if err != nil || string(got) != body || connects.Load() != 1 {
					t.Fatalf("fetch = %q, %v; CONNECT requests = %d", got, err, connects.Load())
				}
				guard.lookupIP = func(context.Context, string) ([]net.IPAddr, error) {
					return []net.IPAddr{{IP: net.ParseIP(ip)}, {IP: net.IPv4(127, 0, 0, 1)}}, nil
				}
				_, _, err = tool.fetchPage(t.Context(), scheme+"://"+host+"/resource")
				if !errors.Is(err, errFetchPrivateDestination) || connects.Load() != 1 {
					t.Fatalf("mixed DNS fetch error = %v; CONNECT requests = %d", err, connects.Load())
				}
				reject.Store(true)
				guard.lookupIP = func(context.Context, string) ([]net.IPAddr, error) {
					return []net.IPAddr{{IP: net.ParseIP(ip)}, {IP: net.ParseIP("1.1.1.1")}}, nil
				}
				_, _, err = tool.fetchPage(t.Context(), scheme+"://"+host+"/resource")
				if !errors.Is(err, veto) || connects.Load() != 2 {
					t.Fatalf("vetoed fetch error = %v; total CONNECT requests = %d, want 2", err, connects.Load())
				}
			})
		}
	}
}

func TestWebFetchTool_PinnedTunnelCancellation(t *testing.T) {
	for _, tc := range []struct {
		stage, host string
	}{
		{stage: "CONNECT", host: "example.com"},
		{stage: "CONNECT", host: "93.184.216.34"},
		{stage: "origin TLS", host: "example.com"},
	} {
		stage := tc.stage
		t.Run(stage+"/"+tc.host, func(t *testing.T) {
			started := make(chan struct{})
			peerDone := make(chan error, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				conn, rw, err := http.NewResponseController(w).Hijack()
				if err != nil {
					peerDone <- err
					return
				}
				defer func() { _ = conn.Close() }()
				if err := conn.SetDeadline(time.Now().Add(4 * time.Second)); err != nil {
					peerDone <- err
					return
				}
				if stage == "origin TLS" {
					if _, err := io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n"); err != nil {
						peerDone <- err
						return
					}
					if _, err := rw.ReadByte(); err != nil { // first byte of ClientHello
						peerDone <- err
						return
					}
				}
				close(started)
				_, err = io.Copy(io.Discard, rw)
				peerDone <- err
			}))
			defer server.Close()
			client, err := proxy.BuildClient(proxy.Config{Enabled: true, URL: server.URL}, 8*time.Second, nil)
			if err != nil {
				t.Fatal(err)
			}
			tool := NewWebFetchToolWithClient(WebFetchLimits{Retries: 1}, client)
			defer tool.client.CloseIdleConnections()
			guard, ok := tool.client.Transport.(*webFetchProxyTransport)
			if !ok {
				t.Fatalf("guard = %T", tool.client.Transport)
			}
			guard.lookupIP = func(context.Context, string) ([]net.IPAddr, error) {
				return []net.IPAddr{{IP: net.IPv4(93, 184, 216, 34)}}, nil
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			result := make(chan error, 1)
			go func() {
				_, _, err := tool.fetchPage(ctx, "https://"+tc.host+"/")
				result <- err
			}()
			select {
			case <-started:
			case err := <-peerDone:
				t.Fatalf("proxy ended before %s: %v", stage, err)
			case err := <-result:
				t.Fatalf("fetch ended before %s: %v", stage, err)
			case <-time.After(3 * time.Second):
				t.Fatalf("proxy did not reach %s", stage)
			}
			cancel()
			select {
			case err := <-peerDone:
				if err != nil {
					t.Fatalf("proxy did not observe a clean close: %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("proxy socket still open after cancellation during %s", stage)
			}
			select {
			case err := <-result:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("fetch error = %v; want context.Canceled", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("fetch did not return after cancellation")
			}
		})
	}
}

func TestFetchCONNECTRejectionBody(t *testing.T) {
	const diagnostic = "proxy authentication required"
	const status = "HTTP/1.1 407 Proxy Authentication Required\r\n"
	for _, tc := range []struct {
		name, response string
		wantLimit      bool
	}{
		{name: "complete", response: status + fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(diagnostic), diagnostic)},
		{name: "close delimited over limit", response: status + "Connection: close\r\n\r\n" + strings.Repeat("d", maxConnectResponseBytes), wantLimit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, server := net.Pipe()
			t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				defer func() { _ = server.Close() }()
				if _, err := http.ReadRequest(bufio.NewReader(server)); err != nil {
					done <- err
					return
				}
				_, err := io.WriteString(server, tc.response)
				done <- err
			}()
			var got string
			base := &http.Transport{
				OnProxyConnectResponse: func(_ context.Context, _ *url.URL, _ *http.Request, resp *http.Response) error {
					data, err := io.ReadAll(resp.Body)
					got = string(data)
					return err
				},
			}
			conn, err := establishFetchCONNECT(ctx, client, "93.184.216.34:80", &url.URL{}, base)
			_ = client.Close()
			fixtureErr := <-done
			if conn != nil {
				t.Fatal("rejected CONNECT returned a connection")
			}
			if tc.wantLimit {
				if !errors.Is(err, errFetchProxyConnectHook) || !errors.Is(err, errFetchCONNECTResponseLimit) {
					t.Errorf("CONNECT error = %v; want hook and limit errors", err)
				}
				if want := maxConnectResponseBytes - len(status+"Connection: close\r\n\r\n"); len(got) != want {
					t.Errorf("hook read %d bytes; want %d", len(got), want)
				}
				return
			}
			if fixtureErr != nil {
				t.Errorf("CONNECT fixture: %v", fixtureErr)
			}
			if err == nil || !strings.Contains(err.Error(), "status 407") || got != diagnostic {
				t.Fatalf("CONNECT error = %v, hook body = %q; want status 407 and body %q", err, got, diagnostic)
			}
		})
	}
}

func TestFetchCONNECTResponseBound(t *testing.T) {
	payload := "hello" + strings.Repeat("tunnel data\n", maxConnectResponseBytes/len("tunnel data\n")+1)
	for _, tc := range []struct {
		name, response string
		wantErr        bool
	}{
		{name: "buffered payload and live stream", response: "HTTP/1.1 200 OK\r\n\r\n" + payload},
		{name: "oversized headers", response: "HTTP/1.1 200 OK\r\nX-Test: " + strings.Repeat("a", maxConnectResponseBytes) + "\r\n\r\n", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, server := net.Pipe()
			t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			done := make(chan struct{})
			release := make(chan struct{})
			go func() {
				defer close(done)
				defer func() { _ = server.Close() }()
				if _, err := http.ReadRequest(bufio.NewReader(server)); err == nil {
					_, _ = io.WriteString(server, tc.response)
					<-release
				}
			}()
			base := &http.Transport{
				OnProxyConnectResponse: func(_ context.Context, _ *url.URL, _ *http.Request, resp *http.Response) error {
					if resp.Body != http.NoBody {
						return errors.New("successful CONNECT exposed tunnel data as a response body")
					}
					return nil
				},
			}
			conn, err := establishFetchCONNECT(ctx, client, "93.184.216.34:80", &url.URL{}, base)
			if (err != nil) != tc.wantErr {
				t.Errorf("CONNECT error = %v, want error %t", err, tc.wantErr)
			}
			if err == nil {
				data := make([]byte, len(payload))
				if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
					t.Errorf("set tunnel read deadline: %v", err)
				} else if n, err := io.ReadFull(conn, data); err != nil || string(data) != payload {
					t.Errorf("read %d tunnel bytes, error = %v; want %d unchanged bytes", n, err, len(payload))
				}
			}
			_ = client.Close()
			close(release)
			<-done
		})
	}
}
