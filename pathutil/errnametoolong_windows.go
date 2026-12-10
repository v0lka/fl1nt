//go:build windows

package pathutil

import (
	"errors"
	"syscall"
)

// Windows system error codes that mark a path component as impossible to
// hold a directory entry. Go's syscall package does not export these values,
// and the ENAMETOOLONG it does export is an invented APPLICATION_ERROR-offset
// that a real lookup never returns; os.Lstat surfaces these two codes
// instead — the same pair tools.isInvalidPathErrorOS matches for the symlink
// walk.
const (
	// windowsErrorInvalidName is ERROR_INVALID_NAME (123): returned for a
	// component exceeding NAME_MAX or with invalid syntax — in both cases no
	// directory entry can sit at that position.
	windowsErrorInvalidName syscall.Errno = 123
	// windowsErrorFilenameTooLong is ERROR_FILENAME_EXCED_RANGE (206): "The
	// filename or extension is too long."
	windowsErrorFilenameTooLong syscall.Errno = 206
)

// isErrNameTooLongOS adds Windows-specific name-limit detection on top of
// the POSIX ENAMETOOLONG check in isErrNameTooLong. errors.Is unwraps the
// *fs.PathError returned by os.Lstat and compares the inner syscall.Errno to
// the constants above.
func isErrNameTooLongOS(err error) bool {
	return errors.Is(err, windowsErrorInvalidName) || errors.Is(err, windowsErrorFilenameTooLong)
}
