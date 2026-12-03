# fl1nt

> [!WARNING]
> **Early Alpha Stage** — This project is under active development and not yet stable.
> Features, APIs, and internal parts may change without notice.
> Use at your own risk. Do not rely on it for production or critical workflows.

A standalone Go library of **low-level primitives for LLM and agent loops** and for the **security floor** those loops stand on. fl1nt sits at the bottom of a multi-repository dependency chain: downstream codebases import it directly, it imports none of them, and it depends on the Go standard library plus deliberately reviewed, pinned third-party dependencies.

## Mission

- **LLM / agent-loop primitives** — the small, well-tested building blocks agent loops keep re-inventing: response parsing and structured-output extraction, token and string math, prompt assembly helpers. Anything that knows about *models as text*, never about providers, registries or orchestration.
- **Security primitives** — the fail-closed algorithms agent tooling stands on: path containment and resolution, symlink-refusing hardened I/O, bounded reads, process containment, untrusted-content wrapping.

Nothing in fl1nt knows it is being used by an agent. If a package needs a router, a tool registry, a session, or a provider client, it is engine material and belongs in an engine, not here.

## Status

The primitive set is in place: the agent-loop types, LLM providers, tools (registry, builtins, MCP gateway, websearch), memory/compaction, oneshot, skills, agents, prompt building, and the leaf libraries (`pathutil`, `safeio`, `strutil`, `sysproc`, `appendcodec`, `ignore`, `security`, `prompt`), followed by the transport primitives (`llmbudget`, `llmtls`, `proxy`). Packages arrived through reviewed migration **waves**, each moving code and tests together with the combined suite kept green through every step; the canonical specs for every primitive domain live in [specs/](specs/).

Two standing criteria gate every change:

- **Dependency floor** — the Go standard library plus deliberately reviewed, pinned third-party dependencies. fl1nt never depends on a module that consumes it: no edge from this module to a downstream application, agent engine or host. `GOWORK=off go build ./...` stays green in this checkout.
- **Security does not drop** — security-relevant primitives migrate with their tests and their fail-closed semantics preserved verbatim.

## Development

- Go `1.27.4` (see `go.mod`). The `go` directive and the `go-version` pins in `.github/workflows/ci.yml` must stay in lockstep.
- `make build` — build every package
- `make test` — run the test suite
- `make lint` — golangci-lint (config in `.golangci.yml`, v2 schema)
- CI (`.github/workflows/ci.yml`) runs lint + test + build on linux, macOS and Windows

Code agent guidance lives in [AGENTS.md](AGENTS.md). Formal specifications live in [specs/](specs/) — start at [specs/INDEX.md](specs/INDEX.md). The security policy lives in [SECURITY.md](SECURITY.md).

## Cross-repository development workspace

Cross-repository development cycles run in a local workspace owned by the cycle, not by this repository: the gitignored `go.work` that wires several checkouts together sits at that cycle's root checkout, while every `go.mod` still pins published commits as the source of truth. A `go.work` file must never exist in this repository — the checkout here always builds standalone. Rationale in [specs/decisions/001](specs/decisions/001-consumer-agnostic-boundary.md).
