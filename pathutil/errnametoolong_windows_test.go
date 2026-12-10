//go:build windows

package pathutil

import (
	"io/fs"
	"syscall"
	"testing"
)

// TestIsErrNameTooLong_WindowsErrno pins the Windows system error codes that
// os.Lstat surfaces for an over-long (or otherwise impossible) path
// component. On Windows the POSIX errnos are invented values
// (APPLICATION_ERROR+offset) that never match these raw codes, so
// isErrNameTooLongOS must recognize them directly. The real-OS tests in
// errnametoolong_test.go exercise the contract end to end via os.Lstat; this
// test fixes the exact errno mapping deterministically so it cannot silently
// regress across Windows versions (mirroring
// tools.TestIsInvalidPathError_WindowsErrno).
func TestIsErrNameTooLong_WindowsErrno(t *testing.T) {
	cases := []struct {
		name   string
		errno  syscall.Errno
		expect bool
	}{
		{name: "ERROR_INVALID_NAME is name-impossible", errno: windowsErrorInvalidName, expect: true},
		{name: "ERROR_FILENAME_EXCED_RANGE is name-impossible", errno: windowsErrorFilenameTooLong, expect: true},
		{name: "ENOENT is not name-impossible", errno: syscall.ENOENT, expect: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := &fs.PathError{Op: "CreateFile", Path: `C:\bad`, Err: tc.errno}
			got := isErrNameTooLong(err)
			if got != tc.expect {
				t.Errorf("isErrNameTooLong(%v) = %v, want %v", err, got, tc.expect)
			}
		})
	}
}
