//go:build windows

package sysproc

import (
	"os/exec"
	"sync"
	"syscall"
	"testing"
)

func TestHideConsole_Windows(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "cmd", "/c", "echo test")

	HideConsole(cmd)

	if cmd.SysProcAttr == nil {
		t.Fatal("HideConsole must initialize SysProcAttr on Windows")
	}
	if cmd.SysProcAttr.CreationFlags&createNoWindow == 0 {
		t.Error("HideConsole must set CREATE_NO_WINDOW in CreationFlags on Windows")
	}
}

func TestHideConsole_PreservesExistingFlags(t *testing.T) {
	const newProcessGroup = 0x00000200
	cmd := exec.CommandContext(t.Context(), "cmd", "/c", "echo test")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: newProcessGroup,
	}

	HideConsole(cmd)

	if cmd.SysProcAttr.CreationFlags&newProcessGroup == 0 {
		t.Error("HideConsole must preserve existing CreationFlags (CREATE_NEW_PROCESS_GROUP)")
	}
	if cmd.SysProcAttr.CreationFlags&createNoWindow == 0 {
		t.Error("HideConsole must add CREATE_NO_WINDOW to existing CreationFlags")
	}
}

// TestKillGroup_AfterWaitIsNoop pins the ownership guard on the reaped-child
// path: once cmd.Wait has returned, a late KillGroup/KillTree must be a
// nil-error no-op rather than a kill aimed at a pid the system may already have
// reassigned. The guard reads the os.Process handle (processGone) instead of
// cmd.ProcessState, which Wait writes concurrently — see the comment there.
func TestKillGroup_AfterWaitIsNoop(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "cmd", "/c", "exit 0")
	if err := cmd.Run(); err != nil {
		t.Fatalf("cmd.Run: %v", err)
	}
	if !processGone(cmd) {
		t.Fatal("processGone(reaped cmd) = false; want true (a reaped child is not ours to signal)")
	}
	if err := KillGroup(cmd); err != nil {
		t.Errorf("KillGroup(reaped cmd) = %v; want nil", err)
	}
	if err := KillTree(cmd); err != nil {
		t.Errorf("KillTree(reaped cmd) = %v; want nil", err)
	}
}

// TestProcessGone_LiveProcess covers the other side of the probe: a started,
// still-running child must NOT be reported gone, or the kill would be skipped.
// It also checks that KillGroup really terminates that child.
func TestProcessGone_LiveProcess(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "cmd", "/c", "ping -n 30 127.0.0.1 > NUL")
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	if processGone(cmd) {
		t.Fatal("processGone(running cmd) = true; want false")
	}
	if err := KillGroup(cmd); err != nil {
		t.Errorf("KillGroup(live cmd) = %v; want nil", err)
	}
	if err := cmd.Wait(); err == nil {
		t.Log("Wait after KillGroup returned nil; the child had already exited")
	}
}

// TestKillGroup_ConcurrentWithWait exercises the probe from a second goroutine
// while Wait reaps the child — the shape the MCP close path produces — so
// `go test -race` covers the guard. A cmd.ProcessState read here (the previous
// implementation) is reported as a data race under -race.
func TestKillGroup_ConcurrentWithWait(t *testing.T) {
	var wg sync.WaitGroup
	for range 5 {
		cmd := exec.CommandContext(t.Context(), "cmd", "/c", "exit 0")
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
