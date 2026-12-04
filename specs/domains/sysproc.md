# Child-Process Containment

## Role

Cross-platform child-process containment helpers: console-window suppression on Windows, unix process-group placement and whole-tree killing, and a Windows kill-on-close Job Object that cleans up an entire descendant tree. Every helper is callable on every platform — no-op where the mechanism does not exist — so callers apply them unconditionally without build tags.

## Key Files

- `sysproc/doc.go` - package contract: the console-flash problem, the orphaned-grandchild problem, and the assign-after-Start model
- `sysproc/sysproc_unix.go` - non-Windows builds: `HideConsole` no-op, `SetProcessGroup` (`Setpgid`), `KillGroup` (guarded process-group `SIGKILL`), `KillTree` (its historical name), `AssignKillOnCloseJob` no-op
- `sysproc/sysproc_windows.go` - Windows builds: `HideConsole` (`CREATE_NO_WINDOW`), `SetProcessGroup` no-op, `KillGroup` (guarded single-process kill), `KillTree` (bounded `taskkill /T /F`)
- `sysproc/job_windows.go` - `AssignKillOnCloseJob` (`JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE` via `golang.org/x/sys/windows`) and `ErrProcessNotStarted`

## Behavior

**Console suppression (`HideConsole`).** On Windows, OR-s `CREATE_NO_WINDOW` (0x08000000) into `SysProcAttr.CreationFlags`, preserving any flags already set (e.g. `CREATE_NEW_PROCESS_GROUP`). `CREATE_NO_WINDOW` suppresses console allocation entirely — the stdlib's `HideWindow` field only hides an already-created window and still flashes. The call must precede `Start`/`Run`; it is a no-op elsewhere. Interactive PTY/ConPTY sessions route the child's console through the pseudo terminal and must NOT apply it.

**Process-group placement (`SetProcessGroup`).** On unix, sets `SysProcAttr.Setpgid` so the child leads its own process group, making the whole tree it spawns signalable as one (the target of `KillTree`); without it, a launcher (npx, pnpm dlx, bunx) and the server it spawns are separate kill targets. Must be called before `Start`. No-op on Windows, where containment instead uses `KillTree`'s tree kill or the Job Object.

