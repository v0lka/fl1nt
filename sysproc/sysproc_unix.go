//go:build !windows

package sysproc

import (
	"os/exec"
	"syscall"
)

// HideConsole is a no-op on non-Windows platforms, where spawning a child
// process never creates a console window. It exists so callers can apply it
// unconditionally without their own platform build tags.
func HideConsole(_ *exec.Cmd) {}

// SetProcessGroup places cmd in its own process group so the whole tree it
// spawns can later be signalled as one (see KillTree). Without it a launcher
// (npx, pnpm dlx, bunx, …) and the server it spawns are separate targets and a
// kill reaches only the launcher, orphaning the server.
//
// It must be called before cmd.Start/Run — SysProcAttr only takes effect at
// process creation. On Windows this is a no-op (see sysproc_windows.go), so
// callers apply it unconditionally.
func SetProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// KillGroup force-kills the process group led by cmd's process: the group made
// at spawn time by SetProcessGroup (the child is its group leader), so the
// signal reaches the child and every descendant that did not leave the group.
// It is the guarded primitive behind KillTree and behind the shell tools'
// exec.Cmd.Cancel, so both reach the same ownership check.
//
// The guard is an OWNERSHIP check on a numeric pid. The signal targets
// -cmd.Process.Pid, and a numeric pid is only meaningful while the child is
// ours to reap: once cmd.Wait has reaped it, the kernel may hand that pid — and
// with it the process group id — to an unrelated process, and a late kill would
// then land on a stranger. KillGroup therefore signals nothing when a
// zero-signal probe of cmd.Process reports the handle is already done or
// unusable. The probe is race-free (os.Process tracks the reap atomically under
// its own lock, and on Linux it may hold a pidfd), which is also why it is the
// guard rather than a read of cmd.ProcessState: Cancel is called from
// os/exec's own watcher goroutine concurrently with Wait, and reading
// ProcessState there would be a data race.
//
// A residual check-to-kill race remains and cannot be removed here: between
// the guard and the kill(2) call the child could exit and be reaped by another
// goroutine, and a path-based pid kill cannot be made atomic without a pidfd
// (and a pidfd cannot address a process GROUP at all, so pidfd would replace
// the group semantics rather than harden them). The guard removes the
// realistic case — a cancel or reap path that runs after cmd.Wait — and leaves
// only that narrow window.
//
// A failing group signal falls back to killing just the process (never worse
// than a bare cmd.Process.Kill), so a child that left its group still dies. It
// returns nil when there is nothing to do (nil cmd, nil Process, already
// reaped or otherwise not ours any more).
func KillGroup(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	// Ownership guard: os.Process reports a completed reap (or a released
	// handle) without touching cmd's fields, and any other probe failure —
	// EPERM included — means ownership cannot be proven, which is a refusal,
	// not a licence to kill.
	if err := cmd.Process.Signal(syscall.Signal(0)); err != nil {
		// The probe failure itself is the refusal: see the comment above.
		return nil //nolint:nilerr // an unprovable ownership is a refusal, not an error to report
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
		// The group is gone (or the child left it before becoming a leader):
		// fall back to the single process, which on Linux goes through the
		// os.Process pidfd when one is available.
		return cmd.Process.Kill()
	}
	return nil
}

// KillTree force-kills cmd and every process in its process group. It is the
// last-resort reaper for a child that ignores every graceful shutdown request —
// e.g. a launcher-spawned MCP server (npx → node) that does not exit on stdin
// EOF: a bare cmd.Process.Kill terminates only the launcher and orphans the
// server, which keeps running holding its pipes.
//
// It is KillGroup under its historical name, so a kill that arrives after the
// child was reaped signals nothing instead of reaching a recycled pid (see
// KillGroup for the ownership guard and the residual check-to-kill race).
func KillTree(cmd *exec.Cmd) error {
	return KillGroup(cmd)
}

// AssignKillOnCloseJob is a no-op on non-Windows platforms, where the OS does
// not use Job Objects. It returns a no-op cleanup and a nil error so
// cross-platform callers can defer it unconditionally, mirroring HideConsole.
func AssignKillOnCloseJob(_ *exec.Cmd) (cleanup func(), err error) {
	return func() {}, nil
}
