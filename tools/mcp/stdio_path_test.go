package mcp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// envCount counts how many entries in env declare the variable named key —
// exactly on Unix-like goos, case-insensitively on Windows, matching how the
// child process itself resolves variable names.
func envCount(env []string, key, goos string) int {
	count := 0
	for _, entry := range env {
		k, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if goos == "windows" && strings.EqualFold(k, key) || goos != "windows" && k == key {
			count++
		}
	}
	return count
}

func TestMergeStdioEnvForOS(t *testing.T) {
	raw := []string{
		"PATH=/inherited/bin",
		"HOME=/home/op",
		"LANG=C.UTF-8",
		"OPENAI_API_KEY=sk-secret",
		"LC_CTYPE=en_US.UTF-8",
		"LC_ALL=C",
	}

	tests := []struct {
		name      string
		raw       []string
		goos      string
		overrides map[string]string
		check     func(t *testing.T, env []string)
	}{
		{
			name: "no overrides keeps the allowlist untouched",
			raw:  raw,
			check: func(t *testing.T, env []string) {
				if envCount(env, "PATH", "linux") != 1 || !strings.Contains(strings.Join(env, "\n"), "/inherited/bin") {
					t.Errorf("inherited PATH lost without overrides: %q", env)
				}
				if strings.Contains(strings.Join(env, "\n"), "sk-secret") {
					t.Errorf("secret leaked through the merge: %q", env)
				}
			},
		},
		{
			name: "overridden PATH replaces the inherited entry exactly once",
			raw:  raw,
			goos: "linux",
			overrides: map[string]string{
				"PATH": "/managed/node/bin:/usr/bin",
			},
			check: func(t *testing.T, env []string) {
				if got := envCount(env, "PATH", "linux"); got != 1 {
					t.Fatalf("PATH declared %d times, want 1: %q", got, env)
				}
				joined := strings.Join(env, "\n")
				if !strings.Contains(joined, "PATH=/managed/node/bin:/usr/bin") {
					t.Errorf("explicit PATH value missing: %q", env)
				}
				if strings.Contains(joined, "/inherited/bin") {
					t.Errorf("inherited PATH survived the override: %q", env)
				}
				if !strings.Contains(joined, "HOME=/home/op") {
					t.Errorf("unrelated inherited variable dropped: %q", env)
				}
			},
		},
		{
			name: "windows case-variant override replaces the inherited Path",
			raw:  raw,
			goos: "windows",
			overrides: map[string]string{
				"PATH": "C:\\managed\\node\\bin",
			},
			check: func(t *testing.T, env []string) {
				if got := envCount(env, "PATH", "windows"); got != 1 {
					t.Fatalf("PATH/Path declared %d times, want 1: %q", got, env)
				}
				joined := strings.Join(env, "\n")
				if !strings.Contains(joined, "PATH=C:\\managed\\node\\bin") {
					t.Errorf("explicit PATH value missing: %q", env)
				}
				if strings.Contains(joined, "/inherited/bin") {
					t.Errorf("inherited Path survived the case-folded override: %q", env)
				}
			},
		},
		{
			name: "windows lowercase override also wins case-insensitively",
			raw:  raw,
			goos: "windows",
			overrides: map[string]string{
				"path": "C:\\x",
			},
			check: func(t *testing.T, env []string) {
				if got := envCount(env, "PATH", "windows"); got != 1 {
					t.Fatalf("PATH/Path declared %d times, want 1: %q", got, env)
				}
				if strings.Contains(strings.Join(env, "\n"), "/inherited/bin") {
					t.Errorf("inherited Path survived the lowercase override: %q", env)
				}
			},
		},
		{
			name: "unix override is exact-match only",
			raw:  raw,
			goos: "linux",
			overrides: map[string]string{
				"Path": "/shadow",
			},
			check: func(t *testing.T, env []string) {
				// "Path" is not the PATH on Unix: the inherited PATH stays and
				// the explicit "Path" rides alongside as a distinct variable.
				if got := envCount(env, "PATH", "linux"); got != 1 {
					t.Errorf("inherited PATH disturbed by a case-variant override: %q", env)
				}
				if !strings.Contains(strings.Join(env, "\n"), "Path=/shadow") {
					t.Errorf("explicit Path variable dropped: %q", env)
				}
			},
		},
		{
			name: "non-allowlisted override is forwarded verbatim",
			raw:  raw,
			goos: "linux",
			overrides: map[string]string{
				"GLAB_TOKEN": "explicit-secret",
			},
			check: func(t *testing.T, env []string) {
				joined := strings.Join(env, "\n")
				if !strings.Contains(joined, "GLAB_TOKEN=explicit-secret") {
					t.Errorf("explicit non-allowlisted variable dropped: %q", env)
				}
				if strings.Contains(joined, "sk-secret") {
					t.Errorf("inherited secret leaked: %q", env)
				}
			},
		},
		{
			name: "LC_ override drops only the matching variable",
			raw:  raw,
			goos: "linux",
			overrides: map[string]string{
				"LC_ALL": "en_US.UTF-8",
			},
			check: func(t *testing.T, env []string) {
				joined := strings.Join(env, "\n")
				if !strings.Contains(joined, "LC_ALL=en_US.UTF-8") {
					t.Errorf("explicit LC_ALL missing: %q", env)
				}
				if strings.Contains(joined, "LC_ALL=C") {
					t.Errorf("inherited LC_ALL survived the override: %q", env)
				}
				if !strings.Contains(joined, "LC_CTYPE=en_US.UTF-8") {
					t.Errorf("sibling LC_ variable dropped: %q", env)
				}
			},
		},
		{
			name:      "empty raw environment yields exactly the overrides",
			raw:       nil,
			goos:      "linux",
			overrides: map[string]string{"PATH": "/only", "GLAB_TOKEN": "t"},
			check: func(t *testing.T, env []string) {
				if len(env) != 2 {
					t.Fatalf("env = %q, want exactly the two overrides", env)
				}
				joined := strings.Join(env, "\n")
				if !strings.Contains(joined, "PATH=/only") || !strings.Contains(joined, "GLAB_TOKEN=t") {
					t.Errorf("override values missing: %q", env)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.check(t, mergeStdioEnvForOS(tt.raw, tt.overrides, tt.goos))
		})
	}
}

func TestStdioEnvPATH(t *testing.T) {
	tests := []struct {
		name string
		env  []string
		goos string
		want string
		ok   bool
	}{
		{name: "unix exact", env: []string{"PATH=/a:/b", "HOME=/h"}, goos: "linux", want: "/a:/b", ok: true},
		{name: "unix case-variant is not the PATH", env: []string{"Path=/x"}, goos: "linux", want: "", ok: false},
		{name: "unix last entry wins", env: []string{"PATH=/a", "PATH=/b"}, goos: "linux", want: "/b", ok: true},
		{name: "windows process-typical spelling", env: []string{"Path=C:\\w"}, goos: "windows", want: "C:\\w", ok: true},
		{name: "windows case-folded last wins", env: []string{"PATH=/a", "Path=/b"}, goos: "windows", want: "/b", ok: true},
		{name: "no PATH declared", env: []string{"HOME=/h"}, goos: "windows", want: "", ok: false},
		{name: "malformed entries skipped", env: []string{"PATH", "PATH=/ok"}, goos: "linux", want: "/ok", ok: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := stdioEnvPATH(tt.env, tt.goos)
			if got != tt.want || ok != tt.ok {
				t.Errorf("stdioEnvPATH(%q, %s) = (%q, %t), want (%q, %t)", tt.env, tt.goos, got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestIsBareCommand(t *testing.T) {
	tests := []struct {
		command string
		goos    string
		want    bool
	}{
		{"npx", "linux", true},
		{"npx.cmd", "linux", true}, // a dot is not a separator on Unix
		{"/bin/ls", "linux", false},
		{"dir/ls", "linux", false},
		{"./ls", "linux", false},
		{"npx", "windows", true},
		{"npx.cmd", "windows", true},
		{`C:\tools\npx.cmd`, "windows", false},
		{`tools\npx`, "windows", false},
		{"tools/npx", "windows", false},
		{"c:npx", "windows", false}, // drive-qualified
	}

	for _, tt := range tests {
		if got := isBareCommand(tt.command, tt.goos); got != tt.want {
			t.Errorf("isBareCommand(%q, %s) = %t, want %t", tt.command, tt.goos, got, tt.want)
		}
	}
}

func TestHasWindowsExt(t *testing.T) {
	tests := []struct {
		file string
		want bool
	}{
		{"npx.cmd", true},
		{"a.b.c", true},
		{"noext", false},
		{`dir.name\npx`, false}, // the last dot precedes the separator
		{".hidden", true},       // a leading dot is still after no separator
	}

	for _, tt := range tests {
		if got := hasWindowsExt(tt.file); got != tt.want {
			t.Errorf("hasWindowsExt(%q) = %t, want %t", tt.file, got, tt.want)
		}
	}
}

func TestWindowsPathExts(t *testing.T) {
	t.Run("unset falls back to the default set", func(t *testing.T) {
		got := windowsPathExts()
		want := []string{".com", ".exe", ".bat", ".cmd"}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("windowsPathExts() = %q, want %q", got, want)
		}
	})

	t.Run("variable is lowercased, split, dot-prefixed, empties skipped", func(t *testing.T) {
		t.Setenv("PATHEXT", ".COM;EXE;.BA;")
		got := windowsPathExts()
		want := []string{".com", ".exe", ".ba"}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("windowsPathExts() = %q, want %q", got, want)
		}
	})
}

func TestCommandCandidates(t *testing.T) {
	tests := []struct {
		name    string
		command string
		goos    string
		exts    []string
		want    []string
	}{
		{
			name:    "unix tries the bare name only",
			command: "npx",
			goos:    "linux",
			want:    []string{"npx"},
		},
		{
			name:    "windows without own extension appends PATHEXT in order",
			command: "npx",
			goos:    "windows",
			exts:    []string{".com", ".exe"},
			want:    []string{"npx.com", "npx.exe"},
		},
		{
			// exec appends each PATHEXT suffix to the FULL command, so a
			// command that already carries an extension yields the compound
			// "npx.cmd.exe" spellings too (findExecutable, os/exec
			// lp_windows.go) — not "npx.exe".
			name:    "windows own extension first",
			command: "npx.cmd",
			goos:    "windows",
			exts:    []string{".com", ".exe", ".bat", ".cmd"},
			want:    []string{"npx.cmd", "npx.cmd.com", "npx.cmd.exe", "npx.cmd.bat", "npx.cmd.cmd"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := commandCandidates(tt.command, tt.goos, tt.exts)
			if strings.Join(got, ",") != strings.Join(tt.want, ",") {
				t.Errorf("commandCandidates(%q, %s, %q) = %q, want %q", tt.command, tt.goos, tt.exts, got, tt.want)
			}
		})
	}
}

func TestResolveStdioCommandForOS_MissesLeaveCommandUnchanged(t *testing.T) {
	// Pure cases — no filesystem dependency, so both platform semantics run
	// on any host (a miss on a foreign goos stats a path built with the
	// host's separators, which never exists).
	tests := []struct {
		name    string
		command string
		env     []string
		goos    string
	}{
		{name: "empty command", command: "", env: []string{"PATH=/bin"}, goos: "linux"},
		{name: "unix path-bearing", command: "/bin/ls", env: []string{"PATH=/bin"}, goos: "linux"},
		{name: "unix relative path", command: "dir/ls", env: []string{"PATH=/bin"}, goos: "linux"},
		{name: "windows absolute", command: `C:\tools\npx.cmd`, env: []string{"PATH=C:\\tools"}, goos: "windows"},
		{name: "windows relative", command: `tools\npx`, env: []string{"PATH=C:\\tools"}, goos: "windows"},
		{name: "windows forward slash", command: "tools/npx", env: []string{"PATH=C:\\tools"}, goos: "windows"},
		{name: "windows drive-qualified", command: "c:npx", env: []string{"PATH=C:\\tools"}, goos: "windows"},
		{name: "no PATH in env", command: "npx", env: []string{"HOME=/h"}, goos: "linux"},
		{name: "unix miss", command: "fl1nt-no-such-binary", env: []string{"PATH=/nonexistent-fl1nt-dir"}, goos: "linux"},
		{name: "unix miss with empty elements", command: "fl1nt-no-such-binary", env: []string{"PATH=:/nonexistent-fl1nt-dir::"}, goos: "linux"},
		{name: "windows miss", command: "fl1nt-no-such-binary", env: []string{"PATH=C:\\nonexistent-fl1nt-dir"}, goos: "windows"},
		{name: "windows miss case-variant PATH key", command: "fl1nt-no-such-binary", env: []string{"Path=C:\\nonexistent-fl1nt-dir"}, goos: "windows"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := resolveStdioCommandForOS(tt.command, tt.env, tt.goos); got != tt.command {
				t.Errorf("resolveStdioCommandForOS(%q, %q, %s) = %q, want the command unchanged",
					tt.command, tt.env, tt.goos, got)
			}
		})
	}
}

func TestResolveStdioCommandForOS_FilesystemHits(t *testing.T) {
	// These cases stat real files, so they run only for the host's own OS:
	// a foreign goos would build candidate paths with the wrong separators.
	goos := runtime.GOOS

	dir := t.TempDir()
	joined := func(name string) string { return filepath.Join(dir, name) }

	if goos == "windows" {
		if err := os.WriteFile(joined("hitbin.exe"), []byte("stub"), 0o644); err != nil {
			t.Fatalf("write candidate: %v", err)
		}
	} else {
		if err := os.WriteFile(joined("hitbin"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatalf("write candidate: %v", err)
		}
		if err := os.WriteFile(joined("noexec"), []byte("#!/bin/sh\nexit 0\n"), 0o644); err != nil {
			t.Fatalf("write non-executable candidate: %v", err)
		}
	}

	pathValue := dir
	command := "hitbin"
	env := []string{"PATH=" + pathValue}

	t.Run("hit resolves to the absolute candidate", func(t *testing.T) {
		want := joined("hitbin")
		if goos == "windows" {
			want = joined("hitbin.exe") // PATHEXT order: .com miss, .exe hit
		}
		got := resolveStdioCommandForOS(command, env, goos)
		if got != want {
			t.Errorf("resolveStdioCommandForOS(%q, %q, %s) = %q, want %q", command, env, goos, got, want)
		}
	})

	if goos != "windows" {
		t.Run("unix requires the execute bit", func(t *testing.T) {
			got := resolveStdioCommandForOS("noexec", env, goos)
			if got != "noexec" {
				t.Errorf("non-executable file resolved to %q, want the command unchanged", got)
			}
		})

		t.Run("directories are walked in PATH order", func(t *testing.T) {
			other := t.TempDir()
			if err := os.WriteFile(filepath.Join(other, "hitbin"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
				t.Fatalf("write candidate: %v", err)
			}
			// The first directory to contain the executable wins.
			first := resolveStdioCommandForOS("hitbin", []string{"PATH=" + other + ":" + dir}, goos)
			if first != filepath.Join(other, "hitbin") {
				t.Errorf("first PATH directory lost precedence: %q", first)
			}
		})
	}
}

// TestServer_Connect_StdioResolvesBareCommandThroughChildPATH is the
// end-to-end proof: the stdio command is a bare name whose executable exists
// ONLY in a directory the child's env PATH points at (the copied test binary
// re-executed as the scripted wedge helper). os/exec alone cannot spawn it —
// exec.LookPath searches the parent's PATH — so a successful handshake proves
// the factory resolved the command through the child's PATH. The same spawn
// also pins the merge: the child env carries exactly one PATH entry (the
// explicit one; the inherited allowlisted PATH was dropped, not appended
// after).
func TestServer_Connect_StdioResolvesBareCommandThroughChildPATH(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test binary path: %v", err)
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, filepath.Base(exe))
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatalf("read test binary: %v", err)
	}
	if err := os.WriteFile(binary, data, 0o755); err != nil {
		t.Fatalf("copy test binary into the child-only PATH directory: %v", err)
	}

	s := newServer("bare-path")
	t.Cleanup(func() { _ = s.Close() })

	cfg := ServerConfig{
		Transport:   "stdio",
		Command:     filepath.Base(exe),
		Env:         map[string]string{stdioHelperEnvVar: stdioHelperWedge, "PATH": dir},
		Timeout:     10 * time.Second,
		CallTimeout: 10 * time.Second,
	}
	if err := s.Connect(context.Background(), cfg); err != nil {
		t.Fatalf("Connect through a child-PATH-resolved bare command: %v", err)
	}
	if !s.IsConnected() {
		t.Fatal("server must report connected after the handshake")
	}

	s.mu.RLock()
	cmd, cmdEnv := s.stdioCmd, s.stdioCmd.Env
	s.mu.RUnlock()
	if cmd == nil {
		t.Fatal("stdio child handle not captured")
	}
	if cmd.Path != binary {
		t.Errorf("child command = %q, want the resolved copy %q", cmd.Path, binary)
	}
	if got := envCount(cmdEnv, "PATH", runtime.GOOS); got != 1 {
		t.Errorf("child PATH declared %d times, want 1 (merge must drop the inherited entry): %q", got, cmdEnv)
	}
	if path, ok := stdioEnvPATH(cmdEnv, runtime.GOOS); !ok || path != dir {
		t.Errorf("child PATH = (%q, %t), want (%q, true)", path, ok, dir)
	}
}

// TestServer_Connect_StdioCommandMissKeepsParentLookup pins the miss branch:
// a bare command that nothing in the child PATH resolves stays verbatim, so
// the spawn fails exactly as it would have without the resolution — through
// exec.LookPath against the parent's PATH — with the transport's spawn
// error, not a timeout and not a resolution-specific error.
func TestServer_Connect_StdioCommandMissKeepsParentLookup(t *testing.T) {
	s := newServer("bare-miss")
	t.Cleanup(func() { _ = s.Close() })

	cfg := ServerConfig{
		Transport: "stdio",
		Command:   "fl1nt-no-such-helper-binary",
		Env:       map[string]string{"PATH": t.TempDir()},
		Timeout:   5 * time.Second,
	}
	err := s.Connect(context.Background(), cfg)
	if err == nil {
		t.Fatal("expected the spawn to fail for a command nothing resolves")
	}
	var timeoutErr *TimeoutError
	if errors.As(err, &timeoutErr) {
		t.Fatalf("spawn failure misreported as a handshake timeout: %v", err)
	}
	if !strings.Contains(err.Error(), "failed to start command") {
		t.Errorf("error should surface the transport's spawn failure, got: %v", err)
	}
}
