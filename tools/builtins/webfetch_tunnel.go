package builtins

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"time"

	"golang.org/x/net/proxy"
)

const (
	// proxyTunnelTimeout is the separate ceiling on HTTP(S) CONNECT and
	// SOCKS5 tunnel setup, applied on top of the request deadline.
	proxyTunnelTimeout = 10 * time.Second
	// maxConnectResponseBytes caps the bytes read while parsing a proxy's
	// CONNECT response, including any rejection body read by the configured
	// response hook.
	maxConnectResponseBytes = 32 << 10
)

// fetchTunnelKey is the context key carrying the request-scoped tunnel dial
// closure consumed by the tunnel transport's DialContext.
type fetchTunnelKey struct{}

// fetchTunnel describes one pinned route: the configured proxy endpoint, the
// vetted origin IP literals, and the origin port. The proxy only ever sees
// literal addresses from ips, never the origin hostname.
type fetchTunnel struct {
	endpoint url.URL
	port     string
	ips      []netip.Addr
}

// newFetchTunnelTransport uses the original URL for HTTP and TLS, but only
// hands verified IP literals to the proxy. Its dials are request-scoped, so
// the transport must not pool or multiplex these connections.
func newFetchTunnelTransport(base *http.Transport) *http.Transport {
	t := base.Clone()
	t.Proxy = nil
	t.DisableKeepAlives = true
	t.TLSNextProto = nil
	t.Protocols = new(http.Protocols)
	t.Protocols.SetHTTP1(true)
	t.TLSClientConfig = cloneFetchTLSConfig(base.TLSClientConfig)
	t.TLSClientConfig.NextProtos = nil
	t.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		dial, ok := ctx.Value(fetchTunnelKey{}).(func() (net.Conn, error))
		if !ok || network != "tcp" {
			return nil, errors.New("missing or invalid web fetch tunnel route")
		}
		return dial()
	}
	return t
}

// cloneFetchTLSConfig copies cfg — or a config with the TLS 1.2 floor when
// cfg is nil — so a route can adjust ServerName and NextProtos without
// touching the shared trust settings.
func cloneFetchTLSConfig(cfg *tls.Config) *tls.Config {
	if cfg == nil {
		return &tls.Config{MinVersion: tls.VersionTLS12}
	}
	return cfg.Clone()
}

// errFetchProxyConnectHook marks a tunnel refused by the transport's
// configured OnProxyConnectResponse hook. It is deterministic and never
// retried.
var errFetchProxyConnectHook = errors.New("proxy CONNECT hook rejected the tunnel")

// dial establishes the pinned tunnel for the route, trying each vetted
// address in turn under the tunnel deadline. The returned connection is
// bound to requestCtx: after setup, cancellation sets its deadline so a
// stalled origin TLS negotiation cannot outlive the request.
func (t fetchTunnel) dial(requestCtx context.Context, base *http.Transport) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(requestCtx, proxyTunnelTimeout)
	defer cancel()
	var lastErr error
	for _, ip := range t.ips {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		conn, err := t.connect(ctx, net.JoinHostPort(ip.String(), t.port), base)
		if err == nil {
			// Origin TLS negotiation also runs in net/http's detached dial
			// context. Interrupt I/O if the request ends before it completes.
			stop := context.AfterFunc(requestCtx, func() { _ = conn.SetDeadline(time.Now()) })
			return &requestBoundTunnelConn{Conn: conn, stop: stop}, nil
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if errors.Is(err, errFetchProxyConnectHook) {
			return nil, err
		}
		lastErr = err
	}
	return nil, fmt.Errorf("web fetch proxy tunnel failed: %w", lastErr)
}

