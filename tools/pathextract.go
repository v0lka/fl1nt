package tools

import (
	"context"
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
)

// The path-extraction and path-containment helpers the tool layer shares:
// the judges' fast-path auto-approval checks, per-tool safety judges, and
// host-side workdir prompt validation all consult them. They moved here from
// the judge implementation so hosts that carry their own judge can still
// reuse the same recognizers.

// pathRegex matches absolute path-like substrings in command strings.
// Matches POSIX-style absolute paths and Windows drive-letter paths
// (e.g. C:\foo\bar or D:/baz).
var pathRegex = regexp.MustCompile(`(?:/[a-zA-Z0-9/_.\-~]+|[A-Za-z]:[\\/][A-Za-z0-9\\/_.\-~]*)`)

// isPathInWorkspace checks if the given absolute path is within the workspace
// directory (the workspace path itself counts as inside). Delegates to
// [IsWithinRoot], which resolves symlinks through the longest existing prefix
// of both paths and folds letter case only when the session flag
// ([CaseInsensitivePathsFrom]) is set — i.e. when the filesystem was detected
// to be case-insensitive (macOS APFS, Windows NTFS). On a case-sensitive
// filesystem (Linux ext4/tmpfs) containment is case-sensitive so distinct-cased
// siblings are not conflated. Fails closed (false) on error.
func isPathInWorkspace(ctx context.Context, absPath, workspacePath string) bool {
	return IsWithinRoot(ctx, workspacePath, absPath)
}

// ExtractJSONStrings recursively extracts all string values from a value
// produced by json.Unmarshal. It traverses maps, slices, and string values.
func ExtractJSONStrings(data any) []string {
	var results []string
	switch v := data.(type) {
	case string:
		results = append(results, v)
	case map[string]any:
		for _, val := range v {
			results = append(results, ExtractJSONStrings(val)...)
		}
	case []any:
		for _, val := range v {
			results = append(results, ExtractJSONStrings(val)...)
		}
	}
	return results
}

// ExtractPaths extracts absolute path-like substrings from a string value.
// A "/" that follows a path-component character is treated as a separator
// inside a relative path (e.g. the "/src" in "frontend/src/main.tsx"), not the
// start of an absolute one, so a relative path embedded in a larger string is
// not misread as an absolute escape. Windows drive-letter alternatives
// ("C:\...") start with a letter and are unaffected.
// Tokens that consist entirely of separators — a bare "//" run (POSIX) or a
// drive prefix followed by only separators ("C:\\") — are likewise skipped:
// they are shell-language artifacts (the "//" of a sed address
// "sed 's/.*function //'", a comment marker, an integer-division
// "$(( total // count ))") that carry no path component and cannot name an
// out-of-root location; keeping them only produced false-positive escalations
// (a bare "//" cleans to the filesystem root). See [isPureSeparatorRunToken].
func ExtractPaths(s string) []string {
	var out []string
	for _, m := range pathRegex.FindAllStringIndex(s, -1) {
		start := m[0]
		if s[start] == '/' && start > 0 && isPathComponentChar(s[start-1]) {
			continue
		}
		tok := s[start:m[1]]
		if isPureSeparatorRunToken(tok) {
			continue
		}
		out = append(out, tok)
	}
	return out
}

// pathComponentChars lists the characters that may occur inside a filesystem
// path component (filename). pathRegex's absolute-path alternative can match a
// "/" that follows such a character — the separator inside a relative path —
// so a preceding path-component character marks a "/" as part of a relative
// path rather than the start of an absolute one.
const pathComponentChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-~"

// isPathComponentChar reports whether b may occur inside a filesystem path
// component (filename), i.e. it is one of [pathComponentChars].
func isPathComponentChar(b byte) bool {
	return strings.IndexByte(pathComponentChars, b) >= 0
}

