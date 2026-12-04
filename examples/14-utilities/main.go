// Command example14 demonstrates fl1nt's low-level, dependency-light
// primitives:
//
//   - pathutil: symlink-aware path containment and component algorithms;
//   - strutil:  UTF-8-safe truncation and visible-content detection;
//   - safeio:   hardened reads/writes (regular-file-only, size caps, atomic publish);
//   - sysproc:  child-process containment (process groups, tree kill);
//   - ignore:   multi-root .gitignore/.aiignore resolution;
//   - appendcodec: append-safe gzip/plain logging with magic detection.
//
// Fully offline; it works only inside a throwaway temp directory.
package main

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/v0lka/fl1nt/appendcodec"
	"github.com/v0lka/fl1nt/ignore"
	"github.com/v0lka/fl1nt/pathutil"
	"github.com/v0lka/fl1nt/safeio"
	"github.com/v0lka/fl1nt/strutil"
	"github.com/v0lka/fl1nt/sysproc"
)

func main() {
	tmp, err := os.MkdirTemp("", "fl1nt-utils-*")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(tmp)

	pathAlgorithms(tmp)
	strUtilities()
	safeIO(tmp)
	processContainment()
	ignoreResolution(tmp)
	appendCodecs(tmp)
}

func pathAlgorithms(tmp string) {
	fmt.Println("=== 1. pathutil ===")
	child := filepath.Join(tmp, "a", "b")
	_ = os.MkdirAll(child, 0o755)

	in, _ := pathutil.IsWithinPath(tmp, child)
	out, _ := pathutil.IsWithinPath(child, tmp)
	fmt.Printf("  IsWithinPath(tmp, tmp/a/b)=%v  IsWithinPath(child, tmp)=%v\n", in, out)
	fmt.Printf("  SplitPathComponents(%q)=%q\n", child, pathutil.SplitPathComponents(child))
	fmt.Printf("  CollapseDuplicateComponents(%q)=%q\n", "/a/b/a/b/c", pathutil.CollapseDuplicateComponents("/a/b/a/b/c"))
	fmt.Printf("  CollapseDuplicateComponents(%q)=%q\n", "/x/x/y", pathutil.CollapseDuplicateComponents("/x/x/y"))

	// ResolveExistingPrefix resolves the real path of an existing prefix and
	// re-joins the not-yet-existing remainder.
	real := filepath.Join(tmp, "real")
	_ = os.MkdirAll(real, 0o755)
	linkDir := filepath.Join(tmp, "linkdir")
	if err := os.Symlink(real, linkDir); err == nil {
		probe := filepath.Join(linkDir, "missing", "x")
		fmt.Printf("  ResolveExistingPrefix(%q)=%q\n", probe, pathutil.ResolveExistingPrefix(probe))
	}
	fmt.Printf("  DetectCaseInsensitive(tmp)=%v\n\n", pathutil.DetectCaseInsensitive(tmp))
}

func strUtilities() {
	fmt.Println("=== 2. strutil ===")
	s := "héllo wörld — 你好"
	fmt.Printf("  TruncateUTF8(%q, 5)=%q\n", s, strutil.TruncateUTF8(s, 5))
	multi := "line one\nline two is longer\nline three"
	fmt.Printf("  TruncateUTF8AtLineBoundary(..., 12)=%q\n", strutil.TruncateUTF8AtLineBoundary(multi, 12))
	fmt.Printf("  HasVisibleContent(\" \\u200b\")=%v  HasVisibleContent(\"x\")=%v\n", strutil.HasVisibleContent(" \u200b"), strutil.HasVisibleContent("x"))
	fmt.Printf("  InvisibleTrimSet=%q\n\n", strutil.InvisibleTrimSet)
}

func safeIO(tmp string) {
	fmt.Println("=== 3. safeio ===")
	p := filepath.Join(tmp, "atomic.txt")
	if err := safeio.WriteFileAtomic(p, []byte("atomic content"), 0o644); err != nil {
		fmt.Printf("  WriteFileAtomic error: %v\n", err)
	}
	b, err := safeio.ReadFile(p)
	fmt.Printf("  ReadFile=%q err=%v\n", string(b), err)

	big := filepath.Join(tmp, "big.bin")
	_ = os.WriteFile(big, make([]byte, 2048), 0o644)
	_, err = safeio.ReadFileLimited(big, 100)
	fmt.Printf("  ReadFileLimited(limit=100) error: %v (too-large=%v)\n", err, errors.Is(err, safeio.ErrTooLarge))

	// Opening a directory is refused: only regular files are readable.
	_, err = safeio.Open(tmp)
	fmt.Printf("  Open(directory) error: %v (not-regular=%v)\n", err, errors.Is(err, safeio.ErrNotRegular))

	// A symlink is refused by the no-follow variant.
	real := filepath.Join(tmp, "real.txt")
	_ = os.WriteFile(real, []byte("real"), 0o644)
	link := filepath.Join(tmp, "link.txt")
	if err := os.Symlink(real, link); err == nil {
		_, err = safeio.OpenFileNoFollow(link, os.O_RDONLY, 0)
		fmt.Printf("  OpenFileNoFollow(symlink) refused: %v\n", err)
	}
	fmt.Println()
}

