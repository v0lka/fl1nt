# AGENTS.md

Guidance for coding agents working on **fl1nt** — a standalone Go library of low-level primitives for LLM/agent loops and for the security floor those loops stand on. fl1nt is a leaf: downstream codebases import it directly, it imports none of them, ever.

## Security Policy

This project maintains a security policy in [SECURITY.md](./SECURITY.md).
All AI coding agents MUST read and follow SECURITY.md before making changes.
It carries the threat model sketch, the hard constraints (fail-closed defaults, bounded operations, no unreviewed dependencies), and the rules that apply to security-relevant primitives. A code contribution that violates SECURITY.md is rejected.

## Specifications

Formal design specifications live in [`specs/`](specs/) — see [`specs/INDEX.md`](specs/INDEX.md) for navigation and [`specs/META.md`](specs/META.md) for formats and update rules. The spec set here is the canonical documentation of every primitive domain. Before making structural changes, read the relevant spec; before creating or updating one, follow META.md. Decisions that shape a primitive are recorded in [`specs/decisions/`](specs/decisions/) (numbering starts at `001`) and argued against in this repository; a spec never has to reach into another repository's decision log to justify local behavior. The boundary rules that govern this repository are [decision 001](specs/decisions/001-consumer-agnostic-boundary.md).

## Project shape

- Single Go module: `github.com/v0lka/fl1nt` (this directory). Go `1.27.4` (see `go.mod`). The `go` directive in `go.mod` and the `go-version` pins in `.github/workflows/ci.yml` must stay in lockstep: CI builds with exactly this toolchain — bump both together whenever Go ships a security patch, or local and CI results drift apart.
- **This is a library, not an application.** Every exported symbol is public API consumed by downstream repositories — exported symbols exercised only by tests in this repo are NOT dead code (tests stand in for real consumers).
- **Dependency floor — the defining constraint.** fl1nt depends on the Go standard library plus deliberately reviewed, pinned third-party dependencies; each addition is a reviewed decision recorded in [`specs/decisions/`](specs/decisions/). fl1nt MUST NOT depend on a module that consumes it — no edge from this module to a downstream application, agent engine or host module ever enters `go.mod` — a change that adds one is wrong by construction. Consumers import fl1nt packages directly; never add re-export/alias layers.
- **No `go.work` in this repository.** A local workspace file that wires this checkout into a multi-repository cycle belongs to that cycle's root checkout and is gitignored there; it is never committed to, nor present in, this repository. fl1nt's own checkout always builds standalone: `GOWORK=off go build ./...` must stay green.
- Package layout: leaf packages only (`pathutil`-style single-purpose packages). No package here may depend on a sibling concept like a router, registry, session, or provider client — that material belongs in an engine.

## Commands

Use the Makefile (or run the Go tooling directly from the module root):

- `make build` — `go build ./...`
- `make test` — `go test ./...`
- `make lint` — `golangci-lint run` (config `.golangci.yml`, v2 schema)
- Single test: `go test ./pathutil -run TestIsWithinPath -v`. Tests are in-package (`package pathutil`, not `pathutil_test`).
- `go vet ./...` and `gofmt -l .` are the baseline gates `make lint` does not cover; run both before declaring done.

## Conventions & gotchas

- **Logging**: `log/slog` everywhere. Pass `*slog.Logger` through constructors; never use a global `slog`.
- **Errors**: `errorlint` + `perfsprint` are on. Wrap with `%w`, use `errors.Is/As`, never `fmt.Errorf` where `errors.New` suffices, never `fmt.Sprintf("%s", s)`.
- **Linters enabled** (`.golangci.yml`, v2 schema): `errcheck` (incl. type assertions), `govet`, `staticcheck`, `ineffassign`, `unused`, `errorlint`, `nilerr`, `gocritic` (diagnostic+performance+style, except `hugeParam`/`rangeValCopy`), `revive` (incl. `exported` and `var-naming` — keep exported identifiers and naming idiomatic), `unconvert`, `wastedassign`, `copyloopvar`, `durationcheck`, `whitespace`, `noctx`, `bodyclose`, `sqlclosecheck`, `perfsprint`, `prealloc`.
- **Security-relevant primitives**: fail-closed defaults, bounds on every untrusted-input operation, tests mandatory in the same change, and no observable behavior change without an ADR/spec update — the "security does not drop" criterion in [SECURITY.md](./SECURITY.md).
- **Migration waves**: when a package arrives from another repository, move code AND tests together, keep the source repository's public API source-compatible through a temporary re-export if needed, and verify that every affected repository's suite stays green before declaring the wave complete.
- Run `make lint` and `make test` before declaring any task done.
