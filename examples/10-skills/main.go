// Command example10 demonstrates fl1nt/skills: discovery and parsing of Agent
// Skills (SKILL.md files following the open agentskills.io layout) and safe
// serving of skill-bundled resources.
//
// It shows:
//   - SkillManager.Scan/List/Get/SkillPath over a skills directory;
//   - YAML frontmatter metadata (name, description, license, allowed-tools);
//   - ReadSkillResourceTool reading a resource inside a skill directory;
//   - SafeResolvePath rejecting a path-traversal attempt.
//
// Fully offline: it writes throwaway skills into a temp directory.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/v0lka/fl1nt/skills"
	"github.com/v0lka/fl1nt/tools"
)

func main() {
	root, err := os.MkdirTemp("", "fl1nt-skills-*")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(root)

	// --- Create two skills on disk. ---
	writeSkill(filepath.Join(root, "code-review"), `---
name: code-review
description: Review Go code for bugs, clarity and style.
license: MIT
allowed-tools: read_file ripgrep
metadata:
  version: "1.0"
---
# Code Review

Read the diff, then list concrete defects with file:line references.
Use references/checklist.md as the rubric.
`, map[string]string{
		"references/checklist.md": "# Review checklist\n- error wrapping uses %w\n- exported symbols documented\n- tests cover failure paths\n",
	})

	writeSkill(filepath.Join(root, "release-notes"), `---
name: release-notes
description: Turn a commit range into user-facing release notes.
---
# Release Notes

Group changes into Added / Changed / Fixed / Removed.
`, nil)

	// --- Discover. ---
	mgr := skills.NewSkillManager([]string{root}, nil)
	if err := mgr.Scan(); err != nil {
		log.Fatalf("scan: %v", err)
	}

	fmt.Println("=== 1. discovered skills ===")
	for _, d := range mgr.List() {
		fmt.Printf("  %-14s %s\n", d.Name, d.Description)
	}

	// --- Load one skill fully. ---
	fmt.Println("\n=== 2. parsed skill ===")
	sk, ok := mgr.Get("code-review")
	if !ok {
		log.Fatal("code-review not found")
	}
	fmt.Printf("  name=%s license=%s allowed-tools=%v\n", sk.Metadata.Name, sk.Metadata.License, sk.Metadata.AllowedToolList())
	fmt.Printf("  metadata.version=%q\n", sk.Metadata.Extra["version"])
	fmt.Printf("  dir=%s\n", sk.DirPath)
	fmt.Printf("  body starts: %q\n", firstLine(sk.Body))

	// --- Serve a bundled resource through the tool. ---
	fmt.Println("\n=== 3. read_skill_resource tool ===")
	resolver := func(ctx context.Context, name string) (string, bool) { return mgr.SkillPath(name) }
	rt := skills.NewReadSkillResourceTool(resolver)
	good, _ := json.Marshal(map[string]string{"skill": "code-review", "path": "references/checklist.md"})
	res := execute(context.Background(), rt, good)
	fmt.Printf("  resource read: isError=%v\n%s\n", res.IsError, indent(truncate(res.Content, 200), "    "))

	// --- Path traversal is rejected. ---
	traversal, _ := json.Marshal(map[string]string{"skill": "code-review", "path": "../../../etc/passwd"})
	res = execute(context.Background(), rt, traversal)
	fmt.Printf("  traversal attempt: isError=%v content=%q\n", res.IsError, firstLine(res.Content))

	// --- SafeResolvePath used directly. ---
	fmt.Println("\n=== 4. SafeResolvePath ===")
	base, _ := mgr.SkillPath("code-review")
	if p, err := skills.SafeResolvePath(context.Background(), base, "references/checklist.md"); err == nil {
		fmt.Printf("  ok: %s\n", p)
	} else {
		fmt.Printf("  unexpected error: %v\n", err)
	}
	if _, err := skills.SafeResolvePath(context.Background(), base, "../release-notes/SKILL.md"); err != nil {
		fmt.Printf("  escaped path rejected: %v\n", err)
	} else {
		fmt.Println("  ERROR: escape was not rejected")
	}
}

func execute(ctx context.Context, t tools.Tool, input json.RawMessage) tools.ToolResult {
	res, err := t.Execute(ctx, input)
	if err != nil {
		fmt.Printf("  tool go error: %v\n", err)
	}
	return res
}

func writeSkill(dir, skillMD string, files map[string]string) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(skillMD), 0o644); err != nil {
		log.Fatal(err)
	}
	for rel, content := range files {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			log.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			log.Fatal(err)
		}
	}
}

func firstLine(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			return s[:i]
		}
	}
	return s
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

func indent(s, pad string) string {
	out := pad
	for _, r := range s {
		out += string(r)
		if r == '\n' {
			out += pad
		}
	}
	return out
}
