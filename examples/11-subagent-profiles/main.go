// Command example11 demonstrates fl1nt/agents: discovery and parsing of
// Subagent Profiles — AGENT.md files that declare specialized subagent
// personas and tool budgets.
//
// It shows:
//   - AgentManager.Scan/List/Get over an agents directory;
//   - YAML frontmatter metadata (tools preset, step cap, model, visibility,
//     color, required skills);
//   - the profile body as the subagent's core directive;
//   - tool-group token normalization helpers.
//
// Fully offline: it writes throwaway profiles into a temp directory.
package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/v0lka/fl1nt/agents"
)

func main() {
	root, err := os.MkdirTemp("", "fl1nt-agents-*")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(root)

	writeAgent(root, "researcher", `---
name: researcher
description: Investigate a topic and produce a sourced research artifact.
tools: read-only
max-steps: 12
model: openai/gpt-4o-mini
allow-redelegate: false
color: "#3366ff"
skills: code-review, git-conventions
---
You are a research subagent. Orient on the brief, form hypotheses, run bounded
experiments, and synthesize findings into the artifact tree. Never modify code.
`)

	writeAgent(root, "reviewer", `---
name: reviewer
description: Review a diff for defects and record findings.
tools: local-read, execute
max-steps: 8
hidden: true
---
You are a code reviewer. Read the diff, run the tests, and report concrete
defects with file:line references.
`)

	mgr := agents.NewAgentManager([]string{root}, nil)
	if err := mgr.Scan(); err != nil {
		log.Fatalf("scan: %v", err)
	}
	// Silence the info log the manager emits on scan in this demo.
	_ = mgr

	fmt.Println("=== 1. discovered subagent profiles ===")
	for _, d := range mgr.List() {
		fmt.Printf("  %-12s hidden=%-5v model=%-18q %s\n", d.Name, d.Hidden, d.Model, d.Description)
	}

	fmt.Println("\n=== 2. loaded profile ===")
	a, ok := mgr.Get("researcher")
	if !ok {
		log.Fatal("researcher not found")
	}
	fmt.Printf("  name=%s\n", a.Metadata.Name)
	fmt.Printf("  tools preset=%q max-steps=%d model=%q color=%q redelegate=%v\n",
		a.Metadata.Tools, a.Metadata.MaxSteps, a.Metadata.Model, a.Metadata.Color, a.Metadata.AllowRedelegate)
	fmt.Printf("  tools preference resolved: %v\n", a.ToolPreference())
	fmt.Printf("  hidden=%v\n", a.Metadata.Hidden)

	if req, err := a.RequiredSkills(); err == nil {
		fmt.Printf("  required skills=%v\n", req)
	} else {
		fmt.Printf("  skills parse error: %v\n", err)
	}
	fmt.Printf("  directive body: %q\n", firstLine(a.Body))

	fmt.Println("\n=== 3. directly parsed profile ===")
	parsed, err := agents.ParseAgent(filepath.Join(root, "reviewer", "AGENT.md"), filepath.Join(root, "reviewer"))
	if err != nil {
		log.Fatalf("parse: %v", err)
	}
	fmt.Printf("  reviewer tools=%q hidden=%v\n", parsed.Metadata.Tools, parsed.Metadata.Hidden)
	if pref, err := parsed.ToolPreferenceWithError(); err != nil {
		fmt.Printf("  tool preference error: %v\n", err)
	} else {
		fmt.Printf("  tool preference=%v\n", pref)
	}

	fmt.Println("\n=== 4. tool-group tokens ===")
	for _, tok := range []string{"local-read", "local_read", "execute", "remote-mcp", "bogus"} {
		norm, ok := agents.NormalizeToolGroupToken(tok)
		fmt.Printf("  NormalizeToolGroupToken(%-11q) = %-12q ok=%v\n", tok, norm, ok)
	}
	fmt.Printf("  all tokens: %v\n", strings.Join(agents.ToolGroupTokens(), ", "))
}

func writeAgent(root, name, content string) {
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "AGENT.md"), []byte(content), 0o644); err != nil {
		log.Fatal(err)
	}
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
