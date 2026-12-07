package builtins

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/v0lka/fl1nt/internal/proxyroute"
	"golang.org/x/net/idna"
)

// fetchProxyKey is the context key under which webFetchProxyTransport passes
// its routing decision to the standard and loopback transports: their Proxy
// hooks replay that decision from the context instead of re-selecting, so
// the original selector runs exactly once per request.
type fetchProxyKey struct{}

// webFetchProxyTransport routes each proxied request through exactly one
// pool. The standard pool (direct dials, conventional non-loopback proxies)
// keeps the shared SSRF dial guard; the loopback pool dials the
// SDK-configured loopback proxy for plain-HTTP forwarding to vetted IP
// literals; the tunnel pool carries pinned CONNECT/SOCKS5 tunnels for every
// other loopback-routed request. selectProxy is the original selector
// captured before guardWebFetchProxy replaced it; lookupIP resolves origin
// hostnames for the local preflight and pins (overridable in tests).
type webFetchProxyTransport struct {
	standard    *http.Transport
	loopback    *http.Transport
	tunnel      *http.Transport
	selectProxy func(*http.Request) (*url.URL, error)
	lookupIP    func(context.Context, string) ([]net.IPAddr, error)
}

// guardWebFetchProxy isolates loopback connections in a separate pool. The
// standard transport cannot reuse them, even if its selector returns the same URL.
func guardWebFetchProxy(t *http.Transport) http.RoundTripper {
	if t.Proxy == nil {
		return t
	}
	selectProxy := t.Proxy
	t.Proxy = func(req *http.Request) (*url.URL, error) {
		selected, _ := req.Context().Value(fetchProxyKey{}).(*url.URL)
		return selected, nil
	}
	loopback := t.Clone()
	loopback.DialContext = loopbackProxyDialer.DialContext
	// Use the checked TCP dialer for TLS to the proxy as well, while retaining
	// the configured trust settings. The TLS identity comes from the proxy or
	// origin address, not an injected override shared by both hops.
	loopback.TLSClientConfig = cloneFetchTLSConfig(loopback.TLSClientConfig)
	loopback.TLSClientConfig.ServerName = ""
	loopback.DialTLSContext = nil
	loopback.DialTLS = nil //nolint:staticcheck // the legacy hook can also bypass DialContext
	// Preserve explicit protocol selection, including the legacy HTTP/2
	// opt-out, without invoking custom TLSNextProto hooks on this route.
	if loopback.Protocols == nil && loopback.TLSNextProto != nil {
		loopback.Protocols = new(http.Protocols)
		loopback.Protocols.SetHTTP1(true)
		loopback.Protocols.SetHTTP2(loopback.TLSNextProto["h2"] != nil)
	}
	loopback.TLSNextProto = nil
	if loopback.TLSHandshakeTimeout <= 0 {
		loopback.TLSHandshakeTimeout = proxyTunnelTimeout
	}
	return &webFetchProxyTransport{
		standard: t, loopback: loopback, tunnel: newFetchTunnelTransport(loopback),
		selectProxy: selectProxy, lookupIP: net.DefaultResolver.LookupIPAddr,
	}
}

// RoundTrip selects the proxy route once per request (including every
// redirect hop), checks the origin independently of the hop, and dispatches
// to the standard, loopback, or pinned-tunnel pool. The selected proxy is
// threaded to the inner transports through the request context.
func (t *webFetchProxyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	selected, configured, err := proxyroute.Select(req, t.selectProxy)
	if err != nil {
		return nil, err
	}
	transport := t.standard
	if selected != nil {
		pins, port, err := t.checkDestination(req)
		if err != nil {
			return nil, err
		}
		if configured && isLoopbackProxy(selected) {
			// Only forwarding plain HTTP to a vetted literal needs no tunnel.
			forward := len(pins) == 0 && req.URL.Scheme == "http" && (selected.Scheme == "http" || selected.Scheme == "https")
			if !forward {
				if len(pins) == 0 {
					ip, err := netip.ParseAddr(req.URL.Hostname())
					if err != nil {
						return nil, errFetchInvalidProxyDestination
					}
					pins = []netip.Addr{ip.Unmap()}
				}
				route := fetchTunnel{endpoint: *selected, ips: pins, port: port}
				// net/http detaches its dial context from request cancellation
				// to allow reuse. These tunnels are not reusable.
				ctx := req.Context()
				dial := func() (net.Conn, error) { return route.dial(ctx, t.loopback) }
				return t.tunnel.RoundTrip(req.WithContext(context.WithValue(ctx, fetchTunnelKey{}, dial)))
			}
			transport = t.loopback
		}
	}
	return transport.RoundTrip(req.WithContext(context.WithValue(req.Context(), fetchProxyKey{}, selected)))
}

// CloseIdleConnections closes the idle connection pools of all three route
// transports; it propagates http.Client.CloseIdleConnections.
func (t *webFetchProxyTransport) CloseIdleConnections() {
	t.standard.CloseIdleConnections()
	t.loopback.CloseIdleConnections()
	t.tunnel.CloseIdleConnections()
}

