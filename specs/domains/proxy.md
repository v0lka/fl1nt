# HTTP Proxy Infrastructure

> **Provenance**: descended from c0wrk `core/proxy` (the descend set of c0wrk [ADR-140 §7](https://github.com/v0lka/c0wrk/blob/main/specs/decisions/140-fl1nt-extraction.md)); the code and tests moved verbatim, host-specific config keys (`proxy.*`) stay host-side and arrive through `Config`.

## Purpose

Builds the proxy-aware outbound transport every host HTTP client can share: proxy routing with bypass semantics, operator-supplied CA trust, child-process environment export, and URL masking for display. The package owns transport composition, not protocol clients.

## Key Files

- `proxy/proxy.go` - the entire exported surface: `Config`, `BuildTransport`/`BuildClient`, `BypassMatcher`, `SetEnvVars`/`ClearEnvVars`, `MaskURL`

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
// nothing.
type BypassMatcher struct{ /* exact hosts + "*.suffix" entries */ }
```

## Flow

```
host config → proxy.Config
  → BuildTransport: (nil, nil) when disabled or URL empty (every consumer
    treats nil as "dial directly")
  → transport: Proxy = bypass ? direct : proxyURL
               TLSClientConfig.RootCAs = system ∪ TLSCertDir, MinVersion TLS 1.2
  → BuildClient(transport, timeout) → shared by every host consumer
     (LLM router, built-in tool HTTP, model metadata, MCP transports, …)
```

- A configured URL is normalized (missing scheme becomes `http`), restricted to `http`/`https`/`socks5`, and required to carry a host. Parse failures surface only the underlying reason, never the raw URL, so a proxy password cannot leak into logs or RPC errors.
- Bypass matching is centralized in `BypassMatcher`: entries are trimmed and lowercased; matching is on the hostname without a port; an exact entry matches that host, a `*.` entry every subdomain.
- When `TLSCertDir` is set, the transport trusts the system pool **plus** every `.pem`/`.crt` file in that directory. Unreadable or non-PEM files are warned and skipped; a directory with no usable certificate leaves the system pool in force rather than failing the dial.
- `MaskURL` renders a proxy URL safe for UI display (credentials masked).

## Invariants

- `BuildTransport` returns `(nil, nil)` for a disabled section or empty URL — nil transport means dial directly, never error.
- Bypass semantics have exactly one implementation (`BypassMatcher`); the TLS pin resolvers consume the same matcher so a bypassed host both dials direct and re-arms its pin.
- Errors never echo the raw proxy URL.
- `SetGlobalEnv`/`ClearEnvVars` are symmetric: when enabled, `HTTP_PROXY`/`HTTPS_PROXY` (both cases) carry the URL with the userinfo **stripped**, `NO_PROXY`/`no_proxy` the bypass list, `SSL_CERT_DIR` the CA directory; disabling clears the whole set so a stopped proxy does not keep routing child processes.
- The package never imports an engine or host module.

## Configuration

No config file: the host maps its own `proxy.*` section onto `Config` (c0wrk's `backend/configadapter.go`) and expands `${VAR}` in the values before handing them in.

## Extension Points

- A new outbound consumer calls `BuildClient` with its own timeout and layers any policy on the returned client (the client is a copy; a shared transport is never mutated by a consumer).
- A new bypass rule changes `BypassMatcher` only — every consumer (proxy routing, TLS pin gates) follows automatically.

## Related Specs

- c0wrk [ADR-140 §7](https://github.com/v0lka/c0wrk/blob/main/specs/decisions/140-fl1nt-extraction.md) - the descend-set rules
- [llmtls.md](llmtls.md) - the TLS pin resolvers consuming `BypassMatcher`/`DialPolicy`
- [llmbudget.md](llmbudget.md) - the request budget layered on a proxy-aware transport
