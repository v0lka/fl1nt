# Ignore Resolver

## Role

Multi-root `.gitignore`/`.aiignore` resolution: each root is walked once to collect and compile every nested ignore file into doublestar globs, and ignore queries are answered by whichever root contains the path. A pure algorithmic building block — hidden-dotfile and binary-file filtering stay caller-side concerns layered on top.

## Key Files

- `ignore/ignore.go` - the entire package: `Resolver` (`NewResolver`, `NewResolverContext`, `NewResolverWithOptions`, `NewResolverWithOptionsContext`, `Root`), `Options` (`IgnoreFiles`, `ExtraPatterns`), `Multi` (`NewMulti`, `NewMultiFromResolvers`, `RootFor`, `Resolvers`), `IgnoreChecker`, pattern compilation (`parsePatternLines`, `compile`, `analyze`), and the walk (`load`, `readIgnoreFile`)

## Behavior

**Per-root resolution.** `NewResolverWithOptionsContext` validates `Options` before any filesystem access, canonicalizes the root to an absolute, symlink-resolved form (STRICT longest-existing-prefix resolution via `pathutil.ResolveExistingPrefixStrict`, so a not-yet-fully-existing root loads cleanly and the stored root matches the form the tools emit — e.g. `/private/tmp` on macOS, while a root that cannot be INSPECTED fails the build instead of degrading to its raw spelling, which would pin the stored root to a different path form than the queries resolve to), detects the root filesystem's case sensitivity via `pathutil.DetectCaseInsensitive`, compiles `ExtraPatterns` first, and walks the root. The walk is cooperatively cancellable: once the context is done the walk abandons the tree and returns an error wrapping the context error; a cancelled build never publishes a half-collected resolver. `NewResolver`/`NewResolverWithOptions` are the `context.Background` forms.