// isLoopbackProxy reports whether a proxy URL's host is a loopback IP literal
// or the name localhost, the only proxy endpoints eligible for the loopback
// exception. Other loopback-resolving names stay on the conventional route.
func isLoopbackProxy(u *url.URL) bool {
	host := u.Hostname()
	return strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()
}

// loopbackProxyDialer dials proxy endpoints on the loopback routes. Its
// Control hook inspects the resolved dial address and rejects anything that
// is not loopback, so a configured localhost name that resolves elsewhere —
// or any reuse of this dialer outside the loopback route — fails closed.
var loopbackProxyDialer = net.Dialer{
	Timeout:   10 * time.Second,
	KeepAlive: 30 * time.Second,
	Control: func(_, addr string, _ syscall.RawConn) error {
		if privateNetworksInitErr != nil {
			return fmt.Errorf("SSRF protection unavailable: %w", privateNetworksInitErr)
		}
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			return fmt.Errorf("invalid proxy dial address: %w", err)
		}
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			return errors.New("configured loopback proxy resolved to a non-loopback address")
		}
		return nil
	},
}

var (
	// errFetchPrivateDestination marks a proxied request whose origin IP — a
	// literal or any DNS answer — is private or reserved. It is deterministic
	// and never retried.
	errFetchPrivateDestination = errors.New("private/reserved address refused")
	// errFetchInvalidProxyDestination marks a proxied origin with a malformed
	// authority, host override, non-ASCII hostname that cannot be converted
	// to an A-label, or DNS answer shape. It is deterministic and never
	// retried.
	errFetchInvalidProxyDestination = errors.New("invalid proxied web fetch destination")
)

// maxFetchProxyIPs bounds how many DNS answers a proxied hostname may
// produce; beyond it the origin is unverifiable and the request is refused.
const maxFetchProxyIPs = 32

// checkDestination checks the origin independently of the TCP hop. A nil IP
// list means the URL already contains a verified, unscoped IP literal.
func (t *webFetchProxyTransport) checkDestination(req *http.Request) ([]netip.Addr, string, error) {
	if privateNetworksInitErr != nil {
		return nil, "", fmt.Errorf("SSRF protection unavailable: %w", privateNetworksInitErr)
	}
	u := req.URL
	if u.Opaque != "" || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") ||
		(req.Host != "" && req.Host != u.Host) {
		return nil, "", errFetchInvalidProxyDestination
	}
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	} else if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return nil, "", errFetchInvalidProxyDestination
	}
	host := u.Hostname()
	if ip, err := netip.ParseAddr(host); err == nil {
		if isPrivateIP(ip.AsSlice()) {
			return nil, "", fmt.Errorf("%w: %s", errFetchPrivateDestination, ip)
		}
		literalHost := host
		if ip.Is6() {
			literalHost = "[" + host + "]"
		}
		if u.Port() != "" {
			literalHost += ":" + u.Port()
		}
		if ip.Zone() != "" || u.Host != literalHost {
			return nil, "", errFetchInvalidProxyDestination
		}
		return nil, port, nil
	}
	if len(host) > 1024 {
		return nil, "", errFetchInvalidProxyDestination
	}
	host, err := lookupFetchHost(host)
	if err != nil || host == "" || len(host) > 254 {
		return nil, "", errFetchInvalidProxyDestination
	}
	addrs, err := t.lookupIP(req.Context(), host)
	if err != nil {
		return nil, "", fmt.Errorf("cannot verify proxied web fetch destination: %w", err)
	}
	if len(addrs) == 0 || len(addrs) > maxFetchProxyIPs {
		return nil, "", fmt.Errorf("cannot verify proxied web fetch destination: got %d addresses, expected 1–%d", len(addrs), maxFetchProxyIPs)
	}
	pins := make([]netip.Addr, 0, len(addrs))
	for _, addr := range addrs {
		ip, ok := netip.AddrFromSlice(addr.IP)
		if !ok || addr.Zone != "" {
			return nil, "", errFetchInvalidProxyDestination
		}
		if isPrivateIP(addr.IP) {
			return nil, "", fmt.Errorf("%w: %s", errFetchPrivateDestination, ip)
		}
		pins = append(pins, ip.Unmap())
	}
	return pins, port, nil
}

// lookupFetchHost converts a proxied request's origin hostname into the name
// the local preflight resolver queries. It mirrors net/http's own wire
// conversion (httpguts.PunycodeHostPort in the request write path): hostnames
// already in ASCII pass through unchanged — including underscore names that
// plain DNS resolves, so a proxied fetch of an internal corporate name
// resolves exactly like the direct route and IDNA's STD3 rules never refuse
// a name the wire format itself accepts — while non-ASCII (U-label) hostnames
// are converted to A-labels with the same lenient punycode profile, so the
// preflight resolves the very name the request carries on the wire.
func lookupFetchHost(host string) (string, error) {
	for i := 0; i < len(host); i++ {
		if host[i] >= utf8.RuneSelf {
			return idna.ToASCII(host)
		}
	}
	return host, nil
}
