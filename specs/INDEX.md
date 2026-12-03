# Specs Index

> fl1nt is in bootstrap. The spec system exists from day one (formats and rules in [META.md](META.md), mirroring c0wrk's), but no domain/contract/decision documents exist yet — they are created by the first change that needs one. The repository's creation and the extraction program it serves are recorded in c0wrk's ADR-140 ("fl1nt extraction", in the c0wrk repository's `specs/decisions/`).

> **Read before writing any code:** [AGENTS.md](../AGENTS.md) (project shape, dependency floor, commands, conventions) and [SECURITY.md](../SECURITY.md) (threat model sketch and hard constraints).

## Navigation by Task

| If your task involves...                                  | Read these specs                                                                 |
| --------------------------------------------------------- | -------------------------------------------------------------------------------- |
| Writing or editing code (conventions, dependency floor)   | [../AGENTS.md](../AGENTS.md), [../SECURITY.md](../SECURITY.md)                   |
| Spec formats, update protocol, ADR creation               | [META.md](META.md)                                                                |
| Security posture of a primitive                           | [../SECURITY.md](../SECURITY.md)                                                  |
| The extraction program / cross-repo go.work cycle         | c0wrk ADR-140 and ADR-031 (c0wrk repository, `specs/decisions/`)                  |
| Adding a first domain spec                                | [META.md](META.md) (Domain README / Domain Detail formats), then create the file and list it here |

## Directory Listing

```
specs/
├── META.md
└── INDEX.md        (this file)
```

## Decisions

None yet. ADR numbering starts at `001` in this repository; cross-repository decisions (the extraction waves, the go.work cycle) are recorded in c0wrk's `specs/decisions/` (see ADR-140 there) and are not duplicated here.
