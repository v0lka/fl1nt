# Per-Provider TLS Pinning

`github.com/v0lka/fl1nt/llmtls` lets a client reach a self-signed or
internal-PKI LLM endpoint **without giving up peer authentication**: a single
SPKI pin replaces system-CA verification for one provider's dial.

The pin is the only switch. Exactly two states exist — "no pin" (ordinary
system verification) and "this exact public key, or fail" — and there is no
configuration that accepts an arbitrary certificate. That is the whole point:
`InsecureSkipVerify` on an inference endpoint is a man-in-the-middle hole
through which an attacker reads every prompt and rewrites every tool call.

```go
import "github.com/v0lka/fl1nt/llmtls"
```

## Quick start

```go
// One-time, out of band: what does the server present right now?
pin, err := llmtls.FetchFingerprint(ctx, "https://llm.internal:8443", logger)
if err != nil {
    return err // non-https, unreachable, or no certificate
}
// pin == base64(SHA-256(SubjectPublicKeyInfo DER))

// Persist it as the provider entry's fingerprint, then per dial:
client := llmtls.Client(baseClient, pin, logger)
```

`Client` returns `baseClient` **unchanged** (same pointer) when the pin is
empty, and otherwise a clone whose transport accepts only the certificate whose
SPKI hash equals the pin. `baseClient` is never mutated, and the clone keeps its
`Timeout`.

## The pin value

Base64 of the SHA-256 of the certificate's `SubjectPublicKeyInfo` DER —
Chromium CertificatePinList / RFC 7469 style. Pinning the **key** (not the
certificate) means a routine certificate renewal that reuses the key pair does
not break the pin.

```go
func SPKIFingerprint(cert *x509.Certificate) string
```

Whitespace from a pasted line wrap is stripped; the comparison itself is exact
and case-sensitive. A pin that is not base64 of exactly 32 bytes is reported to
the logger as a warning and still fails closed at the handshake — a typo is
distinguishable from a genuine key rotation in the logs.

## Choosing a resolver

Two dial paths exist, and the right resolver depends on whether a router-level
fallback client sits behind the dial. `DialPolicy` carries the verdict:

```go
type DialPolicy struct {
    ProxyActive    bool
    TargetBypassed bool
}

func (p DialPolicy) HostThroughProxy() bool // ProxyActive && !TargetBypassed
```

`TargetHost(rawURL)` gives you the bypass-matching key (hostname, no port) to
compute `TargetBypassed` with `proxy.BypassMatcher`.

| Resolver | Use for | Result |
| -------- | ------- | ------ |
| `RouterEntryClient(policy, base, pin, logger)` | the chat/inference dial of a provider entry | `nil` while the proxy dials this host or no pin is set — the caller then falls back to its router-level client, which already carries the proxy transport and the request budget |
| `DirectDialClient(proxyClient, policy, pin, logger)` | dial paths with no router-level fallback (model listing, probes) | the proxy client verbatim while the proxy dials; a direct derived client when the host bypasses an active proxy; a pinned client otherwise |

`RouterEntryClient` returning `nil` is deliberate: handing back the proxy client
here would cap every inference request with the short proxy timeout.

## Proxy wins

While a dial goes through an effective proxy, the pin is **not applied**: a
MITM proxy re-encrypts with its own certificate, so the origin key never reaches
the client. A bypassed host dials directly, so its pin applies even while the
proxy serves everyone else.

This gates the pin's *application*, never its *configuration* — a stored pin
stays persisted while the proxy dials and re-arms the moment the proxy stops
dialing that host.

## What the package guarantees

- **No accept-any state.** Empty pin → system verification. Non-empty pin → only
  that SPKI. Mismatch → `ErrPinMismatch`, and the error carries **no key
  material**.
- **One transport per client.** The pinned `*http.Transport` is derived once at
  construction, so the client keeps its idle-connection pool, and it stays a
  concrete `*http.Transport` so `CloseIdleConnections` reaches that pool.
- **Fail-closed on an unusable base.** A base transport that is not an
  `*http.Transport` cannot hold a `tls.Config`; it is replaced by a default-
  transport clone with a warning rather than silently skipping the pin.
- **No credentials in the probe.** `FetchFingerprint` rejects any non-https URL
  before dialing, performs only the TLS handshake (no HTTP request, no headers,
  no dependence on a configured pin), bounded by `FetchFingerprintTimeout`
  (10 s), and returns what the server presents right now.

## Layering

The pin needs a concrete `*http.Transport` beneath it, so it sits at the bottom
of any wrapper chain:

```
provider entry → adaptive budget → TLS pin → dial
```

## Gotchas

| Symptom | Cause |
| ------- | ----- |
| `ErrPinMismatch` after a server certificate renewal | The server rotated its **key pair**. A cert-only renewal keeps the pin valid; a key rotation requires fetching and storing a new fingerprint. |
| The pin seems ignored | The dial goes through an active proxy (proxy wins), or the provider entry still points at the router-level client. |
| Everything fails after adding a pin to a non-`*http.Transport` base | The pin was applied to a clone of the default transport with a warning — restructure the chain so the pin sits on a concrete `*http.Transport`. |
| `FetchFingerprint` refuses the URL | Only `https` is accepted; the probe never dials plain HTTP. |

## Related

- [proxy.md](proxy.md) — the `BypassMatcher` that feeds `DialPolicy`.
- [llmbudget.md](llmbudget.md) — the budget transport layered above the pin.
- [../specs/domains/llmtls.md](../specs/domains/llmtls.md) — the formal
  specification.
- [../specs/decisions/003-per-provider-tls-pinning.md](../specs/decisions/003-per-provider-tls-pinning.md)
  — the decision record.
