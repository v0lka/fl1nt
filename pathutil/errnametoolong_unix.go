//go:build !windows

package pathutil

// isErrNameTooLongOS adds platform-specific name-limit detection on top of
// the POSIX ENAMETOOLONG check in isErrNameTooLong. On non-Windows platforms
// the kernel returns ENAMETOOLONG from the lookup itself, so this is a no-op
// (mirroring tools.isInvalidPathErrorOS for the symlink walk).
func isErrNameTooLongOS(_ error) bool {
	return false
}
