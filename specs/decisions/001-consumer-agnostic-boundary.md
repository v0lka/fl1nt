# ADR-001: Consumer-agnostic boundary

## Status

Accepted

## Context

fl1nt is a leaf library: its packages are imported directly by more than one downstream codebase, and those codebases change on their own schedules. The primitives here were extracted from a consumer codebase, so much of their inherited vocabulary — prose, identifiers, wire-visible constants, test fixtures — named the application they came from.

That vocabulary is a boundary leak. A library whose exported surface names one consumer makes every consumer-specific rename a breaking change in the library, forces a second consumer to read documentation written for the first, and invites the reverse dependency the leaf rule exists to prevent. A consumer name in a schema tag or a JSON key is worse than one in a comment: it is compiled into a wire contract that downstream code persists and compares.

Three structural obligations are easy to state and easy to lose while moving code across repositories: the module stays at the bottom of the import graph, every checkout builds standalone, and the rationale for a primitive is documented where the primitive lives.

## Decision

1. **No consumer is named in this repository's specs or library code.** Prose, exported and unexported identifiers, JSON keys and tags, error strings, log messages and test data describe behavior and roles — "the host", "the embedding host", "the caller", "the provider" — never a specific downstream application. Vocabulary that appears on the wire is qualified by this repository's own name (see [decision 002](./002-shell-analysis-digest-contract.md)).
2. **Tests stand in for consumers.** Downstream repositories are the real consumers of the exported surface, so tests exercise exported behavior with neutral data. A consumer's config keys, directory layout or product names never appear as fixtures: a fixture naming a consumer turns the test suite into a proxy for that consumer's release schedule.
3. **The dependency floor is a graph property, not a list of module names.** fl1nt depends on the Go standard library plus deliberately reviewed, pinned third-party dependencies, each recorded in its own ADR. It never depends on an application, agent-engine or host module — that is, on any module that consumes it. The rule is enforced on the import graph (no edge from this module to an application module) and exercised by the standalone build, rather than by inlining a deny-list of module paths that the next rename would invalidate.
4. **The cross-repository development workspace lives outside this repository.** A local workspace file that wires this checkout into a multi-repository cycle belongs to that cycle's root checkout and is gitignored here; `go.work` is never committed to, nor present in, this repository. Every checkout builds standalone: `GOWORK=off go build ./...` stays green.
5. **Rationale is recorded here.** A decision that shapes a primitive is documented in `specs/decisions/` in this repository, in the format of [META.md](../META.md). A spec never has to reach into another repository's decision log to justify local behavior, and a behavior change is argued against a record that lives next to the code.

## Consequences

- The exported surface and every spec describe roles, so any downstream consumer can adopt a package without inheriting another product's terminology.
- Wire-visible constants change only with a deliberate version bump, because they are public contract (see [decision 002](./002-shell-analysis-digest-contract.md)).
- The repository stays a leaf: no consumer concept (router loop, session, host configuration) enters a primitive, and no re-export or alias module is ever needed to bridge to a consumer.
- The standalone build becomes the acceptance test of the boundary: a dependency on an application module breaks `GOWORK=off go build ./...` immediately.
- Review must reject a consumer name in a new identifier, fixture or spec sentence even when it appears only in a comment — the naming rule is part of the leaf/security rule, not a style preference.
- Cost: prose reads slightly more abstract ("the host" rather than the actual product), and error messages name a role rather than a product, so a newcomer learns who "the host" is from this ADR.

## Alternatives Considered

- **Keep the inherited vocabulary.** Rejected: it makes one consumer's product name load-bearing in the exported identifiers and wire tags of a shared leaf, so every consumer-side rename becomes a breaking change here and the library reads as an internal component of that consumer.
- **Neutral identifiers, consumer names allowed in prose.** Rejected as half a rule: prose is what an agent or a new maintainer copies into the next identifier, so a prose leak is how an identifier leak starts. One rule with no exceptions is enforceable in review.
- **Enumerate forbidden module paths in CI.** Rejected: a deny-list is exactly the vocabulary this ADR removes, and it silently permits every module that is renamed or added later. "Never depends on an application module" is the durable form of the constraint.
- **Keep a workspace file in this repository for convenience.** Rejected: it makes the checkout non-standalone, resolves sibling modules by local path in CI and in a consumer's build, and turns a development-cycle convenience into a property of the published module.

## Related

- [META.md](../META.md) — the spec formats and update protocol this boundary is documented under
- [decision 002](./002-shell-analysis-digest-contract.md) — the first wire-visible tag qualified by this repository's name
- [../SECURITY.md](../../SECURITY.md) — the dependency floor as a hard constraint
