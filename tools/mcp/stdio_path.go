package mcp

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// This file owns the two spawn-time pieces that make a PATH composed for a
// stdio child process effective for the server's own launch:
//
//   - mergeStdioEnv layers explicit cfg.Env values over the allowlisted
//     inherited environment so an overridden variable reaches the child
//     exactly once, and
//   - resolveStdioCommand looks a bare command name up in the PATH the CHILD
//     will see, because os/exec resolves it in the PARENT's PATH instead.
//
// Both operate on operator-authored config (trusted input per SECURITY.md's
// threat model), and both are pure functions of (input, goos) so their
// platform semantics are testable on any host.

// mergeStdioEnv layers the explicit cfg.Env values over the allowlisted
// inherited environment for the current host OS. An inherited entry whose
// variable is also declared in cfg.Env is dropped before the cfg.Env value is
// appended, so exactly one spelling of each overridden variable reaches the
// child — the pre-existing documented contract ("explicit cfg.Env entries are
// applied on top of the allowlist and always win") previously held only by
// os/exec's environment dedup, which keeps the LAST of duplicate entries: the
// child ended up with the right value, but the slice handed to the command
// factory carried both, and on Windows — where names match case-insensitively
// — an inherited `Path` plus an explicit `PATH` left which spelling survives
// to map iteration order. The merge makes the winner structural. Values are
// not filtered or sanitized: an explicit cfg.Env entry is operator intent and
// is forwarded verbatim (the same trust rule safeStdioEnv documents).
func mergeStdioEnv(raw []string, overrides map[string]string) []string {
	return mergeStdioEnvForOS(raw, overrides, runtime.GOOS)
}

// mergeStdioEnvForOS is the OS-parameterized core of mergeStdioEnv.
func mergeStdioEnvForOS(raw []string, overrides map[string]string, goos string) []string {
	if len(overrides) == 0 {
		return safeStdioEnvForOS(raw, goos)
	}
	inherited := safeStdioEnvForOS(raw, goos)
	out := make([]string, 0, len(inherited)+len(overrides))
	for _, entry := range inherited {
		key, _, _ := strings.Cut(entry, "=")
		if stdioEnvKeyDeclared(key, overrides, goos) {
			continue
		}
		out = append(out, entry)
	}
	for key, value := range overrides {
		out = append(out, key+"="+value)
	}
	return out
}

// stdioEnvKeyDeclared reports whether overrides declares the inherited
// variable named key. On Windows environment variable names are
// case-insensitive, so declaration is decided with a case-folded comparison
// (an inherited `Path` is overridden by an explicit `PATH`); elsewhere names
// compare exactly — an inherited `PATH` is not overridden by `Path`.
func stdioEnvKeyDeclared(key string, overrides map[string]string, goos string) bool {
	if goos == "windows" {
		for k := range overrides {
			if strings.EqualFold(k, key) {
				return true
			}
		}
		return false
	}
	_, ok := overrides[key]
	return ok
}

// stdioEnvPATH returns the PATH value the child process will see in env, the
// environment slice as it is handed to os/exec. The variable name is matched
// exactly ("PATH") everywhere except Windows, which matches environment
// names case-insensitively and commonly spells it `Path`. When env carries
// several PATH entries — or several case-variant spellings on Windows — the
// LAST one wins, mirroring os/exec's environment dedup (dedupEnvCase), which
// keeps the last occurrence; that is also the value a child's own PATH search
// observes.
func stdioEnvPATH(env []string, goos string) (string, bool) {
	value := ""
	found := false
	for _, entry := range env {
		key, v, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if goos == "windows" && strings.EqualFold(key, "PATH") || goos != "windows" && key == "PATH" {
			value, found = v, true
		}
	}
	return value, found
}

// resolveStdioCommand resolves a bare command name against the PATH in env —
// the environment the spawned child will receive — and returns the absolute
// path of the first executable match. os/exec resolves a command carrying no
// path separator through exec.LookPath, which searches the PARENT's PATH:
// cmd.Env shapes only the child, so a command whose executable lives in a
// directory the host added to the child's PATH (a managed node runtime, a
// tool-manager directory) fails to spawn no matter what the child's PATH
// says. Resolving here — in the command factory, at spawn time — makes the
// composed PATH effective for the launch itself, and re-runs on every
// (re)connect so dial-time environment changes apply.
//
// The walk mirrors exec.LookPath's per-platform rules (os/exec lp_unix.go /
// lp_windows.go) so the file that would win a PATH search over these
// directories wins here: directories in PATH order, an empty element skipped
// (it means the current directory on POSIX, and a stdio server's WorkDir can
// be an untrusted workspace), Unix requires an execute bit on a non-directory,
// Windows tries the PATHEXT suffixes in order with a command that already
// carries an extension tried first. A hit is returned as an absolute path
// (exec bypasses its PATH search for separator-bearing commands, which is
// what carries the rewrite to the spawn; the absolute form also keeps a
// relative PATH element resolving against the parent's working directory,
// as exec.LookPath itself would, even when cmd.Dir moves the child).
//
// The command is returned unchanged when it is empty, is not bare, when env
// declares no PATH, or when nothing executable matches: the spawn then
// behaves exactly as before this resolution existed — LookPath against the
// parent's own PATH, its error text included — so a miss never turns a
// working server into a broken one.
func resolveStdioCommand(command string, env []string) string {
	return resolveStdioCommandForOS(command, env, runtime.GOOS)
}

