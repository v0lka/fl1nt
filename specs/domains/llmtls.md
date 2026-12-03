# Per-Provider TLS Pinning

> **Provenance**: descended from c0wrk `core/llmtls` (c0wrk [ADR-054](https://github.com/v0lka/c0wrk/blob/main/specs/decisions/054-per-provider-tls-pinning.md), the descend set of c0wrk [ADR-140 §7](https://github.com/v0lka/c0wrk/blob/main/specs/decisions/140-fl1nt-extraction.md)); the code and tests moved verbatim, host-specific config keys stay host-side and arrive through parameters.

## Purpose

Lets a host reach self-signed or internal-PKI LLM endpoints without giving up peer authentication: an SPKI pin replaces system CA verification for one provider dial. The pin is the only switch — exactly two states exist, and there is no configured state that accepts an arbitrary certificate.

## Key Files

- `llmtls/llmtls.go` - the entire exported surface: `DialPolicy`, `Client`/`RouterEntryClient`/`DirectDialClient`, `SPKIFingerprint`, `FetchFingerprint`, `ErrPinMismatch`

## Core Types

```go
// The pin value: base64(SHA-256(SubjectPublicKeyInfo DER)) —
// Chromium CertificatePinList / RFC 7469 style, so a pin survives
// certificate renewal that reuses the key pair.
type SPKIFingerprint struct{ /* whitespace-tolerant comparison */ }

// Whether one provider dial goes through the proxy and whether that host
// bypasses it — the gate deciding whether a pin applies. The bypass
// matcher itself is owned by fl1nt/proxy (the single authority).
type DialPolicy struct {
    ProxyActive    bool
    TargetBypassed bool
}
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
- **Proxy wins**: while a host's dial goes through an effective proxy the pin is not applied (a MITM proxy re-encrypts with its own certificate, so the origin key never reaches the client). A bypassed host dials directly, so its pin applies even while the proxy serves everyone else — implemented in every resolver, not just documented. The rule gates the pin's *application*, never its configuration — a pin stays persisted while the proxy dials and re-arms when the proxy stops dialing for that host.
- **Resolver choice is load-bearing** because the dial paths differ in whether a fallback client exists behind them:

| resolver | proxy active | no pin | pin set |
| -------- | ------------ | ------ | ------- |
| `RouterEntryClient` | `nil` | `nil` | pinned clone of the shared LLM client |
| `DirectDialClient` | the proxy client verbatim | `nil` | fresh pinned client |

`RouterEntryClient` returning nil is deliberate: the host then falls back to its router-level client, which already carries the proxy transport and the request budget. `DirectDialClient` resolves listing, probe, and direct-dial paths and strips proxy routing from a cloned transport on a bypassed host.

- `FetchFingerprint` performs only the TLS handshake (no HTTP request, no credentials) and returns what the server presents right now — the only deliberate unverified handshake, and it exchanges no credentials.

## Invariants

- The pin is the only switch: empty = system verification, non-empty = ONLY the pinned SPKI, mismatch = bare error. No accept-any state exists.
- The proxy-wins rule is enforced in every resolver, keyed on the shared `DialPolicy` (proxy bypass semantics come from `fl1nt/proxy`'s `BypassMatcher`, never re-implemented).
- Mismatch errors carry no key material by design.
- The derived transport is built once and remains a concrete `*http.Transport`.
- The package never imports an engine or host module; the host applies the resolvers on every dial path it owns.

## Configuration

No config file here: the host feeds `tls_fingerprint`-style keys in as plain values and owns the forms/buttons that surface them (c0wrk: Settings → LLM per-provider pin block, the Get-fingerprint probe RPC).

## Extension Points

- A new dial path in the host picks its resolver by the table above — a path with a router-level fallback client uses `RouterEntryClient`; a standalone dial uses `DirectDialClient`.
- Layering with other transports: the pin needs a concrete `*http.Transport` beneath it to hold its `tls.Config`, so it sits at the bottom of any wrapper chain (c0wrk wires `ensure-loaded → budget → pin → dial`).

## Related Specs

- c0wrk [ADR-054](https://github.com/v0lka/c0wrk/blob/main/specs/decisions/054-per-provider-tls-pinning.md) - the decision record (two-state pin, proxy-wins, SPKI form)
- [proxy.md](proxy.md) - the proxy transport and the `BypassMatcher` both resolvers share
- [llmbudget.md](llmbudget.md) - the request-budget transport layered on top of the pin
- [llm-providers.md](llm-providers.md) - the provider surface the pin serves
