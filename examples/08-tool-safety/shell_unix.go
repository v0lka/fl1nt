//go:build !windows

// The shell tool this example demonstrates is platform-gated in fl1nt:
// bash_exec compiles only off Windows (tools/builtins/bash.go) and posh_exec
// only on Windows (tools/builtins/posh.go). This file and shell_windows.go are
// the example's single point of platform choice — main.go stays
// platform-neutral and builds on both, so the module is a real consumer of the
// package on every platform.

package main

import (
	"github.com/v0lka/fl1nt/tools"
	"github.com/v0lka/fl1nt/tools/builtins"
)

// newShellTool returns the platform shell-exec tool and its registration name:
// bash_exec on the Unix build, where bash is a system primitive.
func newShellTool() (tools.Tool, string, error) {
	tool, err := builtins.NewBashExecTool(nil)
	if err != nil {
		return nil, "", err
	}
	return tool, tools.ToolBashExec, nil
}