// resolveStdioCommandForOS is the OS-parameterized core of
// resolveStdioCommand; goos selects the PATH-list separator, the name-matching
// and the executable rule, so the semantics of both platforms are testable on
// any host.
func resolveStdioCommandForOS(command string, env []string, goos string) string {
	if command == "" || !isBareCommand(command, goos) {
		return command
	}
	path, ok := stdioEnvPATH(env, goos)
	if !ok || path == "" {
		return command
	}
	var exts []string
	if goos == "windows" {
		exts = windowsPathExts()
	}
	for _, dir := range strings.Split(path, string(stdioPathListSeparator(goos))) {
		if dir == "" {
			continue
		}
		for _, candidate := range commandCandidates(command, goos, exts) {
			joined := filepath.Join(dir, candidate)
			if !isExecutableFile(joined, goos) {
				continue
			}
			if abs, err := filepath.Abs(joined); err == nil {
				return abs
			}
			return joined
		}
	}
	return command
}

// stdioPathListSeparator returns the PATH list separator of goos — ';' on
// Windows, ':' elsewhere (os.PathListSeparator's sibling, parameterized for
// cross-platform tests).
func stdioPathListSeparator(goos string) rune {
	if goos == "windows" {
		return ';'
	}
	return ':'
}

// isBareCommand reports whether command would go through exec's PATH search
// on goos: a name carrying no path separator — and no drive or separator on
// Windows, whose LookPath routes anything with ":" / "\" / "/" to the direct
// path (os/exec lp_windows.go). A path-bearing command is handed to the OS
// as-is, so the PATH walk leaves it alone.
func isBareCommand(command, goos string) bool {
	if goos == "windows" {
		return !strings.ContainsAny(command, `:\/`)
	}
	return !strings.Contains(command, "/")
}

// hasWindowsExt mirrors exec's hasExt (os/exec lp_windows.go): a dot after
// the last separator — "npx.cmd" carries one, "dir.name\npx" does not.
func hasWindowsExt(file string) bool {
	i := strings.LastIndex(file, ".")
	if i < 0 {
		return false
	}
	return strings.LastIndexAny(file, `:\/`) < i
}

// windowsPathExts mirrors exec's PATHEXT rule (pathExt, os/exec
// lp_windows.go): the variable when set — lowercased, ";"-split, empty
// elements skipped, a leading dot ensured — else .com/.exe/.bat/.cmd.
// Windows resolves executables by extension, so the walk must try the same
// suffixes LookPath would.
func windowsPathExts() []string {
	var exts []string
	if x := os.Getenv("PATHEXT"); x != "" {
		for _, e := range strings.Split(strings.ToLower(x), ";") {
			if e == "" {
				continue
			}
			if e[0] != '.' {
				e = "." + e
			}
			exts = append(exts, e)
		}
		return exts
	}
	return []string{".com", ".exe", ".bat", ".cmd"}
}

// commandCandidates lists the file names to try for a bare command in one
// directory, in exec's order (findExecutable, os/exec lp_windows.go): the
// name itself first when it already carries an extension, then the name with
// each PATHEXT suffix appended — so "npx" resolves "npx.cmd" and the weird
// "foo.bat.exe" spelling still resolves. Unix tries the bare name only; it
// has no executable-extension rule.
func commandCandidates(command, goos string, exts []string) []string {
	if goos != "windows" {
		return []string{command}
	}
	candidates := make([]string, 0, len(exts)+1)
	if hasWindowsExt(command) {
		candidates = append(candidates, command)
	}
	for _, e := range exts {
		candidates = append(candidates, command+e)
	}
	return candidates
}

// isExecutableFile reports whether path is an executable regular file under
// goos's rule: Windows needs existence and not-a-directory (exec's chkStat —
// it never consults execute bits), Unix additionally requires an execute bit
// (mode&0111, the mode-bit fallback of exec's findExecutable — its Eaccess
// fast path is not exported).
func isExecutableFile(path, goos string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	if goos == "windows" {
		return true
	}
	return info.Mode()&0o111 != 0
}
