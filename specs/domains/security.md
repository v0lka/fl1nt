# Security Floor: Untrusted-Content Wrapping

## Purpose

Wraps untrusted content (tool results, fetched pages, file bodies, any data that crossed a trust boundary) in an explicit `<untrusted-content>` boundary before it reaches the model, so instruction-like text inside the boundary is visually and semantically marked as data. The primitive is pure string surgery — no policy, no judging, no I/O.

## Key Files

- `security/wrap.go` - the entire exported surface: `UntrustedTag`, `WrapUntrustedContent`, `StripUntrustedTags`

## Core Types

```go
// The boundary tag. Content is wrapped as
// <untrusted-content source="..." key="value" ...>
// ...content...
// </untrusted-content>
// The sanitized content sits on its own line, and only metadata keys that are
// valid XML attribute names are emitted as attributes.
const UntrustedTag = "untrusted-content"

// WrapUntrustedContent(content, source, metadata) — wraps, escaping any
// tag-like spelling already present in content or metadata so a payload can
// never forge or terminate the boundary itself.
func WrapUntrustedContent(content, source string, metadata map[string]string) string

// StripUntrustedTags(content) — neutralises the boundary markers (and any
// residual open/close-tag spelling) for display paths by replacing the leading
// '<' of every literal <untrusted-content …> / </untrusted-content …> spelling
// with "&lt;"; the rest of the tag text is preserved verbatim (nothing is
// removed, and no other escaping is applied).
func StripUntrustedTags(content string) string
```

## Flow

```
tool result / fetched content (untrusted, Step.IsUntrusted)
  → WrapUntrustedContent(content, source, metadata)   [in-module call sites:
    memory/context.go buildToolMsg (the main one), memory/compaction_hierarchy.go,
    memory/compaction_summary.go, llm.ToolImageLabelText; the embedding host
    wraps the sources it owns]
  → model reads bounded data; instruction-like text inside stays data
  → display paths: StripUntrustedTags
```

## Invariants

- Wrapping escapes open/close tag spellings inside both the content and the metadata values, so a payload can never forge, terminate, or nest its own boundary.
- A metadata key is emitted only when it matches `^[A-Za-z][A-Za-z0-9_-]*$`; every other key is silently dropped rather than escaped, so a key can never break out of the attribute list.
- The boundary is the ONLY delimiting mechanism — no heuristics about what counts as an instruction.
- Stripping escapes residual tag spellings rather than deleting surrounding text; case-insensitive tag matching.
- The package is pure string surgery: stdlib only, no I/O, no policy decisions.
- Enforcement position is the CALLER's: the embedding host and its consumers decide where wrapping applies (a mechanism may change its import-path address, never its enforcement position or strength).

## Configuration

| Parameter | Default / behavior |
| --------- | ------------------ |
| `metadata` keys | must match `^[A-Za-z][A-Za-z0-9_-]*$` to become XML attributes; any other key is silently dropped |
| `metadata` values | XML-escaped (`&`, `<`, `>`, `"`) exactly like `source`; attributes are emitted in sorted key order |
| `source` | always emitted, escaped; the producing tool or host label |

## Extension Points

- New metadata keys ride the existing `metadata map[string]string` — any name matching `^[A-Za-z][A-Za-z0-9_-]*$` becomes an attribute, values are escaped, and the format does not change.
- A host wanting a different display form composes `StripUntrustedTags` with its own rendering.

## Related Specs

- [memory/README.md](memory/README.md) - `buildToolMsg` applies the wrap to untrusted tool results (the main in-module call site)
- [safeio.md](safeio.md), [pathutil.md](pathutil.md), [sysproc.md](sysproc.md) - the rest of the security floor (hardened I/O, containment, process control)
