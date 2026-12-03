# ADR-003: Per-provider TLS pinning

## Status

Accepted

## Context

A host must reach LLM endpoints whose certificates no public CA signs — a self-hosted gateway, an internal PKI, a local runtime with a generated certificate. The available shortcuts are all unacceptable in a security floor: `InsecureSkipVerify` everywhere disables peer authentication for every provider, adding a CA bundle widens trust for the whole process, and an environment variable is a hidden global switch an operator can flip by accident.

What the operator actually knows about such an endpoint is its key, not its issuer: the endpoint's certificate is either self-signed or rotated by the same tooling that keeps the key pair. A pin on the certificate's public key therefore survives renewal that reuses the key pair, while a certificate fingerprint would break on every renewal.

The pin also interacts with the operator's HTTP proxy. A TLS-intercepting proxy terminates the origin connection itself, so the origin's key never reaches the client; treating the proxy's certificate as the pinned one would silently pin the proxy instead of the endpoint.

## Decision

**The pin value.** `SPKIFingerprint` is `base64(SHA-256(cert.RawSubjectPublicKeyInfo))` — the SPKI form used by certificate-pin lists and RFC 7469, so a pin survives certificate renewal that reuses the key pair. Comparison is whitespace-tolerant (pasted line wraps) and case-sensitive; the value is compared against the leaf certificate's SPKI hash.

**Exactly two states.** An empty pin means ordinary system CA verification and leaves the base client untouched (same pointer). A non-empty pin replaces system verification for that one provider's dial with "the leaf's SPKI must equal this pin"; a mismatch returns `ErrPinMismatch`, which carries no key material. There is no configured state that accepts an arbitrary certificate. A pin that is not base64 of 32 bytes is reported to the logger as a likely copy/paste error (hex encoding, missing padding, truncation) and still fails closed at the handshake, so a typo is distinguishable from a genuine key rotation.

**Pinning is per host, not per client.** The `DialPolicy` gate (`ProxyActive`, `TargetBypassed`) decides whether a pin applies to a dial. The bypass decision itself comes from the shared proxy bypass matcher — this package never re-implements it.

**Proxy wins, and bypass re-arms the pin.** While a provider's dial goes through an effective proxy, the pin is not applied: a proxied dial cannot authenticate the origin. A bypassed host dials directly, so its pin applies even while the proxy serves every other provider. The rule gates the pin's *application*, never its *configuration*: the pin stays persisted while the proxy dials and re-arms as soon as the proxy stops dialing that host. With no proxy configured the policy is the zero value and the pin applies directly.

**Resolver choice is load-bearing**, because the dial paths differ in whether a fallback client exists behind them:

| resolver | proxy dials this host | no pin | pin set |
| -------- | --------------------- | ------ | ------- |
| `RouterEntryClient` | `nil` | `nil` | pinned clone of the shared LLM client |
| `DirectDialClient` | the proxy client verbatim | `nil` | a direct derived client |

`RouterEntryClient` returns `nil` while the proxy dials or no pin is set, deliberately: the caller then falls back to its own router-level client, which already carries the proxy transport and the request budget — returning the proxy client here would cap every inference request with the short proxy timeout. It is the chat/inference dial path.

**A bypassed dial never inherits proxy routing.** When the proxy is active but the host bypasses it, the pinned clone must dial direct. Both resolvers strip the proxy from the transport — `RouterEntryClient` on its pinned clone, `DirectDialClient` on the cloned proxy transport — by cloning the `*http.Transport` (never mutating a shared one) and setting `Proxy = nil` while keeping the operator's dialer and CA overrides. Without this the derived client would be pinned *and* re-routed through the proxy it exists to bypass.

**Non-https is refused up front.** `FetchFingerprint` — the "get the current pin" probe — rejects any non-https URL before dialing: only an https endpoint presents a certificate to pin, and accepting another scheme would invite pinning a plain-text endpoint. It performs the TLS handshake only (no HTTP request, no credentials, no dependence on a configured pin) and returns what the server presents right now: the one deliberate unverified handshake, bounded by `FetchFingerprintTimeout`.

