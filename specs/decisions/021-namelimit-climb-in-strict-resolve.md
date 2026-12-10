# ADR-021: Name-Limit Errors Climb in Strict Resolve

## Status

Accepted

## Context

`pathutil.ResolveExistingPrefixStrict` resolves the longest existing prefix of
a path by climbing one raw component at a time whenever
`filepath.EvalSymlinks` fails. Only `ErrNotExist` climbed; every other error
failed the resolution, and the containment predicates (`IsWithinPath`,
`IsWithinPathFold`) treat that failure as "cannot decide → not contained"
(fail closed).

One of those other errors is `ENAMETOOLONG`: a single component longer than
the filesystem's per-component name limit (NAME_MAX, 255 on the unix
filesystems and on NTFS). Such a component cannot hold a directory entry — it
is not "uninspectable", it is *impossible*. The distinction became
load-bearing in practice: flowsh models a quoted shell operand (e.g. a long
SQL string in a read-only `sqlite3` inspection one-liner) as a path-shaped
CodeExec target, and the C10 `command_exec_outside_roots` containment check
then resolves `<workdir>/<operand>`. On hosts where the historical workspace
prefix existed, `EvalSymlinks` walked to the over-long operand and returned
`ENAMETOOLONG` → the strict resolve failed closed → the target counted as
outside the roots → C10 denied. On hosts where the same prefix did not exist,
the walk hit `ENOENT` one component earlier → the `ErrNotExist` climb → a
decided in-root verdict. The same spelling produced different verdicts
depending on which machine ran the check, and a downstream host's
deterministic corpus replay pinned one host class's answer as its baseline
while its CI runners replayed the other class's.

## Decision

Treat the name-limit error family exactly like `ErrNotExist` in the climb:
`resolveExistingPrefix` climbs past a component that cannot exist instead of
failing the strict resolve. The family is `syscall.ENAMETOOLONG` plus the
Windows codes a real lookup actually surfaces (`ERROR_INVALID_NAME`,
`ERROR_FILENAME_EXCED_RANGE` — the same pair the symlink walk's
`isInvalidPathErrorOS` matches), split per platform in
`pathutil/errnametoolong_{unix,windows}.go`.

Climbing is the strict-correct reading, not a loosening: no directory entry —
and in particular no symlink — can sit at an over-long component, so there is
nothing left to inspect at that position; a future creation of it would land
inside the already-resolved prefix; and the raw remainder is joined back and
judged by the caller's prefix check exactly as for any missing tail, so
`symlink/..` escapes and traversal in the remainder still resolve (and still
reject) in OS component order. Permission and I/O errors keep failing the
strict resolve — a component that exists but cannot be read is genuinely
uninspectable.

## Consequences

- The containment verdict for a path whose tail cannot exist is DECIDED on
  every host (in-root or out-of-root) instead of fail-closing on hosts with
  the longer existing prefix.
- `ENOTDIR`/`EINVAL` (traversal-through-file and other invalid-path shapes)
  keep failing closed; only the impossible-entry family climbs.
- The best-effort `ResolveExistingPrefix` improves spellings it previously
  returned unchanged; callers that cannot distinguish success from
  degradation still must not drive containment decisions with it (unchanged
  contract).
- The domain spec ([../domains/pathutil.md](../domains/pathutil.md)) and the
  `IsWithinPath`/`ResolveExistingPrefixStrict` doc comments state the rule.

## Alternatives Considered

- **Keep failing closed on `ENAMETOOLONG`.** Rejected: the failure is a false
  positive — the strict-correct algorithm must decide, not refuse, when the
  component provably cannot exist (SECURITY.md: "a false positive is a bug to
  fix with a stricter-correct algorithm").
- **Climb on the full invalid-path family (`ENOTDIR`, `EINVAL`) as the symlink
  walk does.** Rejected for this change: `ENOTDIR` is a
  traversal-through-file finding with its own semantics, and widening the
  climb set is a separate, behavior-visible decision to argue on its own
  evidence.
- **Map the name-limit errors onto `fs.ErrNotExist` inside a wrapper.**
  Rejected: inventing a fake `ErrNotExist` would make
  `errors.Is(err, fs.ErrNotExist)` lie about what the OS reported; an
  explicit parallel predicate (`isErrNameTooLong`) keeps both families
  observable.

## Related

- [ADR-006](./006-symlink-walk-literal-paths-only.md) — the symlink walk that
  already treats this errno family as "cannot be a path".
- [../domains/pathutil.md](../domains/pathutil.md) — the resolution and
  containment contract this decision refines.
