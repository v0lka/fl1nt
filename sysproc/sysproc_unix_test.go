//go:build !windows

package sysproc

import (
	"context"
	"errors"
	"os/exec"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestHideConsole(t *testing.T) {
	cmd := exec.CommandContext(context.Background(), "echo", "test")

	// HideConsole must not crash when called before Start/Run on any platform.
	HideConsole(cmd)

	// On non-Windows platforms, HideConsole is a no-op and must not
	// modify SysProcAttr.
	if cmd.SysProcAttr != nil {
		t.Error("HideConsole must not modify SysProcAttr on non-Windows platforms")
	}
}

func TestAssignKillOnCloseJobNoOp(t *testing.T) {
	cmd := exec.CommandContext(context.Background(), "echo", "test")

	// AssignKillOnCloseJob must be a no-op on non-Windows platforms: a nil
	// error and a safe-to-call cleanup, callable even before Start.
	cleanup, err := AssignKillOnCloseJob(cmd)
	if err != nil {
		t.Fatalf("AssignKillOnCloseJob returned error on non-Windows: %v", err)
	}
	if cleanup == nil {
		t.Fatal("AssignKillOnCloseJob returned nil cleanup on non-Windows")
	}
	// cleanup must be safely callable and idempotent.
	cleanup()
	cleanup()
}

// TestKillTreeAfterWaitIsNoOp pins the ownership guard: a kill that arrives
// after cmd.Wait has reaped the child must signal nothing. Without the guard
// the group kill fails (ESRCH: no such group) and the fallback
// cmd.Process.Kill reports os.ErrProcessDone, so a nil error here is proof the
// guard short-circuited before either system call.
func TestKillTreeAfterWaitIsNoOp(t *testing.T) {
	cmd := exec.CommandContext(context.Background(), "sh", "-c", "exit 0")
	SetProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if err := KillTree(cmd); err != nil {
		t.Errorf("KillTree after Wait = %v, want nil (ownership guard)", err)
	}
	if err := KillGroup(cmd); err != nil {
		t.Errorf("KillGroup after Wait = %v, want nil (ownership guard)", err)
	}
}

// TestKillTreeAfterWaitSignalsNothing is the behavioural half of the same
// guard: a sentinel process is placed in the reaped child's process group, so
// the group is still alive and signalable when KillTree runs. The guard must
// leave it alone — an unguarded syscall.Kill(-pid, SIGKILL) would reap it.
func TestKillTreeAfterWaitSignalsNothing(t *testing.T) {
	child := exec.CommandContext(context.Background(), "sleep", "1")
	SetProcessGroup(child)
	if err := child.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	pgid := child.Process.Pid

	// Join the child's group so the group outlives the (reaped) leader.
	sentinel := exec.CommandContext(context.Background(), "sleep", "30")
	sentinel.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: pgid}
	if err := sentinel.Start(); err != nil {
		_ = child.Process.Kill()
		_ = child.Wait()
		t.Fatalf("start sentinel in group %d: %v", pgid, err)
	}
	// Exactly one goroutine reaps the sentinel: Wait must never be called
	// twice on the same Cmd (that is an os/exec data race).
	sentinelDone := make(chan error, 1)
	go func() { sentinelDone <- sentinel.Wait() }()
	defer func() {
		// Reap the sentinel (it outlives the child by design).
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		<-sentinelDone //nolint:errcheck // reap only: the sentinel was just SIGKILLed, so its Wait error is the expected kill artifact; the receive exists to join the reaping goroutine before the test returns
	}()

	if err := child.Wait(); err != nil {
		t.Fatalf("wait for child: %v", err)
	}

	if err := KillTree(child); err != nil {
		t.Errorf("KillTree after Wait = %v, want nil", err)
	}

	// The sentinel must still be running: the guard signalled no one.
	select {
	case err := <-sentinelDone:
		t.Fatalf("KillTree signalled the reaped child's process group: sentinel exited (%v)", err)
	case <-time.After(500 * time.Millisecond):
	}
}

// TestKillGroupTerminatesProcessGroup pins the live path: a child in its own
// group (Setpgid) that spawned a background descendant is killed whole — the
// child reports the SIGKILL exit and the group empties, so the descendant did
// not survive as an orphan holding the pipes.
func TestKillGroupTerminatesProcessGroup(t *testing.T) {
	cmd := exec.CommandContext(context.Background(), "sh", "-c", "sleep 30 & wait")
	SetProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	pgid := cmd.Process.Pid
	defer func() { _ = syscall.Kill(-pgid, syscall.SIGKILL) }()

	if err := KillGroup(cmd); err != nil {
		t.Fatalf("KillGroup: %v", err)
	}

	err := cmd.Wait()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("Wait = %v, want *exec.ExitError from the group SIGKILL", err)
	}
	ws, ok := exitErr.Sys().(syscall.WaitStatus)
	if !ok {
		t.Fatalf("WaitStatus = %T, want syscall.WaitStatus", exitErr.Sys())
	}
	if !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
		t.Errorf("child exit = %v, want SIGKILL", ws)
	}

	// The whole group is gone, descendant included (kill(-pgid, 0) reports
	// ESRCH once no member, zombies aside, is left).
	deadline := time.Now().Add(2 * time.Second)
	for {
		if kerr := syscall.Kill(-pgid, syscall.Signal(0)); errors.Is(kerr, syscall.ESRCH) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("process group %d still has a live member: the descendant survived KillGroup", pgid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestKillGroupToleratesUnstartedCommand pins the nil paths: nothing to do is
// a nil error, never a panic or a kill against pid 0 (which would signal the
// caller's own process group).
func TestKillGroupToleratesUnstartedCommand(t *testing.T) {
	if err := KillGroup(nil); err != nil {
		t.Errorf("KillGroup(nil) = %v, want nil", err)
	}
	if err := KillTree(nil); err != nil {
		t.Errorf("KillTree(nil) = %v, want nil", err)
	}
	cmd := exec.CommandContext(context.Background(), "true")
	if err := KillGroup(cmd); err != nil {
		t.Errorf("KillGroup(unstarted) = %v, want nil", err)
	}
	if err := KillTree(cmd); err != nil {
		t.Errorf("KillTree(unstarted) = %v, want nil", err)
	}
}

// TestKillGroup_ConcurrentWithWait exercises the ownership probe from a second
// goroutine while Wait reaps the child — the shape the shell tools' Cancel and
// the MCP close path produce — so `go test -race` covers the guard. The probe
// reads the os.Process handle rather than cmd.ProcessState, which Wait writes
// concurrently; a ProcessState read here is reported as a data race under -race.
func TestKillGroup_ConcurrentWithWait(t *testing.T) {
	var wg sync.WaitGroup
	for range 5 {
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", "exit 0")
		SetProcessGroup(cmd)
		if err := cmd.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = KillGroup(cmd)
		}()
		_ = cmd.Wait()
		wg.Wait()
	}
}
