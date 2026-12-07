# HTTP Proxy Infrastructure

## Purpose

Builds the proxy-aware outbound transport every host HTTP client can share: proxy routing with bypass semantics, operator-supplied CA trust, child-process environment export, and URL masking for display. The package owns transport composition, not protocol clients.

## Key Files

- `proxy/proxy.go` - the entire exported surface: `Config`, `BuildTransport`/`BuildClient`, `BypassMatcher`/`NewBypassMatcher` (with `BypassMatcher.Matches` and `BypassMatcher.Assign`, which sets or replaces the bypass list on an existing matcher), `SetEnvVars`/`ClearEnvVars`, `MaskURL`

## Core Types

```go
// Proxy settings for every outbound connection (host feeds its config in).
type Config struct {
    Enabled      bool
    URL          string   // scheme://user:password@host:port (scheme defaults to http)
    BypassList   []string // hostnames; "*.example.com" matches subdomains
    TLSCertDir   string   // directory of operator CA bundles (.pem/.crt)
    SetGlobalEnv bool     // export the proxy into child-process env
}

// The single authority on bypass semantics, shared by the proxy transport and
// the TLS resolvers so the two can never diverge. The zero value matches
// nothing; build one with NewBypassMatcher or the zero value plus Assign.
type BypassMatcher struct{ /* exact hosts + "*.suffix" entries */ }

func NewBypassMatcher(bypassList []string) BypassMatcher
```

## Flow

```
host config → proxy.Config
  → BuildTransport: (nil, nil) when disabled or URL empty (every consumer
    treats nil as "dial directly")
  → transport: Proxy = bypass ? direct : proxyURL
               TLSClientConfig (only when TLSCertDir is set):
                 RootCAs = system ∪ TLSCertDir files, MinVersion TLS 1.2;
                 nil TLS config otherwise (the system pool stays in force)
  → BuildClient(cfg, timeout, logger) builds its own transport and client, or
     returns (nil, nil) when disabled — the client a host's outbound consumers
     share (LLM router, built-in tool HTTP, model metadata, MCP transports, …)
```

- A configured URL is normalized (missing scheme becomes `http`), restricted to `http`/`https`/`socks5`, and required to carry a host. Parse failures surface only the underlying reason, never the raw URL, so a proxy password cannot leak into logs or RPC errors.
- Bypass matching is centralized in `BypassMatcher`: entries are trimmed and lowercased; matching is on the hostname without a port; an exact entry matches that host, a `*.` entry every subdomain.
- When `TLSCertDir` is set, the transport trusts the system pool **plus** every `.pem`/`.crt` file in that directory. Unreadable or non-PEM files are warned and skipped; a directory with no usable certificate leaves the system pool in force rather than failing the dial.
- `MaskURL` renders a proxy URL safe for UI display (the password is replaced by `***`). A URL that cannot be inspected is never echoed: when parsing fails it returns the fixed `[redacted proxy URL]` placeholder, because the raw spelling and a `*url.Error` message both carry an embedded `user:password`. A parsed credential-less URL is returned unchanged.

## WebFetch routing boundary

`BuildTransport` still selects the configured proxy or a bypass; it does not change ordinary proxy behavior for other clients. On non-bypassed selections, `internal/proxyroute/route.go` lets WebFetch distinguish the unmodified SDK-configured selection from an environment or caller-defined selector that merely returns an equal URL.

Only that configured route qualifies for WebFetch's loopback handling, and only for an IP loopback literal or case-insensitive `localhost`. Every new connection on that path checks the actual TCP dial address for loopback, including before TLS to an HTTPS proxy. The exception applies to the **proxy hop**, not the origin: WebFetch guards the origin of the initial request and each redirect. Plain HTTP to a vetted IP literal through an HTTP(S) proxy keeps conventional forwarding in a separate loopback-only pool. All other loopback requests use a request-scoped tunnel to a vetted literal, preserving the original URL and HTTP/TLS identity instead of rewriting the URL to the IP. Other proxy selections remain conventional: WebFetch checks the origin locally, but the operator must trust the proxy to enforce its own egress restrictions.

## Invariants

- `BuildTransport` returns `(nil, nil)` for a disabled section or empty URL — nil transport means dial directly, never error.
- Bypass semantics have exactly one implementation (`BypassMatcher`); the host computes the bypass verdict with it and hands the TLS pin resolvers a `DialPolicy{ProxyActive, TargetBypassed}`, so a bypassed host both dials direct and re-arms its pin.
- Errors never echo the raw proxy URL: parse failures surface only the underlying reason (`*url.Error.Err`), never the raw spelling with its userinfo.
- `stripCredentials` (used by `SetEnvVars`) returns an empty value for an unparseable URL — it cannot be proven credential-free, so nothing is exported to the child environment (the proxy is then effectively unset for children instead of leaking `user:password`).
- `SetEnvVars`/`ClearEnvVars` are the export pair, gated by `Config.Enabled`/`Config.URL` (the `Config.SetGlobalEnv` flag is the host's own switch for calling them): when enabled, `HTTP_PROXY`/`HTTPS_PROXY` (both cases) carry the URL with the userinfo **stripped** (an unparseable URL yields an empty value, never the raw spelling), `NO_PROXY`/`no_proxy` the bypass list (written only when the list is non-empty), `SSL_CERT_DIR` the CA directory; a disabled or URL-less config clears the whole set so a stopped proxy does not keep routing child processes.
- The package never imports an engine or host module.

## Configuration

No config file: the host maps its own proxy section onto `Config` and expands `${VAR}` in the values before handing them in.

## Extension Points

- A new outbound consumer calls `BuildClient` with its own timeout and layers any policy on the returned client — each call builds a fresh transport and client, so no two consumers share mutable transport state.
- A new bypass rule changes `BypassMatcher` only — every consumer of the matcher (proxy routing, and the host inputs that populate `DialPolicy` for the TLS pin gates) follows automatically.

## Related Specs

- [llmtls.md](llmtls.md) - the TLS pin resolvers consuming the `DialPolicy` that the host derives from `BypassMatcher`
- [llmbudget.md](llmbudget.md) - the request budget layered on a proxy-aware transport
- [WebFetch transport and SSRF boundary](tool-system/builtins.md#webfetch-transport-and-ssrf-boundary) - origin checks and the scope of loopback proxy handling
- [ADR-017](../decisions/017-webfetch-pinned-loopback-proxy-tunnels.md) - preserving hostname origins through pinned loopback proxy tunnels