**Derived transport, once.** The pinned transport is derived once at construction (never per request — cloning per request would drop the idle pool), remains a concrete `*http.Transport` so `CloseIdleConnections` reaches the derived client's pool, and keeps the base client's `Timeout`. A base transport that is not an `*http.Transport` cannot hold a `tls.Config`: it is replaced by a default-transport clone with a warning rather than silently ignoring the pin. The pin floors the protocol at TLS 1.2.

**Layering.** The pin needs a concrete `*http.Transport` beneath it, so it sits at the bottom of any wrapper chain; a request-budget transport layers on top of it (see [decision 004](./004-adaptive-llm-request-budgets.md)).

## Consequences

- An operator can trust a self-signed endpoint by pasting one key, without weakening verification for any other provider and without a process-wide CA change.
- Pin rotation follows the key pair: a renewal that reuses the key needs no action, and a key rotation fails closed until the pin is updated — the intended, visible failure.
- Proxy-mode transitions are safe: enabling the proxy disables the pin's application without forgetting it, and bypassing the proxy re-arms it, so an operator never has to re-enter a pin after a toggle.
- The dial-path table makes the silent failure mode impossible: a resolver that returned the proxy client where a fallback client exists would shorten every inference timeout, and one that kept proxy routing on a bypassed host would pin the proxy's certificate.
- Cost: two resolvers and a `DialPolicy` must be wired on every dial path a host owns, and a host that adds a new dial path must pick its resolver from the table.
- `InsecureSkipVerify` is set deliberately inside the pinned clone; the SPKI check replaces system verification for that dial only, and every mismatch carries no certificate material.

## Alternatives Considered

- **A global "insecure" toggle or `InsecureSkipVerify` for all providers.** Rejected: one opted-in endpoint would disable peer authentication for every provider, and the setting is invisible in the failure it causes.
- **A custom CA bundle.** Rejected: it trusts every certificate that CA issues, for every provider in the process, and it expects the operator to obtain and maintain a CA file for an endpoint they know by key.
- **Pin the certificate (DER) rather than the SPKI.** Rejected: it breaks on every renewal, including renewals that reuse the key pair — exactly the rotation an operator wants to survive.
- **Pin the hostname only.** Rejected: a hostname check without a key check authenticates nothing beyond DNS.
- **Let the pin apply through the proxy (pin the proxy's certificate).** Rejected: a TLS-intercepting proxy terminates the origin connection, so the origin's key never reaches the client; the resulting pin would authenticate the proxy while claiming to authenticate the endpoint.
- **Keep proxy routing on the bypassed pinned clone.** Rejected: the clone would be pinned and still routed through the proxy the operator asked it to bypass, which cannot succeed and hides the misconfiguration.
- **Derive the pinned transport per request.** Rejected: cloning per request drops the keep-alive pool and defeats connection reuse on the hottest path in an agent loop.

## Related

- [domains/llmtls.md](../domains/llmtls.md) — the package surface, the resolver table and the invariants in full
- [domains/proxy.md](../domains/proxy.md) — the proxy transport and the bypass matcher both resolvers share
- [decision 004](./004-adaptive-llm-request-budgets.md) — the request-budget transport layered on top of the pin
- [domains/llm-providers.md](../domains/llm-providers.md) — the provider surface the pin serves

## Corrigendum (2026-12-03)

The resolver table in **Decision** is a shorthand with one cell that reads as wrong once the proxy is active and the host is bypassed. The current behaviour of `DirectDialClient` (all cases):

| condition | no pin | pin set |
| --------- | ------ | ------- |
| proxy active, host not bypassed (`HostThroughProxy()`) | the proxy client verbatim | the proxy client verbatim |
| proxy active, host bypassed | a clone of the proxy client with proxy routing stripped | a fresh pinned client carrying the proxy client's `Timeout` |
| no proxy | `nil` | a fresh pinned client |

So "no pin → `nil`" holds only in the no-proxy case; a bypassed host gets a direct derived client rather than `nil`, because `nil` means "dial directly" and would drop the operator's routing. `RouterEntryClient` is unchanged by this correction: `nil` whenever the proxy dials the host or no pin is set, otherwise a pinned clone with proxy routing stripped when the proxy is active. The full matrix is recorded in [domains/llmtls.md](../domains/llmtls.md).
