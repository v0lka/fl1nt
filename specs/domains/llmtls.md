# Per-Provider TLS Pinning

## Purpose

Lets a host reach self-signed or internal-PKI LLM endpoints without giving up peer authentication: an SPKI pin replaces system CA verification for one provider dial. The pin is the only switch — exactly two states exist, and there is no configured state that accepts an arbitrary certificate.

## Key Files

- `llmtls/llmtls.go` - the entire exported surface: `DialPolicy`/`ZeroDialPolicy`, `Client`/`RouterEntryClient`/`DirectDialClient`, `SPKIFingerprint`, `FetchFingerprint`/`FetchFingerprintTimeout`, `TargetHost`, `ErrPinMismatch`

## Core Types

```go
// The pin value is a plain string: base64(SHA-256(SubjectPublicKeyInfo DER)) —
// Chromium CertificatePinList / RFC 7469 style, so a pin survives
// certificate renewal that reuses the key pair. Whitespace (pasted line
// wraps) is stripped before comparison; the comparison itself is
// case-sensitive and exact.
func SPKIFingerprint(cert *x509.Certificate) string

// Whether one provider dial goes through the proxy and whether that host
// bypasses it — the gate deciding whether a pin applies. The bypass
// matcher itself is owned by fl1nt/proxy (the single authority).
type DialPolicy struct {
    ProxyActive    bool
    TargetBypassed bool
}

// HostThroughProxy reports "proxy active AND not bypassed" — the one
// predicate every resolver keys on.
func (p DialPolicy) HostThroughProxy() bool
```

## Flow

```
host builder, per provider entry with a non-empty fingerprint
  → DialPolicy: proxy active AND host not bypassed → pin NOT applied (proxy wins)
  → otherwise: Client(base) clones the base client and attaches a
    VerifyPeerCertificate comparing the leaf's SPKI hash
  → mismatch → ErrPinMismatch (no key material in the error)
```

- A non-empty pin activates the override by itself; empty/absent means ordinary system CA verification. A pin that is not base64 of 32 bytes is reported to the host's logger and still fails closed at the handshake.
- The pinned `*http.Transport` is derived ONCE at construction, so the derived client keeps its idle-connection pool across requests, and it stays a concrete `*http.Transport` so `CloseIdleConnections` reaches that pool. A base transport that is not an `*http.Transport` cannot hold a `tls.Config` and is replaced by a default-transport clone with a warning.
- The pin survives a base transport's own TLS dial hooks. `net/http` ignores `TLSClientConfig` — and therefore the pin's `VerifyPeerCertificate` — for HTTPS whenever `DialTLSContext` (or the deprecated `DialTLS`) is set, so a caller-owned corporate-inspection or mTLS dialer would otherwise dial unpinned while the client was reported as pinned. Both hooks are WRAPPED, not dropped: the operator's dialer still connects, and the returned connection is handshaken and checked against the pin; a hook that returns anything but a `*tls.Conn` fails closed with `ErrPinMismatch`.
- **Proxy wins**: while a host's dial goes through an effective proxy the pin is not applied (a MITM proxy re-encrypts with its own certificate, so the origin key never reaches the client). A bypassed host dials directly, so its pin applies even while the proxy serves everyone else — implemented in every resolver, not just documented. The rule gates the pin's *application*, never its configuration — a pin stays persisted while the proxy dials and re-arms when the proxy stops dialing for that host.
- **Resolver choice is load-bearing** because the dial paths differ in whether a fallback client exists behind them. `HostThroughProxy()` is the gate every resolver keys on:

| resolver | proxy dials this host | proxy active, host bypassed | no proxy |
| -------- | --------------------- | --------------------------- | -------- |
| `RouterEntryClient` | `nil` | `nil` without a pin; with a pin, a pinned clone of the shared LLM client with proxy routing stripped | `nil` without a pin; with a pin, a pinned clone of the shared LLM client |
| `DirectDialClient` | the proxy client verbatim (pin irrelevant) | without a pin, a cloned proxy client with proxy routing stripped; with a pin, a fresh pinned client carrying the proxy client's `Timeout` | without a pin, `nil`; with a pin, a fresh pinned client |

`RouterEntryClient` returning nil is deliberate: the caller then falls back to its router-level client, which already carries the proxy transport and the request budget — returning the proxy client here would cap every inference request with the short proxy timeout. `DirectDialClient` resolves listing, probe and direct-dial paths; on a bypassed host it strips proxy routing from a cloned transport (keeping the operator's dialer and CA overrides) instead of returning `nil`, because `nil` would mean "dial directly" and lose the operator's routing.

- `FetchFingerprint` rejects any non-https URL before dialing, performs only the TLS handshake (no HTTP request, no credentials, no dependence on a configured pin) bounded by `FetchFingerprintTimeout` (10 s), and returns the leaf's `SPKIFingerprint` — what the server presents right now: the only deliberate unverified handshake, and it exchanges no credentials. Its error messages never echo the raw URL: userinfo, query and fragment are stripped (an operator URL may carry an API key there), and a `*url.Error` contributes only its underlying reason.

## Invariants

- The pin is the only switch: empty = system verification, non-empty = ONLY the pinned SPKI, mismatch = bare error. No accept-any state exists.
- The proxy-wins rule is enforced in every resolver, keyed on the shared `DialPolicy` (`ProxyActive`/`TargetBypassed` are computed by the host from `fl1nt/proxy`'s `BypassMatcher`; `llmtls` re-implements no bypass semantics).
- Mismatch errors carry no key material by design.
- The derived transport is built once and remains a concrete `*http.Transport`.
- The package never imports an engine or host module; the host applies the resolvers on every dial path it owns.

## Configuration

No config file here: the host feeds a per-provider pin value in as a plain string (an operator-supplied fingerprint key) and owns the UI that surfaces it (for example a per-provider pin block and a fingerprint probe).

## Extension Points

- A new dial path in the host picks its resolver by the table above — a path with a router-level fallback client uses `RouterEntryClient`; a standalone dial uses `DirectDialClient`.
- Layering with other transports: the pin needs a concrete `*http.Transport` beneath it to hold its `tls.Config`, so it sits at the bottom of any wrapper chain (a typical host wiring runs model-load → budget → pin → dial).

## Related Specs

- [proxy.md](proxy.md) - the proxy transport and the `DialPolicy` (fed by `BypassMatcher`) both resolvers consume
- [llmbudget.md](llmbudget.md) - the request-budget transport layered on top of the pin
- [llm-providers.md](llm-providers.md) - the provider surface the pin serves