// isPureSeparatorRunToken reports whether tok consists entirely of separator
// characters: a POSIX run of two or more slashes ("//", "///", ...) or, after
// a two-character drive prefix, a run of two or more separators with no path
// component ("C:\\"). Such tokens are artifacts of the shell language, not
// filesystem paths — the trailing "//" of a sed address ("sed 's/.*function
// //'"), a comment marker ("echo \"// TODO fix\" >> notes.md"), an
// integer-division operator ("echo $(( total // count ))") or an escaped
// PowerShell drive root ("C:\\"). They carry no path component and therefore
// name no out-of-root location; resolving them anyway (a bare "//" cleans to
// the filesystem root "/") only produced false-positive escalations.
//
// Detection is not weakened by the skip: a bare "/" never matches [pathRegex]
// (it requires at least one character after the leading separator), so the
// POSIX form only skips runs of TWO or more slashes, and "cat //etc/passwd" —
// whose token still carries the "etc/passwd" components — keeps being
// reported. On the drive form a single trailing separator is a drive root
// ("C:\") and a token with a component ("C:\\Windows") is a real path; both
// remain tokens — only the pure separator run of two or more ("C:\\") is
// skipped.
func isPureSeparatorRunToken(tok string) bool {
	// Drive form: two-character drive prefix ("X:"), then only separators.
	if len(tok) > 2 && tok[1] == ':' {
		rest := tok[2:]
		return len(rest) >= 2 && strings.Trim(rest, "/\\") == ""
	}
	// POSIX form: a run of two or more slashes and nothing else.
	return len(tok) >= 2 && strings.TrimLeft(tok, "/") == ""
}

// parentRefRe matches a ".." parent-directory reference that is a full path
// segment (preceded by the start or a separator and followed by a separator or
// the end), so "..." (ellipsis) and "..config" (a filename) are not mistaken
// for a parent-ref.
var parentRefRe = regexp.MustCompile(`(?:^|[\\/])\.\.(?:[\\/]|$)`)

// HasRelativeEscape reports whether s contains a ".." parent-directory
// reference inside a relative path, i.e. a relative path that could escape the
// containment root. A plain relative name ("frontend/src/main.tsx") has none;
// a relative escape ("a/../../etc/passwd", "../foo") does.
//
// It is the fail-closed counterpart to [ExtractPaths]: ExtractPaths drops a
// relative-path fragment (delegating plain relative names to the tool's own
// in-root path handling), but a ".." parent-ref must never be silently dropped
// because the judge fast-path ([AllPathsInSessionRoots]) would otherwise
// auto-approve a mixed input that hides an out-of-root escape behind an
// in-root path.
func HasRelativeEscape(s string) bool {
	return parentRefRe.MatchString(s)
}

// windowsBackslashPathRe matches the Windows path spellings that pathRegex
// deliberately does not cover: backslash-only forms with no drive letter and
// no forward slash. Three alternatives, mirroring the recognizers
// [shellIsWindowsAbsPath] and [looksLikePath] use:
//
//   - UNC: `\\server\share\…` — the server component must not begin with "."
//     or "?", so the `\\.\device` and `\\?\verbatim` namespaces are not
//     matched (the latter keeps its literal-path meaning and its
//     drive-absolute interior is still extracted by pathRegex).
//   - Root-relative: `\Windows\System32` — at least two backslash-separated
//     components, the first at least two characters long. The length floors
//     keep the escape sequences that survive JSON decoding (`\n`, `\t`,
//     `\.`) from reading as path components: their components are a single
//     character. Single-component forms (`\Windows`) stay unmatched for the
//     same reason — a residual, fail-open gap only for spellings that also
//     carry no second component.
//   - Drive-relative: `C:Windows\System32` — a component character directly
//     after the colon, so drive-absolute `C:\…` (already covered by
//     pathRegex) is never re-matched by this alternative.
var windowsBackslashPathRe = regexp.MustCompile(
	`\\\\[A-Za-z0-9_\-][A-Za-z0-9_.\-]*[\\/][A-Za-z0-9\\/_.\-~]*` +
		`|\\[A-Za-z0-9_.\-~][A-Za-z0-9_.\-~]+(?:\\[A-Za-z0-9_.\-~]+)+` +
		`|[A-Za-z]:[A-Za-z0-9_.\-~][A-Za-z0-9_.\-~]*(?:\\[A-Za-z0-9_.\-~]+)+`)

