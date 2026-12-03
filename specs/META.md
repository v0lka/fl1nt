# Specification System

This document defines the format, rules, and procedures for creating and maintaining project specifications. It is the source of truth for how specs are structured. The rules are self-contained: a spec, an ADR or a validation step is judged against this document alone, never against another repository's conventions.

## Purpose

Specifications provide AI coding agents with deterministic context about system behavior, interfaces, and architectural decisions. They enable agents to make safe, informed changes without extensive codebase exploration.

## Principles

1. **Self-standing documents** — specs are NOT generated from code. They describe intended behavior; a discrepancy between spec and code indicates a bug in the code (or a spec that needs updating).
2. **Agent-optimized** — predictable structure, explicit cross-references, no filler prose. Every section has a purpose.
3. **Living documents** — updated by agents on user request. Never silently drifting.
4. **Domain-based** — organized by conceptual domains, NOT by file/directory structure.
5. **Contracts are first-class** — cross-boundary interfaces deserve their own documents.
6. **Full-scope passes** — a declared cleanup or remediation pass covers its entire declared scope; a sweep over a subset is a spot-fix and is never billed as a pass.

## File Organization

```
specs/
├── META.md                         this file
├── INDEX.md                        navigation: task -> spec file(s)
│
├── architecture/                   system-level (layers, flows, security)
│
├── domains/                        by conceptual domain (NOT file structure)
│   └── <name>/                     (README.md = domain overview / entry point)
│
├── contracts/                      interfaces between packages/repos
│
└── decisions/                      Architecture Decision Records (NNN-slug.md; full list in INDEX.md)
```

Directories under `specs/` are created by the first spec that needs them (`architecture/` exists only once an architecture spec does). Directories are never pre-created empty.

## Naming Conventions

- Files: `kebab-case.md`
- Directories within `domains/`: created when a domain requires multiple files
- `README.md` inside a domain directory: overview and entry point for that domain
- `_template.md` prefix: template files (not actual specs)
- ADR files: `NNN-slug.md` (three-digit number, kebab-case slug)

## Document Formats

### Domain README (`domains/*/README.md` or `domains/*.md`)

Required sections in order. A spec may insert additional topic-specific sections between them; the required sections keep their relative order.

```markdown
# [Domain Name]

## Purpose

1-3 sentences. What this domain does in the system.

## Key Files

- `path/from/repo/root/file.go` - role description

## Core Types

Key type definitions (Go code blocks) with brief explanations.

## Flow

ASCII diagram or numbered sequence showing the primary happy path.

## Invariants

Bullet list of properties that ALWAYS hold. Use affirmative phrasing.

## Configuration

Key parameters with defaults and valid values (if the domain has any).

## Extension Points

How to add new behavior without breaking existing functionality.

## Related Specs

- [link](relative/path.md) - context of relationship
```

### Domain Detail (`domains/*/<name>.md`)

For individual components within a domain. A single-component domain documented as one file (`domains/<name>.md`) may use either this template or the Domain README template; this repository uses both forms (the Domain Detail form for `appendcodec`, `ignore`, `pathutil` and `sysproc`, the Domain README form for the others).

```markdown
# [Component Name]

## Role

1 sentence: what this component does within its domain.

## Key Files

- `path/to/file.go` - description

## Behavior

Detailed description. May include:

- State machines (ASCII)
- Decision tables
- Pseudocode
- Sequence diagrams

## Error Handling

How this component handles and propagates errors.

## Invariants

Properties that always hold for this component.

## Related Specs

- [link](relative/path.md) - relationship context
```

### Contract (`contracts/*.md`)

```markdown
# Contract: [Topic]

## Boundary Rule

One sentence: direction of dependency and what is NOT allowed.

## Interfaces

| Interface / Type | Package | Implemented / Consumed By | Purpose |
| ---------------- | ------- | ------------------------- | ------- |

## Initialization

How components are wired together.

## Data Flow Across Boundary

What data crosses the boundary, in what form, in which direction.

## Error Propagation

Rules for wrapping/transforming errors at this boundary.

## Breaking Change Checklist

If you change X, you MUST also update Y.
```

### Architecture (`architecture/*.md`)

```markdown
# [Topic]

## Context

Why this architectural aspect matters.

## [Main Content]

Diagrams, rules, descriptions. Structure varies by topic.

## Invariants

Architectural rules that must never be violated.

## Anti-Patterns

What NOT to do, with brief explanation of why.

## Related Specs

- [link](relative/path.md) - relationship context
```

### ADR (`decisions/NNN-slug.md`)

```markdown
# ADR-NNN: [Title]

## Status

Accepted | Superseded by [NNN](./NNN-slug.md) | Superseded (no successor ADR — the decision was reversed by code drift and recorded in place)

## Context

The problem or question that required a decision.

## Decision

What was decided.

## Consequences

Positive and negative impacts on the codebase.

## Alternatives Considered

What was evaluated and why it was rejected.
```

`## Alternatives Considered` is mandatory for every ADR created from this template.

Optional trailing sections follow `## Alternatives Considered` in this order:

- `## Related` — the ADRs, specs and code this record interacts with.
- `## Amendment (<scope>)` / `## Corrigendum (<date>)` — a dated, scoped correction or extension of the decision above. It states what changed and from when, and leaves the original Context and Decision prose intact.
- `## Historical Note` — a dated record of the successor state for a path, identifier, or enumerated set named above that has since been renamed, moved, removed, or extended. It states the current location or membership only — it never restates or revises the decision.

## Cross-References

- Always use relative paths, resolved from the file that contains the link (standard markdown link resolution), e.g. `memory/README.md` inside `domains/agent.md`, `../contracts/tools.md` inside `domains/tool-system/builtins.md`
- Format: `[display text](relative/path.md)`
- For section references: `[display text](relative/path.md#section-name)` when the target is another file, or `[display text](#section-name)` for a section in the same file (lowercase, hyphens)
- When referencing source code: backtick path from repo root, e.g. `pathutil/pathutil.go`
- When referencing another repository's spec: name it by its role in this library's story and link to its canonical location — never copy it here, and never make a spec's rule depend on that document's wording
- **No line numbers** in code references. File paths combined with identifiers provide sufficient specificity; line numbers drift with every change.

## Update Protocol

### When to update specs

- After any change that alters documented behavior
- After adding/removing/renaming interfaces that appear in a contract
- After changing architectural boundaries or invariants
- After making a new architectural decision (create ADR)

### How to update

1. Read the current spec fully before modifying
2. Preserve the document format (sections, ordering) defined in this META.md
3. Update cross-references if file paths changed
4. After adding or removing a spec file, update `INDEX.md`
5. ADRs with `Status: Accepted` are immutable once committed to the repository; an uncommitted accepted ADR is an editable draft, and a committed one is superseded by a new ADR. Besides the `Status` line, the only permitted edits are the appended trailing sections this document already allows — **Historical Note** (a dated record of the successor state for a path, identifier, or enumerated set named above) and **Amendment**/**Corrigendum** (a dated, scoped correction or extension). None of them rewords `Context`, `Decision`, `Consequences` or `Alternatives Considered`, and none changes what was decided

### Validation checklist

- [ ] All sections from the template are present
- [ ] Cross-references point to existing files
- [ ] Code paths in Key Files are accurate
- [ ] Invariants are stated affirmatively
- [ ] INDEX.md reflects the current file set
