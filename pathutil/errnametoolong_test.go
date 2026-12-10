package pathutil

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// overLongName is one path component longer than the per-component name
// limit of every filesystem this package runs on (NAME_MAX is 255 on the
// unix filesystems and on NTFS), so no directory entry can ever exist at
// that position: a lookup fails with the name-limit family (ENAMETOOLONG on
// unix, ERROR_INVALID_NAME/ERROR_FILENAME_EXCED_RANGE on Windows) rather
// than plain ENOENT.
var overLongName = strings.Repeat("a", 300)

// requireOverLongLookup pins the precondition of the tests below: a lookup
// of the over-long component under dir must fail with the name-limit family
// (or ENOENT, on a filesystem that reports an impossible entry that way).
// Any other error means this platform cannot stage the condition at all and
// the calling test skips — the assertions are about the resolve contract,
// not about which errno a given kernel picks.
func requireOverLongLookup(t *testing.T, dir string) {
	t.Helper()
	path := filepath.Join(dir, overLongName)
	_, err := os.Lstat(path)
	if err == nil {
		t.Fatalf("Lstat(%q) succeeded; want the over-long component to fail lookup", path)
	}
	if errors.Is(err, os.ErrNotExist) || isErrNameTooLong(err) {
		return
	}
	t.Skipf("over-long component lookup fails with %v on this platform; want ENOENT or the name-limit family", err)
}

// TestResolveExistingPrefixStrict_NameTooLongComponentIsNotAnError pins the
// climb contract for a component that cannot exist as a directory entry: the
// strict resolve must treat it exactly like a missing tail — resolve the
// existing prefix, join the raw remainder back, return no error. Before the
// ENAMETOOLONG branch this failed closed on hosts where the earlier
// components existed, turning a not-yet-existing target into an unresolvable
// one and making containment verdicts host-dependent (a verdict of "outside"
// on hosts with the prefix, a decided verdict on hosts without it).
func TestResolveExistingPrefixStrict_NameTooLongComponentIsNotAnError(t *testing.T) {
	root := t.TempDir()
	requireOverLongLookup(t, root)
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", root, err)
	}
	cases := []struct {
		name string
		path string
		want string
	}{
		{
			name: "single over-long component",
			path: filepath.Join(root, overLongName),
			want: filepath.Join(resolvedRoot, overLongName),
		},
		{
			name: "over-long component mid-path",
			path: filepath.Join(root, overLongName, "sub.txt"),
			want: filepath.Join(resolvedRoot, overLongName, "sub.txt"),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ResolveExistingPrefixStrict(tc.path)
			if err != nil {
				t.Fatalf("ResolveExistingPrefixStrict(%q) error = %v; want nil (an over-long component is a missing tail, not an inspection failure)", tc.path, err)
			}
			if got != tc.want {
				t.Fatalf("ResolveExistingPrefixStrict(%q) = %q, want %q", tc.path, got, tc.want)
			}
		})
	}
}

// TestIsWithinPath_NameTooLongComponentDecidesContainment pins the
// containment verdict for an over-long tail: the target is DECIDED against
// the resolved existing prefix — within when that prefix is the root,
// outside when it is another directory — instead of erroring fail-closed.
// The decided verdict keeps every escape rule intact (the tail is joined
// raw, so a ".." in the remainder still climbs from the resolved prefix and
// is still rejected); what changes is only that an impossible component no
// longer flips the answer between hosts.
func TestIsWithinPath_NameTooLongComponentDecidesContainment(t *testing.T) {
	root := t.TempDir()
	other := t.TempDir()
	requireOverLongLookup(t, root)
	cases := []struct {
		name  string
		child string
		want  bool
	}{
		{
			name:  "over-long tail inside the root",
			child: filepath.Join(root, overLongName),
			want:  true,
		},
		{
			name:  "over-long tail deeper inside the root",
			child: filepath.Join(root, overLongName, "sub.txt"),
			want:  true,
		},
		{
			name:  "over-long tail under another root",
			child: filepath.Join(other, overLongName),
			want:  false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := IsWithinPath(root, tc.child)
			if err != nil {
				t.Fatalf("IsWithinPath(%q, %q) error = %v; want a decided verdict, not a resolution failure", root, tc.child, err)
			}
			if got != tc.want {
				t.Errorf("IsWithinPath(%q, %q) = %v, want %v", root, tc.child, got, tc.want)
			}
		})
	}
}

// TestIsWithinPath_NameTooLongTailWithTraversalStaysRejected guards the
// escape path while the climb exists: an over-long component whose remainder
// climbs back out of the resolved root must still be decided OUTSIDE. The
// raw remainder is joined through filepath.Join, whose Clean applies the
// ".." against the resolved prefix exactly as the OS would — this is the
// same rule the missing-tail path already follows, stated for the
// name-limit family so the new climb cannot be read as a traversal amnesty.
func TestIsWithinPath_NameTooLongTailWithTraversalStaysRejected(t *testing.T) {
	root := t.TempDir()
	requireOverLongLookup(t, root)
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", root, err)
	}
	// <root>/<over-long>/../../.. climbs from the resolved root to the
	// filesystem root — outside the parent by construction.
	child := root + string(filepath.Separator) + overLongName + string(filepath.Separator) + ".." + string(filepath.Separator) + ".." + string(filepath.Separator) + ".."
	got, err := IsWithinPath(resolvedRoot, child)
	if err != nil {
		t.Fatalf("IsWithinPath(%q, %q) error = %v; want a decided verdict", resolvedRoot, child, err)
	}
	if got {
		t.Errorf("IsWithinPath(%q, %q) = true, want false (the raw remainder's traversal must still climb out and be rejected)", resolvedRoot, child)
	}
}