func processContainment() {
	fmt.Println("=== 4. sysproc ===")
	if runtime.GOOS == "windows" {
		fmt.Println("  (skipped on Windows in this example)")
		return
	}
	ctx := context.Background()
	cmd := exec.CommandContext(ctx, "sh", "-c", "sleep 30")
	sysproc.SetProcessGroup(cmd) // own process group: whole tree is reaped
	sysproc.HideConsole(cmd)     // no-op off Windows
	if err := cmd.Start(); err != nil {
		fmt.Printf("  start error: %v\n", err)
		return
	}
	cleanup, jerr := sysproc.AssignKillOnCloseJob(cmd) // no-op off Windows
	defer cleanup()
	time.Sleep(50 * time.Millisecond)
	kerr := sysproc.KillTree(cmd) // kills the process group
	_ = cmd.Wait()
	fmt.Printf("  started pid=%d, AssignKillOnCloseJob err=%v, KillTree err=%v\n\n", cmd.Process.Pid, jerr, kerr)
}

func ignoreResolution(tmp string) {
	fmt.Println("=== 5. ignore ===")
	root := filepath.Join(tmp, "repo")
	_ = os.MkdirAll(filepath.Join(root, "sub", "tmp"), 0o755)
	_ = os.MkdirAll(filepath.Join(root, "build"), 0o755)
	_ = os.WriteFile(filepath.Join(root, ".gitignore"), []byte("*.log\nbuild/\n"), 0o644)
	_ = os.WriteFile(filepath.Join(root, ".aiignore"), []byte("secret.txt\n"), 0o644)
	_ = os.WriteFile(filepath.Join(root, "sub", ".gitignore"), []byte("tmp/\n"), 0o644)

	r, err := ignore.NewResolver(root)
	if err != nil {
		fmt.Printf("  resolver error: %v\n", err)
		return
	}
	cases := []struct {
		rel   string
		isDir bool
	}{
		{"app.log", false},
		{"build", true},
		{"sub/tmp", true},
		{"main.go", false},
	}
	for _, c := range cases {
		fmt.Printf("  Ignored(%q, dir=%v)=%v\n", c.rel, c.isDir, r.Ignored(filepath.Join(root, c.rel), c.isDir))
	}
	fmt.Printf("  IgnoredByAIIgnore(secret.txt)=%v\n", r.IgnoredByAIIgnore(filepath.Join(root, "secret.txt"), false))

	// Extra patterns layer gitignore-style rules on top.
	r2, err := ignore.NewResolverWithOptions(root, ignore.Options{ExtraPatterns: []string{"*.tmp"}})
	if err != nil {
		fmt.Printf("  resolver error: %v\n", err)
		return
	}
	fmt.Printf("  extra pattern *.tmp -> Ignored(scratch.tmp)=%v\n", r2.Ignored(filepath.Join(root, "scratch.tmp"), false))

	multi, err := ignore.NewMulti(nil, root, filepath.Join(tmp, "repo2"))
	if err == nil {
		fmt.Printf("  Multi.RootFor(app.log) matches repo: %v\n", multi.RootFor(filepath.Join(root, "app.log")) != nil)
	}
	fmt.Println()
}

func appendCodecs(tmp string) {
	fmt.Println("=== 6. appendcodec ===")
	gz := filepath.Join(tmp, "app.log.gz")

	// Two handles on the same path: records queue through one live encoder.
	w1, err := appendcodec.OpenAppend(gz, appendcodec.CodecGzip, appendcodec.MinWindowLog)
	if err != nil {
		fmt.Printf("  open gzip error: %v\n", err)
		return
	}
	_, _ = w1.Write([]byte("line one\n"))
	w2, err := appendcodec.OpenAppend(gz, appendcodec.CodecGzip, appendcodec.MinWindowLog)
	if err == nil {
		_, _ = w2.Write([]byte("line two\n"))
		_ = w2.Close()
	}
	_ = w1.Close()

	codec, err := appendcodec.DetectMagic(gz, nil)
	fmt.Printf("  DetectMagic(app.log.gz)=%v err=%v\n", codec, err)
	if f, err := os.Open(gz); err == nil {
		if zr, err := gzip.NewReader(f); err == nil {
			data, _ := io.ReadAll(zr)
			fmt.Printf("  decoded: %q\n", strings.ReplaceAll(string(data), "\n", "\\n"))
			_ = zr.Close()
		}
		_ = f.Close()
	}

	plain := filepath.Join(tmp, "app.jsonl")
	pw, err := appendcodec.OpenAppend(plain, appendcodec.CodecNone, 0)
	if err == nil {
		_, _ = pw.Write([]byte(`{"n":1}` + "\n"))
		_, _ = pw.Write([]byte(`{"n":2}` + "\n"))
		_ = pw.Close()
	}
	pc, _ := appendcodec.DetectMagic(plain, nil)
	fmt.Printf("  DetectMagic(app.jsonl)=%v (CodecNone=%v)\n", pc, pc == appendcodec.CodecNone)

	for _, name := range []string{"gzip", "zstd", "none", "xz"} {
		c, err := appendcodec.ParseCodec(name)
		fmt.Printf("  ParseCodec(%q)=%v err=%v\n", name, c, err)
	}
}