// connect opens one tunnel through the configured proxy to a single vetted
// origin address: a literal-address SOCKS5 connect for a socks5 proxy, or an
// HTTP(S) CONNECT otherwise, with TLS to an https proxy dialed under the
// proxy's own host name.
func (t fetchTunnel) connect(ctx context.Context, target string, base *http.Transport) (net.Conn, error) {
	host := t.endpoint.Hostname()
	port := t.endpoint.Port()
	switch t.endpoint.Scheme {
	case "socks5":
		if port == "" {
			port = "1080"
		}
		var auth *proxy.Auth
		if user := t.endpoint.User; user != nil {
			password, _ := user.Password()
			auth = &proxy.Auth{User: user.Username(), Password: password}
		}
		dialer, err := proxy.SOCKS5("tcp", net.JoinHostPort(host, port), auth, &loopbackProxyDialer)
		if err != nil {
			return nil, err
		}
		if d, ok := dialer.(proxy.ContextDialer); ok {
			return d.DialContext(ctx, "tcp", target)
		}
		return nil, errors.New("SOCKS5 proxy dialer does not support cancellation")
	case "http":
		if port == "" {
			port = "80"
		}
	case "https":
		if port == "" {
			port = "443"
		}
	default:
		return nil, errors.New("unsupported web fetch tunnel proxy scheme")
	}
	addr := net.JoinHostPort(host, port)
	dial := loopbackProxyDialer.DialContext
	if t.endpoint.Scheme == "https" {
		cfg := cloneFetchTLSConfig(base.TLSClientConfig)
		cfg.ServerName = host
		cfg.NextProtos = []string{"http/1.1"}
		d := tls.Dialer{NetDialer: &loopbackProxyDialer, Config: cfg}
		dial = d.DialContext
	}
	conn, err := dial(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	tunnel, err := establishFetchCONNECT(ctx, conn, target, &t.endpoint, base)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return tunnel, nil
}

// establishFetchCONNECT writes a CONNECT request for target to an open proxy
// connection, reads the bounded response, runs the configured response hook,
// and returns the established tunnel. Any bytes the response reader buffered
// past the headers belong to the tunnel and are replayed by the returned
// connection. ctx must carry a deadline (fetchTunnel.dial installs the
// tunnel ceiling); the deadline is cleared on success.
func establishFetchCONNECT(ctx context.Context, conn net.Conn, target string, endpoint *url.URL, base *http.Transport) (net.Conn, error) {
	deadline, _ := ctx.Deadline() // fetchTunnel.dial always installs a deadline
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	headers := base.ProxyConnectHeader
	if get := base.GetProxyConnectHeader; get != nil {
		var err error
		headers, err = get(ctx, endpoint, target)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", errFetchProxyConnectHook, err)
		}
	}
	req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: target}, Host: target, Header: headers.Clone()}
	if req.Header == nil {
		req.Header = make(http.Header)
	}
	if user := endpoint.User; user != nil {
		password, _ := user.Password()
		auth := base64.StdEncoding.EncodeToString([]byte(user.Username() + ":" + password))
		req.Header.Set("Proxy-Authorization", "Basic "+auth)
	}
	if err := req.Write(conn); err != nil {
		return nil, fmt.Errorf("write proxy CONNECT: %w", err)
	}
	limit := &fetchCONNECTResponseReader{LimitedReader: io.LimitedReader{R: conn, N: maxConnectResponseBytes}}
	reader := bufio.NewReader(limit)
	resp, err := http.ReadResponse(reader, req) //nolint:bodyclose // Closing the parsed body would drain the tunnel; the caller owns the connection.
	if err != nil {
		return nil, errors.New("invalid or oversized proxy CONNECT response")
	}
	status := resp.StatusCode
	success := status >= 200 && status < 300
	if success {
		// Bytes after a successful CONNECT belong to the tunnel, not to
		// the response. The hook must not be able to consume them as a body.
		resp.Body = http.NoBody
		resp.ContentLength = 0
		resp.TransferEncoding = nil
	}
	// On failure the hook can read diagnostics within the same byte and
	// time bounds. The caller closes the connection without draining it.
	if onResponse := base.OnProxyConnectResponse; onResponse != nil {
		if err := onResponse(ctx, endpoint, req, resp); err != nil {
			return nil, fmt.Errorf("%w: %w", errFetchProxyConnectHook, err)
		}
	}
	if !success {
		return nil, fmt.Errorf("proxy CONNECT refused (status %d)", status)
	}
	// CONNECT's successful response transfers ownership of the stream, not
	// a response body. Preserve any tunnel bytes buffered with the headers.
	if !stop() {
		return nil, ctx.Err()
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return nil, err
	}
	return &fetchTunnelConn{Conn: conn, reader: io.MultiReader(io.LimitReader(reader, int64(reader.Buffered())), conn)}, nil
}

var errFetchCONNECTResponseLimit = errors.New("proxy CONNECT response exceeded the read limit")

// fetchCONNECTResponseReader distinguishes the byte limit from socket EOF,
// which otherwise looks like a complete close-delimited rejection body.
type fetchCONNECTResponseReader struct {
	io.LimitedReader
}

func (r *fetchCONNECTResponseReader) Read(p []byte) (int, error) {
	if r.N == 0 {
		return 0, errFetchCONNECTResponseLimit
	}
	return r.LimitedReader.Read(p)
}

// fetchTunnelConn is an established tunnel whose reads first replay the bytes
// the CONNECT response reader buffered ahead of the headers, then switch to
// the live stream.
type fetchTunnelConn struct {
	net.Conn
	reader io.Reader
}

// Read reads tunnel bytes from the buffered prefix first, then from the
// underlying connection.
func (c *fetchTunnelConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

// requestBoundTunnelConn detaches the cancellation callback on normal close.
type requestBoundTunnelConn struct {
	net.Conn
	stop func() bool
}

func (c *requestBoundTunnelConn) Close() error {
	c.stop()
	return c.Conn.Close()
}
