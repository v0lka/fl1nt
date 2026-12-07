# ADR-017: WebFetch pinned loopback proxy tunnels

## Status

Accepted

## Context

WebFetch accepts untrusted origin URLs. On a direct route the dial guard checks the actual destination IP. On a proxied route the TCP peer is the proxy, not the origin. An operator-configured local proxy is a legitimate TCP peer, but exempting that hop does not justify exempting the origin. A local DNS preflight by itself does not bind a proxy's subsequent lookup to the addresses WebFetch approved.

## Decision

Apply a WebFetch-only exception to the proxy-hop guard when the SDK selector returns its unmodified configured route and the endpoint is a loopback IP literal or `localhost` (case-insensitive). Check that the actual TCP dial address is loopback on every new connection. An equal URL from another selector does not qualify. Bypass and ordinary proxy behavior outside WebFetch are unchanged.

Independently guard the origin on each proxied request, including redirects. Plain HTTP to a valid public IP literal keeps conventional forwarding through an HTTP(S) proxy in a separate pool for the SDK-configured loopback route. For hostname origins on that route, resolve locally under the request deadline — ASCII names verbatim (underscore names included, so a proxied fetch resolves internal names exactly like the direct route) and non-ASCII names as the A-labels net/http itself puts on the wire, never a stricter validation than the wire format accepts — and accept only a set of 1–32 valid, unscoped addresses that all pass the private/reserved address policy. All other loopback requests use HTTP(S) `CONNECT` or SOCKS5 tunnel setup with only a vetted literal plus port. Preserve the origin URL and HTTP `Host`. Keep the transport's TLS trust settings, but derive the TLS identities from the origin URL and, separately, the HTTPS proxy URL rather than carrying forward a fixed `ServerName` override on the loopback route. Stop tunnel setup when the request is canceled, with a separate 10-second ceiling, and bound the HTTP CONNECT response read to 32 KiB; do not pool or multiplex these tunnels, and fail closed rather than falling back to an unpinned route.

Other selected proxy routes remain conventional after local origin preflight and retain the standard proxy-hop guard. Their final origin resolution and egress are trusted operator-proxy responsibilities; preflight alone does not pin the upstream connection.

## Consequences

- The loopback exception is limited to the configured hop, with no change to the origin deny policy. A compliant loopback proxy receives a literal tunnel destination, so it need not resolve the origin hostname again. The operator still trusts the proxy to honor that target.
- Hostname origins keep virtual-host routing and TLS identity, but the local proxy must support literal-address tunnels (including CONNECT for plain HTTP origins). A hostname tunnel incurs fresh setup rather than reusing a pooled connection.
- The decision adds no dependency requirement and leaves other consumers of the shared proxy transport unchanged.

## Alternatives Considered

- **Rewrite the origin URL to an IP literal:** Rejected because the literal is a dial target, not the origin's HTTP or TLS identity. Keep it at the tunnel layer instead.
- **Allow the configured loopback hop and rely on local DNS preflight alone:** Rejected because the proxy could independently resolve a different address after the check.
- **Exempt loopback based on the proxy URL alone or share the ordinary pool:** Rejected because neither preserves the configured-route boundary for the exception.

## Related

- [Security policy](../../SECURITY.md) — fail-closed, bounded containment and ADR requirements.
- [Proxy infrastructure](../domains/proxy.md#webfetch-routing-boundary) and [WebFetch transport](../domains/tool-system/builtins.md#webfetch-transport-and-ssrf-boundary) — routing and origin-check contracts.
