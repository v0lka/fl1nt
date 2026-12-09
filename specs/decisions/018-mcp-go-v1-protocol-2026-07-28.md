# ADR-018: mcp-go v1.8.0 and the 2026-07-28 protocol era

## Status

Accepted

## Context

The MCP client dependency (`github.com/mark3labs/mcp-go`) was pinned at `v0.45.0`, which speaks only the initialize/initialized handshake era (protocol revisions up to and including `2025-11-25`). The protocol has since gained the stateless core of revision `2026-07-28`: no initialize handshake, negotiation through `server/discover`, and every request carrying the negotiated revision plus a client-capability declaration in `_meta`, with `Mcp-Method`/`Mcp-Name` HTTP headers on the wire. A `v0.45.0` client never probes `server/discover` and cannot negotiate that core.

The old pin also carried GO-2026-6911 (the CVE-2026-116685 class): the library's default HTTP clients follow an unvalidated `Location` header with the operator's custom headers — and, on 307/308, the JSON-RPC body — attached, an SSRF plus credential-disclosure path. This library's compensating control, the origin-pinned redirect policy installed on both HTTP transport legs, predates the upstream fix. The fix shipped in mcp-go `v1.6.0` (PR #1192) and guards only the library-constructed default clients; a client supplied through `WithHTTPClient` keeps its own policy, so the explicit pin stays the enforced origin rule for the clients this package constructs either way.

[SECURITY.md](../../SECURITY.md) requires every dependency change to be a deliberate, pinned, CVE-reviewed decision recorded in an ADR. The `v1.8.0` client API is source-compatible with the transport construction this package performs, so the upgrade lands as a pin bump plus the raw-request decoration below, with no transport rewrite.

## Decision

Bump the mcp-go pin `v0.45.0 → v1.8.0` in one reviewed step onto the current stabilization line, and adopt the new era's wire rules on the raw request path:

- **Era negotiation is automatic and per connection.** The mcp-go client's `Initialize` probes the stateless `server/discover` method first and falls back to the initialize/initialized handshake when the probe does not identify a modern server; a transport configured in a way only legacy revisions can satisfy (Streamable HTTP with continuous listening — never enabled here) skips the probe. This package pins no revision — `WithProtocolVersion` is never used — so servers of both eras keep working. The negotiated revision is captured from `InitializeResult.ProtocolVersion` into `Server.protocolVersion`, reset on every close path and at the start of every connection attempt, and surfaced through `Server.ProtocolVersion()` and the new `ServerStatus.ProtocolVersion` field (`protocol_version`, omitempty — the `error` precedent for a conditionally-empty string, while the boolean state flags stay always-serialized).
- **The raw `tools/list` path is preserved and decorated for the new era.** Discovery keeps its raw JSON-RPC paging decode (`listToolsRaw`), so every tool's `inputSchema` stays byte-for-byte and is never round-tripped through `mcp.Tool`. On a modern-era connection, `decorateModernListTools` arms every raw request: `params._meta` carries the negotiated `protocolVersion` and an explicit — empty — `clientCapabilities` declaration (a modern-era server rejects an undecorated `tools/list`), and `mcp.StandardHeaders` mirrors the wire method into the `Mcp-Method` header. Legacy revisions keep the exact pre-upgrade wire form: undecorated params, no header.
- **MRTR and elicitation stay unwired.** The package registers no elicitation handler and declares no elicitation capability, so a tool answering `input_required` fails the call with a clean error naming the missing handler — no panic, no hang, no unhealthy mark. The clean failure is the seam a host later builds its own round-trip on.
- **The HTTP SSE fallback leg and origin pinning are preserved.** `connectHTTP` still tries Streamable HTTP first and falls back to SSE, and the origin-pinned redirect policy still runs on both legs — defense-in-depth now that the upstream default also refuses cross-origin redirects, because that default reaches only the library-constructed clients while the clients this package hands to the transports (including a host-supplied `HTTPClient`) keep their own policy. `tools/mcp/transport_pinning_test.go` guards the control point structurally.

The HTTP worst-case connect bound is unchanged: the `server/discover` probe runs inside the same handshake-bounded `Initialize` context, so an unresponsive server still spends at most twice the configured handshake bound before `Connect` fails (measured 2.00× — 801 ms elapsed against a 400 ms bound on a server that holds every request).

## Consequences

- Servers of both wire eras — `2026-07-28` and later (stateless core) and `2025-11-25` and earlier (initialize handshake) — connect through the same configuration, with no per-era knobs to misconfigure.
- GO-2026-6911 no longer applies to this module's graph, so a consumer that carried a dated vuln-allowlist entry for the advisory (compensated by this library's pin) drops it once the release pin lands; a consumer that resolves the published pre-bump pin still sees the advisory until then and fails closed on it.
- The raw-request decoration is coupled to mcp-go's modern-era requirements: a future protocol revision that changes the mandatory `_meta` fields surfaces here as a loud test failure. `tools/mcp/protocol_version_test.go` pins the era literals (`"2026-07-28"`, `"2025-11-25"`), not the SDK constants, and pins the undecorated legacy wire form byte-identically, so era drift is detected rather than absorbed.
- The indirect dependency set shifts with the bump — drops `invopop/jsonschema`, `easyjson`, `ordered-map`, `generic-list-go` and `buger/jsonparser`; adds `google/jsonschema-go` and `santhosh-tekuri/jsonschema/v6`; moves `regexp2` to `v1.11.0` — staying inside the reviewed dependency floor.
- A host that wants elicitation wires its own handler above this library; until then its `input_required` tool calls return the error that names the missing handler, and the round-trip design stays the host's decision.

## Alternatives Considered

- **Bump only to `v1.6.0` (the security-fix floor):** Rejected because it closes GO-2026-6911 and speaks the new era, yet stops mid-stabilization-line — the `v1.2`–`v1.8` releases carry MRTR-edge, OAuth issuer-binding and task-handling fixes, so a second reviewed bump would be due almost immediately. One reviewed bump onto the current line keeps the pin reviewable as a unit.
- **Drop the raw `tools/list` path for the typed `client.ListTools`:** Rejected because the typed helper decodes every tool through `mcp.Tool`, which round-trips and normalizes the `inputSchema` JSON, while the raw paging decode preserves schema bytes exactly — and the schema is what the LLM sees. The typed path would silently degrade tool schemas.
- **Wire MRTR/elicitation now:** Rejected because an elicitation round-trip is a host interaction: surfacing it would carry a human-in-the-loop design decision through the gateway layer into every embedding host, and that design belongs to the host, not to a leaf library. The clean `input_required` error keeps the seam open without freezing any host's options.

## Related

- [Security policy](../../SECURITY.md) — fail-closed, bounded operations and the reviewed-dependency rule this bump records its CVE review under.
- [MCP gateway](../domains/tool-system/mcp-gateway.md) — the domain spec carrying the dual-era wire behavior, the decoration invariant and the preserved policies.
- [Consumer-agnostic boundary](001-consumer-agnostic-boundary.md) — the dependency floor the bumped pin stays inside.
