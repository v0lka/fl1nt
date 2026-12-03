# AGENTS.md

Guidance for coding agents working on **fl1nt** — a standalone Go library of low-level primitives for LLM/agent loops and for the security floor those loops stand on. fl1nt is the leaf of the v0lka agent stack: [sp4rk](https://github.com/v0lka/sp4rk) (the agent engine) and [c0wrk](https://github.com/v0lka/c0wrk) (the desktop host) both import it directly; fl1nt imports neither, ever.

## Security Policy

This project maintains a security policy in [SECURITY.md](./SECURITY.md).
All AI coding agents MUST read and follow SECURITY.md before making changes.
It carries the threat model sketch, the hard constraints (fail-closed defaults, bounded operations, no unreviewed dependencies), and the rules that apply to security-relevant primitives. A code contribution that violates SECURITY.md is rejected.

## Specifications

Formal design specifications live in [`specs/`](specs/) — see [`specs/INDEX.md`](specs/INDEX.md) for navigation and [`specs/META.md`](specs/META.md) for formats and update rules. The spec set is the canonical documentation of every primitive domain (the sp4rk copies of the transferred specs are historical origin there). Before making structural changes, read the relevant spec; before creating or updating one, follow META.md. ADRs for fl1nt-internal decisions live in `specs/decisions/` (numbering starts at `001` there); cross-repository decisions (the extraction program, the descend waves, the spec split, the go.work cycle) live in c0wrk's `specs/decisions/` — c0wrk ADR-140 is the record that created this repository.

## Project shape

- Single Go module: `github.com/v0lka/fl1nt` (this directory). Go `1.27.4` (see `go.mod`). The `go` directive in `go.mod` and the `go-version` pins in `.github/workflows/ci.yml` must stay in lockstep: CI builds with exactly this toolchain — bump both together whenever Go ships a security patch, or local and CI results drift apart.
- **This is a library, not an application.** Every exported symbol is public API consumed by downstream repositories — exported symbols exercised only by tests in this repo are NOT dead code (tests stand in for real consumers).
- **Dependency floor — the defining constraint.** fl1nt depends on the Go standard library only; a third-party dependency is a deliberate, reviewed, pinned decision (record it in an ADR). fl1nt MUST NOT import `github.com/v0lka/sp4rk`, `github.com/v0lka/flowsh`, or `github.com/v0lka/c0wrk` — a change that adds such an import is wrong by construction (see c0wrk ADR-140). Consumers import fl1nt packages directly; never add re-export/alias layers.
- **No `go.work` in this repository.** The local workspace that wires fl1nt into cross-repo development cycles lives at the c0wrk repo root and is gitignored there (c0wrk ADR-031, extended by ADR-140). fl1nt's own checkout always builds standalone: `GOWORK=off go build ./...` must stay green.
- Package layout: leaf packages only (`pathutil`-style single-purpose packages). No package here may depend on a sibling concept like a router, registry, session, or provider client — that material belongs in sp4rk.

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
- **Linters enabled** (`.golangci.yml`, identical to sp4rk's): `errcheck` (incl. type assertions), `govet`, `staticcheck`, `ineffassign`, `unused`, `errorlint`, `nilerr`, `gocritic` (diagnostic+performance+style, except `hugeParam`/`rangeValCopy`), `revive` (incl. `exported` and `var-naming` — keep exported identifiers and naming idiomatic), `unconvert`, `wastedassign`, `copyloopvar`, `durationcheck`, `whitespace`, `noctx`, `bodyclose`, `sqlclosecheck`, `perfsprint`, `prealloc`.
- **Security-relevant primitives**: fail-closed defaults, bounds on every untrusted-input operation, tests mandatory in the same change, and no observable behavior change without an ADR/spec update (c0wrk ADR-140's "security does not drop" criterion).
- **Cross-repo waves**: when migrating a package from sp4rk, move code AND tests together, keep sp4rk's public API source-compatible through a temporary re-export if needed, and verify the sp4rk + c0wrk suites stay green before declaring the wave complete.
- Run `make lint` and `make test` before declaring any task done.
