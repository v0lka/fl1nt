# Security Floor: Untrusted-Content Wrapping

> **Provenance**: extracted from sp4rk `security` (fl1nt extraction, release window №1 — c0wrk [ADR-140](https://github.com/v0lka/c0wrk/blob/main/specs/decisions/140-fl1nt-extraction.md)). The ENGINE-side security model (tool policies, judge funnels, autonomy modes, confirmation pipelines) is engine material — sp4rk's canon is [architecture/security-model.md](https://github.com/v0lka/sp4rk/blob/main/specs/architecture/security-model.md), c0wrk's is its own `specs/architecture/security-model.md` (Mechanism Ownership table). This spec covers only the deterministic wrapping primitive both stand on.

## Purpose

Wraps untrusted content (tool results, fetched pages, file bodies, any data that crossed a trust boundary) in an explicit `<untrusted-content>` boundary before it reaches the model, so instruction-like text inside the boundary is visually and semantically marked as data. The primitive is pure string surgery — no policy, no judging, no I/O.

## Key Files

- `security/wrap.go` - the entire exported surface: `UntrustedTag`, `WrapUntrustedContent`, `StripUntrustedTags`

## Core Types

```go
// The boundary tag. Content is wrapped as
// <untrusted-content source="..." key="value" ...>…</untrusted-content>.
const UntrustedTag = "untrusted-content"

// WrapUntrustedContent(content, source, metadata) — wraps, escaping any
// tag-like spelling already present in content or metadata so a payload can
// never forge or terminate the boundary itself.
func WrapUntrustedContent(content, source string, metadata map[string]string) string

// StripUntrustedTags(content) — removes the boundary markers (and escapes
// any residual open/close-tag spelling), for display paths.
func StripUntrustedTags(content string) string
```

## Flow

```
tool result / fetched content (untrusted, Step.IsUntrusted)
  → WrapUntrustedContent(content, source, metadata)   [call sites: fl1nt
    memory/context.go buildToolMsg; hosts wrap their own sources]
  → model reads bounded data; instruction-like text inside stays data
  → display paths: StripUntrustedTags
```

## Invariants

- Wrapping escapes open/close tag spellings inside both the content and the metadata values, so a payload can never forge, terminate, or nest its own boundary.
- The boundary is the ONLY delimiting mechanism — no heuristics about what counts as an instruction.
- Stripping escapes residual tag spellings rather than deleting surrounding text; case-insensitive tag matching.
- The package is pure string surgery: stdlib only, no I/O, no policy decisions.
- Enforcement position is the CALLER's: hosts and engines decide where wrapping applies (the migration invariant of c0wrk ADR-140 — a mechanism may change its import-path address, never its enforcement position or strength).

## Configuration

None.

## Extension Points

- New metadata keys ride the existing `metadata map[string]string` (all values escaped); no format change.
- A host wanting a different display form composes `StripUntrustedTags` with its own rendering.

## Related Specs

- [memory/README.md](memory/README.md) - `buildToolMsg` applies the wrap to untrusted tool results (the main in-module call site)
- sp4rk [architecture/security-model.md](https://github.com/v0lka/sp4rk/blob/main/specs/architecture/security-model.md) - the engine-side policy model this primitive serves (sp4rk canon)
- c0wrk [ADR-140](https://github.com/v0lka/c0wrk/blob/main/specs/decisions/140-fl1nt-extraction.md) - the extraction record and the "security does not drop" wave criterion
- [safeio.md](safeio.md), [pathutil.md](pathutil.md), [sysproc.md](sysproc.md) - the rest of the security floor (hardened I/O, containment, process control)
