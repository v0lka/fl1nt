// Command example07 demonstrates the fl1nt tool system: a registry that holds
// tools, validates their input, enforces fail-closed policies, and funnels
// risky calls through a confirmation callback.
//
// It exercises the built-in filesystem catalog (read/write/edit/list/glob/
// ripgrep/mkdir/delete) plus custom tools, policy overrides, schema
// validation, and profile filtering.
//
// Fully offline: it operates on a throwaway temp directory.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/v0lka/fl1nt/tools"
	"github.com/v0lka/fl1nt/tools/builtins"
)

// echoTool is a minimal custom tool built on tools.BaseTool.
type echoTool struct{ *tools.BaseTool }

func newEchoTool() *echoTool {
	return &echoTool{BaseTool: &tools.BaseTool{
		ToolName:        "echo",
		ToolDescription: "Echo the given text back.",
		ToolGroup:       tools.GroupSystem,
		Policy:          tools.PolicyAlwaysAllow,
		Schema:          json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}`),
	}}
}

func (t *echoTool) Execute(_ context.Context, input json.RawMessage) (tools.ToolResult, error) {
	var in struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(input, &in); err != nil {
		return tools.ParseInputError(err)
	}
	return tools.ToolResult{Content: "echo: " + in.Text}, nil
}

func main() {
	dir, err := os.MkdirTemp("", "fl1nt-tools-*")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)

	// The session's workspace/temp roots let the built-in judges auto-approve
	// reads and writes that stay inside them.
	ctx := tools.WithWorkspacePath(context.Background(), dir)
	ctx = tools.WithTempDir(ctx, dir)

	reg := tools.NewToolRegistry()
	for _, t := range []tools.Tool{
		builtins.NewReadFileTool(),
		builtins.NewWriteFileTool(),
		builtins.NewEditFileTool(),
		builtins.NewListDirectoryTool(),
		builtins.NewGlobTool(),
		builtins.NewRipgrepTool(),
		builtins.NewCreateDirectoryTool(),
		builtins.NewDeleteFileTool(),
		builtins.NewDeleteDirectoryTool(),
		newEchoTool(),
	} {
		reg.Register(t)
	}

	// A confirmation funnel: approve ordinary mutations, deny anything marked
	// DENY, and log the judge metadata carried on the request.
	reg.SetConfirmFunc(func(_ context.Context, req tools.ConfirmationRequest) (tools.ConfirmationResponse, error) {
		deny := strings.Contains(string(req.Input), "DENY")
		decision := "allow"
		if deny {
			decision = "deny"
		}
		fmt.Printf("  [confirm] tool=%s severity=%d reason_code=%q -> %s\n",
			req.ToolName, req.JudgeSeverity, req.JudgeReasonCode, decision)
		if deny {
			return tools.ConfirmDeny, nil
		}
		return tools.ConfirmAllowOnce, nil
	})

	fmt.Println("=== 1. built-in filesystem tools ===")
	call(ctx, reg, "create_directory", json.RawMessage(fmt.Sprintf(`{"path":%q}`, filepath.Join(dir, "src"))))
	writePath := filepath.Join(dir, "src", "hello.go")
	call(ctx, reg, "write_file", mustJSON(builtins.WriteFileInput{
		Path:    writePath,
		Content: "package main\n\nfunc main() { println(\"hi\") }\n",
	}))
	call(ctx, reg, "read_file", mustJSON(builtins.ReadFileInput{Path: writePath}))
	call(ctx, reg, "edit_file", mustJSON(builtins.EditFileInput{
		Path: writePath, OldString: `println("hi")`, NewString: `println("hello, fl1nt")`,
	}))
	call(ctx, reg, "list_directory", mustJSON(builtins.ListDirectoryInput{Path: filepath.Join(dir, "src")}))
	call(ctx, reg, "glob", mustJSON(builtins.GlobInput{Pattern: "**/*.go", Path: dir}))
	call(ctx, reg, "ripgrep", mustJSON(builtins.RipgrepInput{Pattern: "fl1nt", Path: dir}))

	fmt.Println("\n=== 2. input validation rejects malformed calls before dispatch ===")
	res := call(ctx, reg, "write_file", json.RawMessage(`{}`))
	fmt.Printf("  isError=%v kind=%q\n", res.IsError, res.ErrorKind)

	fmt.Println("\n=== 3. policies ===")
	// (a) AlwaysDeny blocks unconditionally.
	reg.Register(&denyTool{&tools.BaseTool{ToolName: "forbidden", ToolDescription: "never runs", ToolGroup: tools.GroupExecute, Policy: tools.PolicyAlwaysDeny}})
	call(ctx, reg, "forbidden", json.RawMessage(`{}`))

	// (b) The confirmation funnel denies this mutation.
	denyPath := filepath.Join(dir, "src", "denied.txt")
	res = call(ctx, reg, "write_file", mustJSON(builtins.WriteFileInput{Path: denyPath, Content: "DENY this write"}))
	fmt.Printf("  denied write isError=%v\n", res.IsError)

	// (c) With no ConfirmFunc, a mutating tool fails closed.
	reg.SetConfirmFunc(nil)
	res = call(ctx, reg, "write_file", mustJSON(builtins.WriteFileInput{Path: filepath.Join(dir, "src", "x.txt"), Content: "x"}))
	fmt.Printf("  no-confirm fail-closed isError=%v content=%q\n", res.IsError, firstLine(res.Content))

	// (d) A policy override can loosen or tighten a tool at runtime.
	reg.SetPolicyOverride("write_file", tools.PolicyAlwaysAllow)
	res = call(ctx, reg, "write_file", mustJSON(builtins.WriteFileInput{Path: filepath.Join(dir, "src", "override.txt"), Content: "allowed by override"}))
	fmt.Printf("  override allows write: isError=%v\n", res.IsError)

	fmt.Println("\n=== 4. catalog introspection ===")
	all := reg.List()
	fmt.Printf("  registered tools: %d\n", len(all))
	for _, d := range all {
		fmt.Printf("    %-18s group=%-12s source=%s\n", d.Name, d.Group, d.Source)
	}

	readOnly := tools.FilterToolsByProfile(all, []string{"read_file", "glob", "ripgrep", "list_directory"})
	fmt.Printf("  read-only profile selects %d tools\n", len(readOnly))
	for _, d := range readOnly {
		fmt.Printf("    - %s\n", d.Name)
	}
	fmt.Printf("  echo group=%s untrusted=%v\n", tools.ToolGroupOf(newEchoTool()), newEchoTool().IsUntrusted())
}

type denyTool struct{ *tools.BaseTool }

func (t *denyTool) Execute(context.Context, json.RawMessage) (tools.ToolResult, error) {
	return tools.ToolResult{Content: "should never run"}, nil
}

func call(ctx context.Context, reg *tools.ToolRegistry, name string, input json.RawMessage) tools.ToolResult {
	res, err := reg.Execute(ctx, name, input)
	if err != nil {
		fmt.Printf("  %s -> go error: %v\n", name, err)
		return res
	}
	out := res.Content
	if len(out) > 110 {
		out = out[:107] + "..."
	}
	out = strings.ReplaceAll(out, "\n", "\\n")
	fmt.Printf("  %s -> isError=%v %q\n", name, res.IsError, out)
	return res
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		log.Fatal(err)
	}
	return b
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
