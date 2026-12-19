# ADR-023: Bare stdio commands resolve through the child's PATH

## Status

Accepted

## Context

A stdio `ServerConfig.Command` that carries no path separator — the common spelling, `"npx"`, `"node"`, `"python"` — is launched by `os/exec`'s `exec.CommandContext` inside the transport's command factory. `exec` resolves such a name through `exec.LookPath`, which searches the **parent process's** PATH; `cmd.Env` shapes only the child. The child's environment is exactly where a host composes the PATH it wants the server to live in (a managed node runtime installed by nvm, a tool-manager directory, a per-server `env.PATH`): the SDK already builds that environment — `safeStdioEnv(os.Environ())` plus the explicit `cfg.Env` — but the launch itself cannot see it. A server whose executable lives only in the composed PATH fails to spawn with `executable file not found` even though the child, once running, would find every binary it needs.

The same construction had a second, quieter defect: the explicit `cfg.Env` entries were appended *after* the allowlisted inherited environment, so an overridden variable (the composed `PATH` over the inherited `PATH`) reached `os/exec` as two entries — on Windows, where environment names match case-insensitively, potentially two spellings (`Path` inherited, `PATH` explicit). Go's `exec` dedups the child environment keeping the last occurrence, which made the explicit value win in practice, but the surviving spelling on Windows was decided by Go's random map iteration order, and the winner was an `os/exec` implementation detail rather than a contract of this package.

Both problems are host-visible only through this package's spawn path: no host can fix the LookPath parent-PATH rule from outside the factory, because the factory is where the `exec.Cmd` is built (the transport's own default path has the same behavior, plus the secrets leak the factory exists to prevent).

## Decision

Resolve the bare command against the PATH the **child** will see, at spawn time, in the command factory — and make the "explicit `cfg.Env` wins" merge structural:

- **`mergeStdioEnv` (replacing the plain append loop in `connectStdio`).** An inherited allowlisted entry whose variable is declared in `cfg.Env` is dropped before the explicit value is appended, so an overridden variable reaches the child exactly once. Key matching is exact everywhere except Windows, where it is case-insensitive (`Path` is overridden by `PATH`). Values are forwarded verbatim — an explicit `cfg.Env` entry is operator intent, outside the allowlist's filtering role, exactly as before.
- **`resolveStdioCommand` (called in the command factory, on every spawn).** A command that is bare on the target OS (no path separator; no `:`/`\`/`/` on Windows) is looked up in the PATH extracted from the child env (`stdioEnvPATH`: exact `PATH` everywhere, case-insensitive on Windows, last occurrence wins — mirroring `os/exec`'s environment dedup) and rewritten to the **absolute path** of the first executable match. The walk applies `exec.LookPath`'s own per-platform rules — directories in PATH order, empty elements skipped (the current directory on POSIX, and a `WorkDir` can be an untrusted workspace), an execute bit on a non-directory on Unix, the `PATHEXT` suffixes in order with an own-extension command tried first on Windows — so the file that would win a PATH search over those directories wins here. The absolute form also preserves `exec.LookPath`'s parent-cwd resolution of a relative PATH element even when `cmd.Dir` moves the child.
- **A miss is a no-op, deliberately.** An empty command, a path-bearing command, an env without PATH, or a walk with no executable match leaves the command exactly as configured: the spawn then behaves as before this change existed — `LookPath` against the parent's PATH, its error text included. The resolution never turns a working server into a broken one, and never invents its own error vocabulary for the spawn.
- **Resolution runs at spawn time, not config time.** It re-reads the child env on every (re)connect, so an environment that changed since the gateway was configured (a `${VAR}` that resolves differently, a PATH a host re-composed) applies to the next dial without a reconfiguration. `serverConfigFromEntry` has already expanded `${VAR}` in env values by then; `Command` itself is still forwarded verbatim, so a path-bearing or bare command is resolved against post-expansion env values.

## Consequences

- A host that composes a PATH for a stdio child (prepend-list, per-server `env.PATH`, vault-injected value) gets the full effect: the composed PATH now governs the server's own launch, not only the processes it spawns later. The canonical case — a managed node runtime on a custom PATH — launches a bare `npx`/`node` command out of the box.
- The child env carries exactly one spelling of each overridden variable; the Windows `Path`/`PATH` survivor is decided by this package, not by `os/exec`'s dedup order. Hosts that declare both spellings in one `cfg.Env` map still get both (a host-side misconfiguration the merge does not paper over).
- A bare command that resolves to a **different** executable than the parent-PATH lookup would have found (because the child PATH lists a different directory first) now launches that different executable — which is the point of composing the PATH, but is a behavior change for a host that accidentally lists a directory with a shadowing binary ahead of the parent's. The parent-PATH fallback remains for misses.
- The resolution is pure and OS-parameterized (`resolveStdioCommandForOS`, `mergeStdioEnvForOS`), so both platforms' semantics are table-tested on any host; an end-to-end test spawns the test binary as a scripted MCP server through a PATH visible only to the child, pinning both the rewrite and the single-PATH-entry merge, and a miss test pins the preserved parent-lookup error path.
- `exec.LookPath`'s rules are re-implemented, not called, because the stdlib offers no env-parameterized lookup; the re-implementation is pinned to the stdlib's own behavior (`lp_unix.go`/`lp_windows.go`) by the tests above and will surface as test failures, not silent drift, if a future Go release changes the rules.

## Alternatives Considered

- **Host-side pre-resolution (rewriting the command to an absolute path in host config before handing it to the gateway):** Rejected as the SDK-level fix. Every host would re-implement the same walk (parent-PATH LookPath cannot see the child env from outside), config-time resolution misses dial-time env changes, and hosts that consume `ServerConfig` directly — without a gateway — would get no fix at all. The spawn seam is where the child env is authoritative.
- **Resolving inside mcp-go (upstream):** Rejected as out of scope — mcp-go is a pinned third-party dependency whose spawn default (`os.Environ()` merge) this package already overrides for allowlist reasons; the command factory is this package's own seam and keeps the dependency surface unchanged.
- **Erroring on a miss (fail closed):** Rejected. A miss is not a misconfiguration of this package — the parent PATH may legitimately hold the executable (today's only path), and turning that into an error would break working servers on upgrade. The miss path preserves byte-for-byte the pre-change spawn behavior.
- **Normalizing the whole environment (deduplicating every variable, not just overridden ones):** Rejected as a behavior change without a driver: only overridden variables could duplicate (the allowlist is a fixed key set, `LC_*` prefix included), and for those the merge already guarantees exactly one entry. Unrelated inherited variables cannot collide with `cfg.Env` by construction.

## Related

- [MCP gateway](../domains/tool-system/mcp-gateway.md) — the domain spec carrying the stdio environment allowlist, the merge, and the bare-command resolution behavior and invariants.
- [ADR-018: mcp-go v1.8.0 and the 2026-07-28 protocol era](018-mcp-go-v1-protocol-2026-07-28.md) — the transport pin whose command-factory seam this change occupies.
