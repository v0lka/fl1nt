# Security Floor: Untrusted-Content Wrapping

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
- Enforcement position is the CALLER's: hosts and engines decide where wrapping applies (a mechanism may change its import-path address, never its enforcement position or strength).

## Configuration

None.

## Extension Points

- New metadata keys ride the existing `metadata map[string]string` (all values escaped); no format change.
- A host wanting a different display form composes `StripUntrustedTags` with its own rendering.

## Related Specs

- [memory/README.md](memory/README.md) - `buildToolMsg` applies the wrap to untrusted tool results (the main in-module call site)
- [safeio.md](safeio.md), [pathutil.md](pathutil.md), [sysproc.md](sysproc.md) - the rest of the security floor (hardened I/O, containment, process control)
