# HTTP Proxy Infrastructure

`github.com/v0lka/fl1nt/proxy` builds the proxy-aware outbound HTTP transport a
client can share across every consumer: proxy routing with bypass semantics,
an operator-supplied CA bundle directory, environment export for child
processes, and URL masking for display.

It owns transport composition, not protocol clients: hand `Config` in, get an
`*http.Transport` (or a whole `*http.Client`) out.

```go
import "github.com/v0lka/fl1nt/proxy"
```

## Quick start

```go
cfg := proxy.Config{
    Enabled:      true,
    URL:          os.ExpandEnv("${PROXY_URL}"),      // scheme defaults to http
    BypassList:   []string{"localhost", "*.internal"},
    TLSCertDir:   "/etc/app/certs",                  // operator CA bundles
    SetGlobalEnv: true,                              // export into child processes
}

client, err := proxy.BuildClient(cfg, 30*time.Second, logger)
if err != nil {
    return err
}
if client == nil {
    // proxy disabled or no URL: dial directly
}
```

`BuildClient` returns `(nil, nil)` when the proxy is disabled or the URL is
empty — **nil means "dial directly"**, never an error. Every consumer must treat
it that way: a client that treats nil as a failure breaks the no-proxy case.

`BuildTransport(cfg, logger)` is the transport-only variant, for a consumer that
needs to wrap the transport (a budget or pin transport layers above it).

## Proxy URL handling

- A missing scheme becomes `http`; only `http`, `https` and `socks5` are
  accepted, and a host is required.
- Parse failures surface **only the underlying reason**, never the raw URL, so a
  proxy password cannot leak into logs or error payloads.
- `MaskURL(raw)` renders a proxy URL safe for display (the password is replaced
  with `***`). It never returns a secret: a scheme-less input is masked too, and
  an unparseable URL comes back as the fixed `[redacted proxy URL]` placeholder
  rather than the raw spelling. `SetEnvVars` strips userinfo before exporting;
  an unparseable URL is exported as an empty value, never raw.

## Bypass semantics

Bypass matching has exactly one implementation:

```go
m := proxy.NewBypassMatcher([]string{"localhost", "*.internal", "10.0.0.5"})

m.Matches("api.internal")     // true  — *.internal
m.Matches("internal")         // false — a *. entry matches subdomains only
m.Matches("LOCALHOST")        // true — entries and input are lowercased
m.Matches("api.internal:8080") // false — pass a bare hostname: url.Hostname()
                               // (or llmtls.TargetHost(rawURL)), never host:port

m.Assign(newList)             // replace the list on an existing matcher
```

A zero `BypassMatcher` matches nothing. The matcher is shared: the proxy
transport uses it for routing, and a host uses the same instance to compute the
`llmtls.DialPolicy` for the TLS pin, so the two can never disagree about whether
a host is bypassed.

## Operator CA trust

When `TLSCertDir` is set, the transport trusts the system pool **plus** every
`.pem`/`.crt` file in that directory, with `MinVersion` TLS 1.2. Unreadable or
non-PEM files are warned and skipped; a directory with no usable certificate
leaves the system pool in force rather than failing the dial. When the field is
empty, no TLS config is attached at all.

## Child-process environment

```go
proxy.SetEnvVars(cfg)   // honours cfg.Enabled and cfg.URL
proxy.ClearEnvVars()
```

When enabled, the pair writes `HTTP_PROXY`/`HTTPS_PROXY` (both cases) with the
**userinfo stripped**, `NO_PROXY`/`no_proxy` from the bypass list (only when it
is non-empty), and `SSL_CERT_DIR` from the CA directory. A disabled or URL-less
config clears the whole set, so a stopped proxy does not keep routing child
processes.

`Config.SetGlobalEnv` is the host's own switch for calling these — the functions
themselves only honour `Enabled`/`URL`.

## Fresh state per consumer

Every `BuildClient`/`BuildTransport` call builds a fresh transport and client, so
no two consumers share mutable transport state. A consumer that needs different
timeouts, or a policy layered on top (pinning, budgets), starts from its own
build.

## Gotchas

| Symptom | Cause |
| ------- | ----- |
| Everything dials direct although a proxy is configured | `Enabled` is false, or `URL` did not survive `os.ExpandEnv` (an unset variable becomes an empty string). |
| A bypassed host still goes through the proxy | The entry is `internal` instead of `*.internal`, or the consumer built its own transport instead of the shared one. |
| A child process ignores the proxy | `SetEnvVars` was never called, or it was called with a disabled config (which clears the variables). |
| Credentials appear in logs | Something logged the raw `Config.URL` instead of `proxy.MaskURL(cfg.URL)`. |
| TLS fails against an internal endpoint | `TLSCertDir` points at a directory without usable `.pem`/`.crt` files; the system pool stays in force. |

## Related

- [llmtls.md](llmtls.md) — the TLS pin resolvers consuming the
  `DialPolicy` derived from `BypassMatcher`.
- [llmbudget.md](llmbudget.md) — the request budget layered on a proxy-aware
  transport.
- [../specs/domains/proxy.md](../specs/domains/proxy.md) — the formal
  specification.