**Group kill (`KillGroup`).** The guarded primitive both the tree kill and the shell tools' `exec.Cmd.Cancel` build on. It targets the numeric process group `-cmd.Process.Pid` — the group made at spawn time by `SetProcessGroup` — behind an ownership guard that refuses to signal once the child is no longer ours. The guard is a probe of the `os.Process` HANDLE, never a read of `cmd.ProcessState`: `os/exec`'s watcher goroutine writes that field while it runs `Wait`, and `Cancel`/`KillTree` may run concurrently with it (the MCP close path kills the tree from one goroutine while `Close` is inside `cmd.Wait`), so reading it would be a data race. On unix the probe is `cmd.Process.Signal(syscall.Signal(0))` — race-free, because `os.Process` tracks the reap atomically and on Linux may hold a pidfd, in which case even the single-process fallback cannot reach a recycled pid; it returns nil (signals nothing) when the probe reports the handle already done, released or otherwise unusable. On Windows a non-`Kill` signal is not deliverable, so `os.Process` answers the same probe with an error instead: `ErrProcessDone` (already reaped) and `EINVAL` (handle released) are the refusal, while `EWINDOWS` ("not supported") means the handle still owns a live process and the kill proceeds — this is the `processGone` helper in `sysproc_windows.go`. A failing group signal still falls back to `cmd.Process.Kill()`, so a child that left its group dies. A residual check-to-kill race remains and is documented as such: between the guard and `kill(2)` the child could exit and be reaped by another goroutine, and a path-based pid kill cannot be made atomic without a pidfd — while a pidfd cannot address a process GROUP, so it would replace the group semantics rather than harden them. On Windows there is no POSIX group to address, so `KillGroup` is the guarded single-process kill (tree containment still comes from `KillTree`'s `taskkill`).

**Tree kill (`KillTree`).** The last-resort reaper for a child that ignores graceful shutdown (e.g. an npx-launched MCP server that ignores stdin EOF — a bare `Process.Kill` orphans the server holding its pipes). On unix it is `KillGroup` under its historical name: `SIGKILL` to `-pid` reaching the group leader and every descendant that stayed in the group, behind the same ownership guard (an after-`Wait` call signals nothing instead of hitting a recycled pid), with a failed group signal falling back to the single-process kill. On Windows it runs `taskkill /T /F /PID` with its own `HideConsole`, bounded by a 10-second context, behind the same ownership guard (`processGone`, i.e. the `os.Process` handle probe above — not a `cmd.ProcessState` read); a taskkill failure falls back to the direct process kill. A nil cmd or nil Process is a nil-error no-op on both platforms.

**Job-Object containment (`AssignKillOnCloseJob`).** Windows only; assign-after-`Start` contract: call it as the very next action after a successful `Start`, then defer the returned cleanup. It creates a Job Object with `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE` (deliberately without `JOB_OBJECT_LIMIT_BREAKAWAY_OK`, so every child a member spawns inherits membership), assigns the running process via `os.Process.WithHandle`, and returns an idempotent cleanup that closes the job handle exactly once (`sync.Once`) — closing the last handle terminates every process still in the job, so deferred cleanup after `Wait` also reaps surviving grandchildren (a browser, its console window). Nested-job support (Windows 8+) lets the assignment succeed even when the host is itself in a job. A brief race window between `Start` and assignment exists in which a fast-forking grandchild could escape membership; the motivating `powershell.exe -Command` use case parses its command line before executing, so grandchildren spawn only after assignment.

## Error Handling

- `AssignKillOnCloseJob` returns `ErrProcessNotStarted` (match via `errors.Is`) when `cmd.Process` is nil, and wraps job-creation or assignment failures otherwise. On any failure it closes the freshly created job handle — no kernel handle leaks — and returns a no-op cleanup so callers can `defer` it unconditionally alongside the error, falling back to their own termination strategy.
- `KillGroup`/`KillTree` report the taskkill/fallback error only when the direct-kill fallback also fails; a group-signal failure on unix degrades to the single-process kill. A kill that arrives after the child was reaped is not an error: the ownership guard returns nil, because there is nothing left to kill and the pid may already be someone else's.
- The Windows-mechanism helpers degrade to no-ops with a nil error on non-Windows builds (`HideConsole` does nothing; `AssignKillOnCloseJob` returns `func(){}, nil`); `SetProcessGroup`, `KillGroup` and `KillTree` are live on both (with `KillGroup` = single-process kill on Windows).

## Invariants

- A kill never targets a reaped child: once the ownership probe reports the handle done or released, `KillGroup`/`KillTree` signal nothing, so a late cancel or reaper cannot SIGKILL a recycled pid/pgid. The probe works on the `os.Process` handle on both platforms and never reads `cmd.ProcessState`, which `Wait` writes concurrently; the behaviours are covered by `sysproc/sysproc_unix_test.go` and `sysproc/sysproc_windows_test.go` (`TestKillGroup_ConcurrentWithWait` runs the probe against a concurrent `Wait` under `-race`). The residual check-to-kill window — the child is reaped by another goroutine between the guard and `kill(2)` — is documented and cannot be closed by a path-based pid kill; a pidfd would not help, because it addresses a single process, not a process group.
- Every termination path in the tool system shares one ownership rule: the unix shell tool wires `exec.Cmd.Cancel` to `sysproc.KillGroup` (`confineProcessGroup`) instead of a raw `syscall.Kill(-pid, SIGKILL)`, the MCP transport reaps with `sysproc.KillTree`, and `posh_exec` (Windows) cancels with the handle-based `cmd.Process.Kill()` — a Windows process handle addresses exactly its own process, so it needs no numeric-pid guard.
- Every function is callable on every platform without build tags: the no-op builds exist precisely so callers apply containment unconditionally.
- `HideConsole` and `AssignKillOnCloseJob` never mutate an already-started process's creation attributes — they configure before `Start` or attach after it, never both.
- The Job Object's `JOB_OBJECT_LIMIT_BREAKAWAY_OK` limit is intentionally absent: member processes' descendants inherit job membership.
- The returned cleanup is idempotent and concurrency-safe: the job handle closes exactly once, and error paths never leak it.
- `HideConsole` itself is stdlib-only; the Job-Object helper's `golang.org/x/sys/windows` dependency stays confined to `//go:build windows` files, keeping the non-Windows build free of it.

## Related Specs

- [MCP gateway](tool-system/mcp-gateway.md) - the stdio server lifecycle whose process trees these helpers contain
- [Security](security.md) - the containment floor this domain contributes to

