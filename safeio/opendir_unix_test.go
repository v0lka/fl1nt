//go:build unix

package safeio

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"
)

// TestOpenDir_RefusesFIFOWithoutBlocking proves the directory open cannot be
// wedged by a planted FIFO: the O_NONBLOCK open returns immediately and the
// fstat refuses the non-directory target.
func TestOpenDir_RefusesFIFOWithoutBlocking(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "pipe")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Skipf("mkfifo: %v", err)
	}

	done := make(chan struct{})
	var err error
	go func() {
		defer close(done)
		_, err = OpenDir(fifo)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("OpenDir(%q) blocked on a FIFO; want an immediate refusal", fifo)
	}
	if err == nil {
		t.Fatalf("OpenDir(%q) error = nil; want ErrNotDirectory", fifo)
	}
	if !errors.Is(err, ErrNotDirectory) {
		t.Fatalf("OpenDir(%q) error = %v; want errors.Is(err, ErrNotDirectory)", fifo, err)
	}
}

// TestOpenDir_RefusesRegularFile keeps the type contract explicit: only a real
// directory is returned.
func TestOpenDir_RefusesRegularFile(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, err := OpenDir(file); !errors.Is(err, ErrNotDirectory) {
		t.Fatalf("OpenDir(%q) error = %v; want errors.Is(err, ErrNotDirectory)", file, err)
	}
}

// TestOpenDir_ListsDirectory proves the returned handle is usable with ReadDir.
func TestOpenDir_ListsDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "entry.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	f, err := OpenDir(dir)
	if err != nil {
		t.Fatalf("OpenDir(%q): %v", dir, err)
	}
	defer func() { _ = f.Close() }()
	entries, err := f.ReadDir(-1)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "entry.txt" {
		t.Fatalf("ReadDir = %v; want the single entry entry.txt", entries)
	}
}

// TestMkdirAllRealWithin_ConcurrentLinkSwapNeverEscapes is the regression test
// for the check-then-create window: while a symlink at a component of the
// request is flipped between a real directory and a link pointing outside the
// boundary, no call may ever create anything on the far side of the link.
func TestMkdirAllRealWithin_ConcurrentLinkSwapNeverEscapes(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("MkdirAll(root): %v", err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatalf("MkdirAll(outside): %v", err)
	}

	component := filepath.Join(root, "swap")
	target := filepath.Join(root, "swap", "created")

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			// Alternate between an escaping link and a real directory. Remove
			// first so the entry can be replaced.
			_ = os.Remove(component)
			if err := os.Symlink(outside, component); err == nil {
				_ = os.Remove(component)
			}
			_ = os.Mkdir(component, 0o755)
		}
	}()

	for i := 0; i < 300; i++ {
		_ = MkdirAllRealWithin(root, target, 0o755)
		if _, err := os.Lstat(filepath.Join(outside, "created")); err == nil {
			close(stop)
			wg.Wait()
			t.Fatalf("iteration %d: MkdirAllRealWithin created %q outside the boundary", i, filepath.Join(outside, "created"))
		}
	}
	close(stop)
	wg.Wait()
}
