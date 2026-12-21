//go:build unix

package mcp

import (
	"errors"
	"syscall"
)

// stdioXOK is access(2)'s X_OK mode flag: check execute permission. POSIX
// fixes the flag values across every implementation that has access(2)
// (unistd.h: F_OK=0, X_OK=1, W_OK=2, R_OK=4); the Go syscall packages do
// not export them, so the value is stated here.
const stdioXOK uint32 = 1

// stdioAccessXOK reports whether the current process can execute path,
// consulting the host's access(2) with X_OK. It stands in for the
// effective-access check of exec's findExecutable (os/exec lp_unix.go),
// which the stdlib does not export: the permission bits alone cannot tell
// an executable the current user may run from one they may not — an 0750
// root:group file passes the mode-bit check while the process is outside
// the group, the walk would stop on it, and the spawn would fail with
// EACCES instead of continuing to the next PATH entry. access(2) consults
// the real IDs, which equal the effective IDs for the non-setuid processes
// that run an agent gateway.
func stdioAccessXOK(path string) error {
	return syscall.Access(path, stdioXOK)
}

// stdioAccessFallback reports whether err means the access check itself
// could not run — ENOSYS (not implemented on this kernel) or EPERM (Linux
// containers seccomp-deny the call) — the two cases where exec's
// findExecutable also falls back to the permission bits.
func stdioAccessFallback(err error) bool {
	return errors.Is(err, syscall.ENOSYS) || errors.Is(err, syscall.EPERM)
}
