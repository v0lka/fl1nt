# fl1nt

> [!WARNING]
> **Early Alpha Stage** — This project is under active development and not yet stable.
> Features, APIs, and internal parts may change without notice.
> Use at your own risk. Do not rely on it for production or critical workflows.

A standalone Go library of **low-level primitives for LLM and agent loops** and for the **security floor** those loops stand on. fl1nt is the leaf of the v0lka agent stack: the agent engine ([sp4rk](https://github.com/v0lka/sp4rk)) and the desktop host ([c0wrk](https://github.com/v0lka/c0wrk)) both import it directly — fl1nt itself imports neither, and depends only on the Go standard library (plus deliberately reviewed, pinned third-party dependencies).

## Mission

- **LLM / agent-loop primitives** — the small, well-tested building blocks agent loops keep re-inventing: response parsing and structured-output extraction, token and string math, prompt assembly helpers. Anything that knows about *models as text*, never about providers, registries or orchestration.
- **Security primitives** — the fail-closed algorithms agent tooling stands on: path containment and resolution, symlink-refusing hardened I/O, bounded reads, process containment, untrusted-content wrapping.

Nothing in fl1nt knows it is being used by an agent. If a package needs a router, a tool registry, a session, or a provider client, it is engine material and belongs in sp4rk, not here.

## Status

The primitive set is in place: the agent-loop types, LLM providers, tools (registry, builtins, MCP gateway, websearch), memory/compaction, oneshot, skills, agents, prompt building, and the leaf libraries (`pathutil`, `safeio`, `strutil`, `sysproc`, `appendcodec`, `ignore`, `security`, `prompt`) arrived from sp4rk through reviewed **strangler waves** (release window №1); c0wrk's transport primitives — `llmbudget`, `llmtls`, `proxy` — **descended** in release window №2 (c0wrk ADR-140 §7); the spec split completed in release window №3 — the canonical specs for every primitive domain live in [specs/](specs/) (c0wrk ADR-140 §8). Every wave moved code and tests together, with the combined suites kept green through every step (c0wrk ADR-140, "fl1nt extraction").

Two standing criteria gate every wave:

- **No sp4rk dependencies** — `GOWORK=off go build ./...` stays green in this checkout and no `github.com/v0lka/{sp4rk,flowsh,c0wrk}` edge ever appears in `go.mod`.
- **Security does not drop** — security-relevant primitives migrate with their tests and their fail-closed semantics preserved verbatim.

## Development

- Go `1.27.4` (see `go.mod`). The `go` directive and the `go-version` pins in `.github/workflows/ci.yml` must stay in lockstep.
- `make build` — build every package
- `make test` — run the test suite
- `make lint` — golangci-lint (config in `.golangci.yml`, v2 schema)
- CI (`.github/workflows/ci.yml`) runs lint + test + build on linux, macOS and Windows

Code agent guidance lives in [AGENTS.md](AGENTS.md). Formal specifications live in [specs/](specs/) — start at [specs/INDEX.md](specs/INDEX.md). The security policy lives in [SECURITY.md](SECURITY.md).

## Cross-repo development cycle

fl1nt participates in the c0wrk-root local workspace during cross-repo development cycles: the gitignored `c0wrk/go.work` lists this checkout alongside sp4rk and flowsh, while every `go.mod` still pins published commits as the source of truth (c0wrk ADR-031, extended by ADR-140). A `go.work` file must never exist in this repository. The publishing order at the release point is **fl1nt → sp4rk → c0wrk**: sp4rk's pin advance consumes the fresh fl1nt, and c0wrk's consumes the fresh sp4rk. Descend waves (c0wrk → fl1nt) shorten the chain to **fl1nt → c0wrk** — sp4rk may adopt the descended packages, but is never obliged to.
