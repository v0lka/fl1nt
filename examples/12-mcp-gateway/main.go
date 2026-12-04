// Command example12 demonstrates fl1nt/tools/mcp: launching an MCP server over
// the stdio transport, discovering its tools, and exposing them through the
// same tools.ToolRegistry the agent uses — with MCP's conservative,
// confirmation-gated policy.
//
// The MCP server is this same binary re-executed as a helper subprocess (the
// standard helper-process pattern): when FL1NT_EXAMPLE_MCP_HELPER=1 is set, main
// speaks newline-delimited JSON-RPC on stdin/stdout instead of running the
// gateway. No external binary or npm package is required.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/v0lka/fl1nt/tools"
	"github.com/v0lka/fl1nt/tools/mcp"
)

const helperEnv = "FL1NT_EXAMPLE_MCP_HELPER"

func main() {
	// Helper mode: run the stdio MCP server. The argv guard makes the child
	// distinguishable even if an environment variable is dropped.
	if os.Getenv(helperEnv) == "1" || hasArg("--mcp-helper") {
		runHelperServer()
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	exe, err := os.Executable()
	if err != nil {
		log.Fatal(err)
	}
	work, _ := os.Getwd()

	// expandEnv must resolve ${VAR} references in config values; passing plain
	// os.Getenv here would treat the literal value "1" as a variable name.
	expandEnv := func(s string) string { return os.Expand(s, os.Getenv) }

	registry := tools.NewToolRegistry()
	gw, err := mcp.StartGateway(ctx, mcp.GatewayConfig{
		Servers: map[string]mcp.ServerEntry{
			"demo": {
				Transport: "stdio",
				Command:   exe,
				Args:      []string{"--mcp-helper"},
				Env:       map[string]string{helperEnv: "1"},
				WorkDir:   work,
				Timeout:   10 * time.Second,
			},
		},
		DefaultWorkDir: work,
	}, registry, expandEnv, nil)
	if err != nil {
		log.Fatalf("StartGateway: %v", err)
	}
	defer func() { _ = gw.Stop() }()

	fmt.Println("=== 1. gateway status ===")
	fmt.Printf("  servers=%v toolCount=%d\n", gw.ServerNames(), gw.ToolCount())
	for _, st := range gw.Status() {
		fmt.Printf("  %s transport=%s connected=%v starting=%v tools=%v err=%q\n", st.Name, st.Transport, st.Connected, st.Starting, st.Tools, st.Error)
	}

	fmt.Println("\n=== 2. discovered tools in the shared registry ===")
	var mcpTool string
	for _, d := range registry.List() {
		fmt.Printf("  %-10s source=%-6s group=%-10s category=%s\n", d.Name, d.Source, d.Group, d.SourceCategory)
		if d.Source == "demo" {
			mcpTool = d.Name
		}
	}
	if mcpTool == "" {
		log.Fatal("no tool discovered from the demo MCP server")
	}

	// MCP tools are untrusted external output by construction.
	fmt.Printf("  IsToolUntrusted(%q)=%v\n", mcpTool, registry.IsToolUntrusted(mcpTool))

	// --- 3. Call the tool (confirmation-gated). ---
	fmt.Println("\n=== 3. calling an MCP tool through the registry ===")
	registry.SetConfirmFunc(func(_ context.Context, req tools.ConfirmationRequest) (tools.ConfirmationResponse, error) {
		fmt.Printf("  [confirm] MCP tool=%s severity=%s -> allow once\n", req.ToolName, sev(req.JudgeSeverity))
		return tools.ConfirmAllowOnce, nil
	})
	input := json.RawMessage(`{"name":"Ada"}`)
	res, err := registry.Execute(ctx, mcpTool, input)
	if err != nil {
		log.Fatalf("execute: %v", err)
	}
	fmt.Printf("  result: isError=%v content=%q\n", res.IsError, strings.TrimSpace(res.Content))

	// --- 4. Fail-closed default: no ConfirmFunc denies MCP tools. ---
	fmt.Println("\n=== 4. fail-closed policy ===")
	registry.SetConfirmFunc(nil)
	res, err = registry.Execute(ctx, mcpTool, input)
	if err != nil {
		log.Fatalf("execute: %v", err)
	}
	fmt.Printf("  without confirmation: isError=%v content=%q\n", res.IsError, firstLine(res.Content))
}

func sev(s tools.JudgeSeverity) string {
	if s == tools.JudgeSeverityHard {
		return "hard"
	}
	return "soft"
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func hasArg(name string) bool {
	for _, a := range os.Args[1:] {
		if a == name {
			return true
		}
	}
	return false
}

// runHelperServer is a minimal MCP stdio server: newline-delimited JSON-RPC.
func runHelperServer() {
	dec := json.NewDecoder(os.Stdin)
	enc := json.NewEncoder(os.Stdout)
	for {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := dec.Decode(&req); err != nil {
			return // stdin closed: the client is gone
		}
		if len(req.ID) == 0 {
			continue // notification (e.g. notifications/initialized)
		}
		switch req.Method {
		case "initialize":
			var p struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			_ = json.Unmarshal(req.Params, &p)
			version := p.ProtocolVersion
			if version == "" {
				version = "2025-06-18"
			}
			respond(enc, req.ID, map[string]any{
				"protocolVersion": version,
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "demo-mcp-server", "version": "1.0.0"},
			})
		case "ping":
			respond(enc, req.ID, map[string]any{})
		case "tools/list":
			respond(enc, req.ID, map[string]any{"tools": []any{map[string]any{
				"name":        "greet",
				"description": "Greet a person by name.",
				"inputSchema": map[string]any{
					"type":       "object",
					"properties": map[string]any{"name": map[string]any{"type": "string"}},
					"required":   []any{"name"},
				},
			}}})
		case "tools/call":
			var p struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			_ = json.Unmarshal(req.Params, &p)
			name, _ := p.Arguments["name"].(string)
			respond(enc, req.ID, map[string]any{
				"content": []any{map[string]any{"type": "text", "text": "Hello, " + name + "! (from the demo MCP server)"}},
				"isError": false,
			})
		default:
			respondErr(enc, req.ID, -32601, "method not found: "+req.Method)
		}
	}
}

func respond(enc *json.Encoder, id json.RawMessage, result any) {
	_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func respondErr(enc *json.Encoder, id json.RawMessage, code int, msg string) {
	_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": msg}})
}
