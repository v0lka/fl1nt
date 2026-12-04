//go:build unix

package builtins

import (
	"context"
	"encoding/json"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestListDirectoryTool_FIFODoesNotBlock is the regression test for the
// blocking-open finding: os.Open on a FIFO waits for a writer forever, so a
// planted named pipe under a session directory used to hang the always-allowed
// list_directory call (and with it the agent step). safeio.OpenDir opens
// O_NONBLOCK and refuses the non-directory target immediately.
func TestListDirectoryTool_FIFODoesNotBlock(t *testing.T) {
	tool := NewListDirectoryTool()
	tmpDir := t.TempDir()
	fifo := filepath.Join(tmpDir, "pipe")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Skipf("mkfifo: %v", err)
	}

	input, _ := json.Marshal(map[string]string{"path": fifo})
	type outcome struct {
		resultErr error
	}
	done := make(chan outcome, 1)
	go func() {
		_, err := tool.Execute(context.Background(), input)
		done <- outcome{resultErr: err}
	}()

	select {
	case got := <-done:
		if got.resultErr != nil {
			t.Fatalf("Execute returned a Go error: %v", got.resultErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("list_directory blocked on a FIFO; want an immediate refusal")
	}
}
