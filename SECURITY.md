# Security Policy

fl1nt hosts the security floor of the v0lka agent stack: the low-level primitives (path containment, hardened I/O, process containment, untrusted-content wrapping) that sp4rk's engine and c0wrk's tool gates stand on. This document is the bootstrap skeleton of the repository's security policy; it grows with the first migrated packages.

## Scope

- **In scope**: every fl1nt package that sits on a path handling untrusted content — model output, tool results, workspace files, MCP payloads — or that enforces a containment/safety boundary.
- **Out of scope**: policy orchestration (group policies, judge funnels, autonomy modes) — owned by sp4rk and c0wrk; fl1nt only supplies the deterministic algorithms beneath them.

## Threat model (sketch)

| Class | Examples | Standing assumption |
| --- | --- | --- |
| Untrusted | LLM/model output, tool results, workspace files, MCP content, any path or string derived from them | Validated, bounded, never executed or resolved implicitly |
| Trusted | operator config, session roots as configured by the operator | Containment still verified defensively (defense in depth) |

The core invariant: **a fl1nt primitive called with untrusted input either returns a bounded, correct result or an error — it never panics, hangs, blocks unboundedly, or "does its best" past a limit.**

## Hard constraints for code changes (binding for AI agents)

1. **Fail-closed.** Unknown, invalid, oversized or ambiguous input is an error, never a best-effort guess. A missing value never degrades to a permissive default.
2. **Bounded.** Every operation over untrusted data (reads, decodes, expansions, traversals) carries an explicit bound. No bound → no merge.
3. **No unreviewed dependencies.** Standard library only; each third-party addition is a deliberate, pinned, CVE-reviewed decision recorded in an ADR. This is the repository's defining constraint (c0wrk ADR-140: "no sp4rk dependencies", "security does not drop").
4. **Containment is never weakened for usability.** A false positive is a bug to fix with a stricter-correct algorithm; removing or loosening a containment check to unblock a workflow is a security regression and requires its own ADR.
5. **Tests ride with the code.** A security-relevant primitive lands together with its tests (adversarial cases included); behavior changes update the spec in the same change.
6. **No dynamic evaluation.** No `exec`/`eval`-shaped constructs over untrusted strings; no shell invocation from primitive code.

## Reporting a vulnerability

This repository is a private part of the v0lka agent stack. Report suspected vulnerabilities through the owner's private channel (GitHub security advisory on the repository once it is public, or direct contact). Do not open public issues for suspected vulnerabilities.