**Walk and pruning.** `load` collects patterns only from regular files in the honoured name set (`.gitignore`, `.aiignore` by default; `Options.IgnoreFiles` narrows the set — an unknown name fails the build, and an empty non-nil slice honours no ignore file, leaving only `ExtraPatterns`). The walk always skips a `.git` directory below the root and prunes any directory already ignored by the patterns gathered so far — ignore files beneath an ignored directory contribute nothing (a known false negative for origin-scoped queries, safe for OR-merge consumers that already have git's own verdict).

**Bounded reading.** `readIgnoreFile` compiles each line as it scans — it never accumulates a file's lines in memory — and checks the context between lines, so a large file is cancellable mid-read. Documented caps bound the work: `maxIgnoreFileBytes` (1 MiB) and `maxIgnoreFileRules` (10 000 compiled rules) per file, and `maxIgnoreTotalBytes` (8 MiB) and `maxIgnoreTotalRules` (100 000 rules) across one load walk (`maxIgnoreLineBytes` caps a single line, 1 MiB). Exceeding any cap fails the build with a wrapping error rather than returning a partial rule set. `Options.ExtraPatterns` still goes through `parsePatternLines` (each line via `parsePatternLine`), unchanged.

**Pattern compilation.** A rule's anchoring follows gitignore semantics: a leading slash anchors to the file's directory, an internal slash anchors implicitly, a bare name matches at any depth, a trailing slash marks the rule directory-only. Blank lines, comments, and negation lines (`!`) are skipped — negation is intentionally unsupported and silently skipped. Escaped literal trailing spaces are not honoured (trailing spaces are stripped). Rules carry an origin (`.gitignore`, `.aiignore`, or `config` for `ExtraPatterns`).

**Matching.** `Match(relPath, isDir)` walks every ancestor of the root-relative path as a directory — once an ancestor matches, the path is ignored (the "ignored directory carries its contents" rule). `Ignored(absPath, isDir)` canonicalizes the absolute path through `ResolveExistingPrefixStrict`, makes it root-relative, and delegates. Three outcomes are distinguished. A path that resolves but lies outside the root (escaping spelling) is never ignored. A spelling that names no location at all — a RELATIVE path, which cannot be inside an absolute root — is a decided "outside" too, not a fail-closed case: reporting it as ignored would hide every relative query, a silent listing outage rather than a security decision. Only a path whose existing prefix cannot be INSPECTED (permission denied, I/O error, a symlink loop) is treated as ignored — fail closed, because an unresolvable path may sit inside an ignored subtree and reporting it as "not ignored" would silently disable every rule for it. `IgnoredByAIIgnore` restricts matching to `.aiignore`-origin rules (`.gitignore` and `config` rules excluded), for callers that layer `.aiignore` verdicts on top of git's own `.gitignore` answer — which honours negation — instead of overriding it. The root itself, empty, and escaping paths are never ignored.

**Multi-root.** `Multi` holds one `Resolver` per root. `RootFor` returns the resolver whose root contains the path, using `pathutil.IsWithinPathFold` on case-insensitive roots and `pathutil.IsWithinPath` otherwise; a containment-check error skips that resolver, and a different-volume error (`pathutil.ErrDifferentVolume`) additionally counts as a DECIDED "outside" rather than an undecidable one — otherwise every path on another volume (e.g. a `glob` over a second Windows drive) would come back ignored. `Ignored`/`IgnoredByAIIgnore` return `false` when no root contains the path — paths outside all roots are never ignored — except when at least one containment check ERRORED (the path's real location could not be decided), in which case they return `true` (fail closed, matching `Resolver.Ignored`). `NewMulti` fails all-or-nothing; `NewMultiFromResolvers` wraps pre-built resolvers (nil entries filtered, nil result when none survive) for per-root skip semantics. `Resolvers` returns a copy.

## Error Handling

- An unresolvable root, a failed walk, or a failed ignore-file read fails the build with a wrapping error — except a non-regular ignore-named entry, which is skipped and the walk continues: the os.Stat guard skips FIFOs/devices before opening, and `safeio.Open`'s fstat on the already-open descriptor catches a non-regular file swapped in after the guard (the Stat→Open race).
- Exceeding an ignore-file byte or rule cap (per file or across the load), or a context cancelled during the walk or a file read, fails the build with a wrapping error — cancellation wraps `ctx.Err()` (detect via `errors.Is(err, context.Canceled)`). The resolver is never published with a truncated rule set.
- `Multi.Ignored`/`RootFor` never fail on individual roots: an errored containment check skips the resolver at Debug level, and when no root matches, an undecidable verdict is reported as ignored (fail closed) rather than not-ignored. A different-volume error is not undecidable and does not hide the path, and a relative spelling is rejected before the loop for the same reason (see [Behavior](#behavior)).
- A path whose existing prefix cannot be resolved is never reported as "not ignored": resolution failure is an ignored verdict, not a lexical fallback.
- Invalid `Options.IgnoreFiles` entries fail before any filesystem access.

## Invariants

- Only regular ignore files are ever opened: a FIFO, socket, or device named `.gitignore`/`.aiignore` is skipped instead of blocking the walk, on both the Stat guard and the open path.
- Ignore files beneath an ignored directory or beneath `.git` never contribute patterns.
- Negation patterns never change a verdict: `!`-prefixed lines are silently skipped.
- Every query honours ancestor-directory semantics: an ignored ancestor always ignores the path.
- Origin-scoped queries (`IgnoredByAIIgnore`) consider only `.aiignore`-sourced patterns; `.gitignore` and `config` patterns are excluded from them.
- A path outside every root is never ignored; the root itself and escaping paths are never ignored.
- A `.git` directory below the root is always pruned from the walk (a root that is itself named `.git` is still walked).
- `ignore` never imports `tools`; both sides define `Ignored(absPath, isDir) bool`, so `ignore.Resolver` and `ignore.Multi` satisfy `tools.IgnoreChecker` structurally, and `IgnoreChecker` is the canonical interface name on this side.
- The package imports the standard library, `doublestar`, and the leaf `pathutil`/`safeio` packages; it never imports a higher-level package from this module.

## Related Specs

- [safeio.md](safeio.md) - the non-blocking, regularity-checked opens behind ignore-file reads
- [Path Utilities](pathutil.md) - root canonicalization, case-sensitivity probing, and containment checks
- [Tool system](tool-system/README.md) - the `IgnoreChecker` the glob and ripgrep tools consume (satisfied structurally by `ignore.Resolver`/`ignore.Multi`)
