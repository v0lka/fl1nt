//go:build windows

// The shell tool this example demonstrates is platform-gated in fl1nt:
// bash_exec compiles only off Windows (tools/builtins/bash.go) and posh_exec
// only on Windows (tools/builtins/posh.go). This file and shell_unix.go are the
// example's single point of platform choice — main.go stays platform-neutral
// and builds on both, so the module is a real consumer of the package on every
// platform. The shell analysis it exercises is dialect-aware
// (AnalyzeShellCommandForJudge selects the flowsh frontend from the tool name),
// so the same criteria demo runs against PowerShell syntax here.

package main

import (
	"github.com/v0lka/fl1nt/tools"
	"github.com/v0lka/fl1nt/tools/builtins"
)

// newShellTool returns the platform shell-exec tool and its registration name:
// posh_exec on the Windows build, where PowerShell is the system shell.
func newShellTool() (tools.Tool, string, error) {
	tool, err := builtins.NewPoshExecTool(nil)
	if err != nil {
		return nil, "", err
	}
	return tool, tools.ToolPoshExec, nil
}
