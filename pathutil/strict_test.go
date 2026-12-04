package pathutil

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestIsWithinPath_FailsClosedOnUnresolvableChild proves the containment
// predicate cannot approve a path it failed to resolve: a child whose existing
// prefix is unreadable (here: a directory with no permissions) must yield an
// error and a false verdict, never a lexical "looks contained" true.
func TestIsWithinPath_FailsClosedOnUnresolvableChild(t *testing.T) {
	root := t.TempDir()
	locked := filepath.Join(root, "locked")
	if err := os.Mkdir(locked, 0o755); err != nil {
		t.Fatalf("Mkdir(%q): %v", locked, err)
	}
	lockPermissionDir(t, locked)

	child := filepath.Join(locked, "sub")
	within, err := IsWithinPath(root, child)
	if err == nil {
		t.Fatalf("IsWithinPath(%q, %q) = %v, nil; want an error (fail closed)", root, child, within)
	}
	if within {
		t.Fatalf("IsWithinPath(%q, %q) reported within=true alongside error %v; want false", root, child, err)
	}
}

// TestResolveExistingPrefixStrict_ReportsDegradation pins the split between the
// best-effort and strict resolution forms: the strict form reports a
// resolution failure, the best-effort form keeps its historical spelling.
func TestResolveExistingPrefixStrict_ReportsDegradation(t *testing.T) {
	root := t.TempDir()
	locked := filepath.Join(root, "locked")
	if err := os.Mkdir(locked, 0o755); err != nil {
		t.Fatalf("Mkdir(%q): %v", locked, err)
	}
	lockPermissionDir(t, locked)

	path := filepath.Join(locked, "sub")
	if _, err := ResolveExistingPrefixStrict(path); err == nil {
		t.Fatalf("ResolveExistingPrefixStrict(%q) error = nil; want a resolution error", path)
	}
	if got := ResolveExistingPrefix(path); got != path {
		t.Fatalf("ResolveExistingPrefix(%q) = %q; want the original spelling on degradation", path, got)
	}
}

// TestResolveExistingPrefixStrict_MissingTailIsNotAnError keeps the strict
// form usable for not-yet-existing targets: a missing suffix resolves through
// the longest existing prefix without an error.
func TestResolveExistingPrefixStrict_MissingTailIsNotAnError(t *testing.T) {
	root := t.TempDir()
	want := filepath.Join(root, "missing", "deeper", "file.txt")
	got, err := ResolveExistingPrefixStrict(want)
	if err != nil {
		t.Fatalf("ResolveExistingPrefixStrict(%q) error = %v; want nil", want, err)
	}
	if got != want {
		t.Fatalf("ResolveExistingPrefixStrict(%q) = %q; want %q", want, got, want)
	}
}

// TestResolveExistingPrefixStrict_RelativeWithoutPrefix documents the error
// contract for a spelling that has no existing component at all.
func TestResolveExistingPrefixStrict_RelativeWithoutPrefix(t *testing.T) {
	if _, err := ResolveExistingPrefixStrict(filepath.Join("does", "not", "exist")); err == nil {
		t.Fatalf("ResolveExistingPrefixStrict(relative) error = nil; want an error")
	}
}

// TestIsWithinPath_UnresolvableParentFailsClosed mirrors the child case: an
// unreadable parent cannot anchor a containment decision.
func TestIsWithinPath_UnresolvableParentFailsClosed(t *testing.T) {
	root := t.TempDir()
	locked := filepath.Join(root, "locked")
	if err := os.Mkdir(locked, 0o755); err != nil {
		t.Fatalf("Mkdir(%q): %v", locked, err)
	}
	lockPermissionDir(t, locked)

	within, err := IsWithinPath(locked, filepath.Join(locked, "child"))
	if err == nil {
		t.Fatalf("IsWithinPath(unreadable parent, child) = %v, nil; want an error", within)
	}
	if within {
		t.Fatalf("IsWithinPath(unreadable parent, child) = true; want false")
	}
	if !errors.Is(err, os.ErrPermission) {
		t.Logf("resolution error does not wrap ErrPermission: %v", err)
	}
}

// TestIsWithinPath_DifferentVolumeIsDecided pins the exported sentinel that
// separates a DECIDED "outside" verdict from an undecidable one: a volume
// mismatch returns false plus ErrDifferentVolume (wrapped), so a fail-closed
// caller can record the answer as a negative rather than as "unknown". Only
// Windows has volume names, so the case can only be exercised there; the
// signature-level guarantee (errors.Is on the wrapped error) is what the ignore
// multi-root resolver relies on.
func TestIsWithinPath_DifferentVolumeIsDecided(t *testing.T) {
	if filepath.VolumeName(`C:\work`) == "" {
		t.Skip("volume names exist only on Windows")
	}
	within, err := IsWithinPath(`C:\work`, `D:\data`)
	if within {
		t.Fatal("IsWithinPath(C:\\work, D:\\data) = true; want false")
	}
	if !errors.Is(err, ErrDifferentVolume) {
		t.Fatalf("IsWithinPath(C:\\work, D:\\data) error = %v; want ErrDifferentVolume", err)
	}
}

// lockPermissionDir removes every permission bit from dir and skips the test
// when the platform does not let mode bits deny access. Windows maps them onto
// the read-only file attribute, which neither stops a directory being read nor
// its children being looked up, and a privileged user bypasses them everywhere.
// The probe asks for a permission error on a child of dir, so a test that
// asserts a resolution failure is skipped instead of failing on a platform that
// cannot produce one.
func lockPermissionDir(t *testing.T, dir string) {
	t.Helper()
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Skipf("cannot deny access by mode on this platform: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if _, err := os.Lstat(filepath.Join(dir, "probe")); !errors.Is(err, os.ErrPermission) {
		t.Skip("mode bits do not deny directory access on this platform")
	}
}
