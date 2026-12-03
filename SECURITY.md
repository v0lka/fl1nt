# Security Policy

fl1nt hosts a security floor: the low-level primitives (path containment, hardened I/O, process containment, untrusted-content wrapping) that LLM and agent engines stand on. The resident set is documented in [specs/](specs/) — the security-relevant domains are [pathutil](specs/domains/pathutil.md), [safeio](specs/domains/safeio.md), [sysproc](specs/domains/sysproc.md), [security](specs/domains/security.md) (untrusted-content wrapping), [tool-system](specs/domains/tool-system/README.md) (input validation, symlink detection, shell analysis), and the transport pins ([llmtls](specs/domains/llmtls.md), [proxy](specs/domains/proxy.md)).

## Scope

- **In scope**: every fl1nt package that sits on a path handling untrusted content — model output, tool results, workspace files, MCP payloads — or that enforces a containment/safety boundary (the list above; see [specs/INDEX.md](specs/INDEX.md) for the full set).
- **Out of scope**: policy orchestration (group policies, judge funnels, autonomy modes) — owned by the engines and hosts that consume this library, each of which documents its own security model. fl1nt only supplies the deterministic algorithms beneath them.

## Threat model (sketch)

| Class | Examples | Standing assumption |
| --- | --- | --- |
| Untrusted | LLM/model output, tool results, workspace files, MCP content, any path or string derived from them | Validated, bounded, never executed or resolved implicitly |
| Trusted | operator config, session roots as configured by the operator | Containment still verified defensively (defense in depth) |

The core invariant: **a fl1nt primitive called with untrusted input either returns a bounded, correct result or an error — it never panics, hangs, blocks unboundedly, or "does its best" past a limit.**

## Hard constraints for code changes (binding for AI agents)

1. **Fail-closed.** Unknown, invalid, oversized or ambiguous input is an error, never a best-effort guess. A missing value never degrades to a permissive default.
2. **Bounded.** Every operation over untrusted data (reads, decodes, expansions, traversals) carries an explicit bound. No bound → no merge.
3. **No unreviewed dependencies.** The Go standard library plus deliberately reviewed, pinned third-party dependencies; each addition is a deliberate, pinned, CVE-reviewed decision recorded in an ADR under [`specs/decisions/`](specs/decisions/). This is the repository's defining constraint — see [decision 001](specs/decisions/001-consumer-agnostic-boundary.md) on the dependency floor: this module never depends on a module that consumes it.
4. **Containment is never weakened for usability.** A false positive is a bug to fix with a stricter-correct algorithm; removing or loosening a containment check to unblock a workflow is a security regression and requires its own ADR.
5. **Tests ride with the code.** A security-relevant primitive lands together with its tests (adversarial cases included); behavior changes update the spec in the same change.
6. **No dynamic evaluation.** No `exec`/`eval`-shaped constructs over untrusted strings; no shell invocation from primitive code.

## Reporting a vulnerability

This repository is a private repository. Report suspected vulnerabilities through the owner's private channel (GitHub security advisory on the repository once it is public, or direct contact). Do not open public issues for suspected vulnerabilities.
