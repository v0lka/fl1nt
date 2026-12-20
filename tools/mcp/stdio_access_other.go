//go:build !unix

package mcp

import "errors"

// errStdioAccessUnavailable marks a host with no POSIX access(2). The Unix
// executable rule then falls back to the permission bits — the same
// fallback exec's findExecutable takes when its effective-access check
// cannot run — so resolution semantics degrade gracefully instead of
// failing to build.
var errStdioAccessUnavailable = errors.New("stdio: effective access check unavailable on this host")

// stdioAccessXOK cannot consult access(2) on a non-POSIX host; the caller
// falls back to the permission bits.
func stdioAccessXOK(string) error {
	return errStdioAccessUnavailable
}

// stdioAccessFallback reports err as a host limitation: the permission-bit
// fallback applies.
func stdioAccessFallback(err error) bool {
	return errors.Is(err, errStdioAccessUnavailable)
}