// hasUnextractedWindowsPath reports whether s carries a backslash-only
// Windows path spelling that [ExtractPaths] cannot extract (see
// [windowsBackslashPathRe]). It is the fail-closed counterpart to
// ExtractPaths for that spelling class, in the same role [HasRelativeEscape]
// plays for relative ".." escapes: without it, a mixed tool input could hide
// an out-of-root backslash target behind an in-root path, and
// [AllPathsInSessionRoots] would auto-approve the call without ever seeing
// the hidden target.
//
// A match is skipped when its first byte is preceded by a path-component
// character — the same relative-path heuristic ExtractPaths applies to the
// POSIX alternative, so prose and code that merely mention backslash paths
// inside a larger word (`src\lib\util`, `a\n`) do not trigger the check — or
// by a drive colon, because a backslash directly after "X:" is the
// drive-absolute form pathRegex already extracts. Non-Windows hosts fail
// closed for these spellings too: on them a backslash-only token is an
// ordinary relative name whose resolution stays inside the workspace, so the
// extra escalation is safe, and the recognizer must not depend on the host
// OS to stay correct on every host.
func hasUnextractedWindowsPath(s string) bool {
	for _, m := range windowsBackslashPathRe.FindAllStringIndex(s, -1) {
		if m[0] > 0 {
			switch prev := s[m[0]-1]; {
			case prev == ':':
				// The drive-absolute separator ("C:\…") — already extracted.
				continue
			case isPathComponentChar(prev):
				// Relative-path heuristic: the separator is inside a word.
				continue
			}
		}
		return true
	}
	return false
}

// AllPathsInDir returns true if the JSON input contains at least one absolute
// path and every such path is within the specified directory. Containment
// respects the session case-sensitivity flag (see [CaseInsensitivePathsFrom]):
// case-insensitive filesystems fold letter case, case-sensitive ones do not.
func AllPathsInDir(ctx context.Context, input json.RawMessage, dir string) bool {
	if dir == "" {
		return false
	}

	var parsed any
	if err := json.Unmarshal(input, &parsed); err != nil {
		return false
	}

	strValues := ExtractJSONStrings(parsed)
	var allPaths []string
	for _, s := range strValues {
		if HasRelativeEscape(s) {
			return false // relative ".." escape cannot be assessed — fail closed.
		}
		if hasUnextractedWindowsPath(s) {
			return false // backslash-only Windows spelling cannot be assessed — fail closed.
		}
		allPaths = append(allPaths, ExtractPaths(s)...)
	}

	if len(allPaths) == 0 {
		return false
	}

	for _, p := range allPaths {
		cleaned := filepath.Clean(p)
		if IsHarmlessDevicePath(cleaned) {
			continue
		}
		if !isPathInWorkspace(ctx, cleaned, dir) {
			return false
		}
	}
	return true
}

// AllPathsInWorkspace returns true if the JSON input contains at least one absolute
// path and every such path is within the workspace directory.
func AllPathsInWorkspace(ctx context.Context, input json.RawMessage) bool {
	workspacePath := WorkspacePathFrom(ctx)
	if workspacePath == "" {
		return false
	}
	return AllPathsInDir(ctx, input, workspacePath)
}

// pathInAnyRoot reports whether absPath is contained within at least one of
// the given roots. Reuses [IsWithinRoot] for symlink-aware, case-sensitive-
// aware containment.
func pathInAnyRoot(ctx context.Context, absPath string, roots []string) bool {
	for _, root := range roots {
		if isPathInWorkspace(ctx, absPath, root) {
			return true
		}
	}
	return false
}

// AllPathsInSessionRoots returns true if the JSON input contains at least one
// absolute path and every such path is within at least one of the session
// roots (workspace, temp directory, and any additional allowed roots). This
// is the canonical path-containment check consulted by the judge fast-path.
//
// Harmless special-device paths (/dev/null; NUL on Windows) are
// excluded from the check via [IsHarmlessDevicePath] so they do not force a
// confirmation when they appear alongside in-root paths.
func AllPathsInSessionRoots(ctx context.Context, input json.RawMessage) bool {
	roots := SessionRoots(ctx)
	if len(roots) == 0 {
		return false
	}

	var parsed any
	if err := json.Unmarshal(input, &parsed); err != nil {
		return false
	}

	strValues := ExtractJSONStrings(parsed)
	var allPaths []string
	for _, s := range strValues {
		if HasRelativeEscape(s) {
			return false // relative ".." escape cannot be assessed — fail closed.
		}
		if hasUnextractedWindowsPath(s) {
			return false // backslash-only Windows spelling cannot be assessed — fail closed.
		}
		allPaths = append(allPaths, ExtractPaths(s)...)
	}

	if len(allPaths) == 0 {
		return false
	}

	for _, p := range allPaths {
		cleaned := filepath.Clean(p)
		if IsHarmlessDevicePath(cleaned) {
			continue
		}
		if !pathInAnyRoot(ctx, cleaned, roots) {
			return false
		}
	}
	return true
}
