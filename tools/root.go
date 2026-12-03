// Containment for the tools layer: the session case-folding flag and the
// canonical IsWithinRoot check. Migrated verbatim from sp4rk/tools (wave
// skills/agents/agent); sp4rk re-exports them for its consumers.
package tools

import (
	"context"

	"github.com/v0lka/fl1nt/pathutil"
)

// caseInsensitivePathsKey is the context key for the session-wide flag that
// selects whether path-containment checks fold letter case. When true, a path
// that differs from a session root only by casing (e.g. "/ws/Project" vs
// "/ws/project") is treated as local — matching case-insensitive filesystems
// (macOS APFS, Windows NTFS). When false (the default, fail-safe), containment
// is case-sensitive so distinct-cased siblings on a case-sensitive filesystem
// (Linux ext4/tmpfs) are never conflated.
type caseInsensitivePathsKey struct{}

// WithCaseInsensitivePaths attaches the session-wide case-folding flag to the
// context. All path-containment checks that consult [IsWithinRoot] read it.
//
// Hosts do not normally need to call this directly: [WithWorkspacePath] probes
// the filesystem at the workspace root via [pathutil.DetectCaseInsensitive] and
// sets the flag automatically. Call this only to override the auto-detected
// value (e.g. to force case-sensitive semantics on a case-insensitive volume,
// or to avoid the one-time probe cost). Last-writer-wins: a later call
// overrides an earlier auto-detection.
func WithCaseInsensitivePaths(ctx context.Context, caseInsensitive bool) context.Context {
	return context.WithValue(ctx, caseInsensitivePathsKey{}, caseInsensitive)
}

// CaseInsensitivePathsFrom reports whether path-containment checks should fold
// letter case for the session. Returns false (case-sensitive, fail-safe) when
// no flag is attached.
func CaseInsensitivePathsFrom(ctx context.Context) bool {
	if v, ok := ctx.Value(caseInsensitivePathsKey{}).(bool); ok {
		return v
	}
	return false
}

// IsWithinRoot is the canonical path-containment check for the tools layer. It
// reports whether path lies within root, resolving symlinks through the longest
// existing prefix of both paths, and folding letter case when the session flag
// ([CaseInsensitivePathsFrom]) is set.
//
// Case folding is gated on the detected filesystem case-sensitivity rather
// than applied unconditionally: on a case-sensitive filesystem (Linux ext4/
// tmpfs), distinct-cased siblings such as "/ws/Project" and "/ws/project" are
// genuinely different directories and must NOT be treated as local. This
// prevents an authorization-bypass where a path-locality auto-approve would
// accept a non-local sibling whose name only differs by case.
//
// Fails closed: returns false on any error (empty root, paths on different
// volumes, or Rel failure). Callers that need to distinguish "not contained"
// from "errored" should call pathutil.IsWithinPath/IsWithinPathFold directly.
func IsWithinRoot(ctx context.Context, root, path string) bool {
	if root == "" {
		return false
	}
	within, err := isWithinPath(ctx, root, path)
	if err != nil {
		return false
	}
	return within
}

// isWithinPath selects the case-sensitive or case-insensitive pathutil
// primitive based on the session flag, resolving the error/containment result.
func isWithinPath(ctx context.Context, root, path string) (bool, error) {
	if CaseInsensitivePathsFrom(ctx) {
		return pathutil.IsWithinPathFold(root, path)
	}
	return pathutil.IsWithinPath(root, path)
}
