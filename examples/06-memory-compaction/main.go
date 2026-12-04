// Command example06 demonstrates fl1nt/memory: the working-memory layer an
// agent loop uses to keep a conversation inside a model's context window.
//
// It shows:
//   - ContextWindow token accounting and fill checks as steps accumulate;
//   - compaction (sliding-window strategy) when the window fills;
//   - prompt assembly, including untrusted-content fencing of tool output;
//   - tool-output pruning of old observations;
//   - the ToolResultCache with git-style short hashes.
//
// Fully offline; no model is called.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/memory"
)

func main() {
	ctx := context.Background()

	// A deliberately small context window so a handful of steps fills it.
	meta := llm.ModelMetadata{ContextWindow: 1600, OutputLimit: 256, TokenizerType: "cl100k_base"}
	counter := llm.NewSimpleTokenCounter()
	tracker := llm.NewContextTokenTracker(counter)

	cfg := memory.ContextWindowConfig{
		SystemPrompt:            "You are a memory-management demo agent.",
		ModelMeta:               meta,
		Tracker:                 tracker,
		Thresholds:              memory.DefaultCompactionThresholds(),
		Strategy:                memory.NewSlidingWindowStrategy(1, 2), // keep first + last 2
		SafetyMarginPercent:     10,
		InjectionDefenseEnabled: true,
		Pruning: memory.ToolOutputPruning{
			KeepLastN:        1,
			ThresholdPercent: 30,
			PlaceholderText:  "[pruned old tool output]",
		},
	}
	cw := memory.NewContextWindow(cfg)
	cw.SetTask("Read several files and summarize them.")

	fmt.Printf("window=%d effectiveMax=%d outputLimit=%d available=%d\n\n",
		cw.ContextWindowSize(), cw.EffectiveMax(), cw.OutputLimit(), cw.AvailableTokens())

	// --- 1. Add steps and watch the fill percentage climb. ---
	for i := 1; i <= 8; i++ {
		input, _ := json.Marshal(map[string]string{"path": fmt.Sprintf("/tmp/file_%d.go", i)})
		observation := strings.Repeat(fmt.Sprintf("contents of file_%d. ", i), 40) // ~800 chars
		step := memory.Step{
			Thought:     fmt.Sprintf("I should read file %d.", i),
			Action:      llm.ToolCall{ID: fmt.Sprintf("call-%d", i), Name: "read_file", Input: input},
			Observation: observation,
			IsUntrusted: true, // filesystem output is external data
			TokensUsed:  counter.Count(observation),
		}
		cw.AddStep(step)

		fc := cw.CheckFill()
		fmt.Printf("after step %d: fill=%.1f%% status=%s used=%d/%d\n",
			i, fc.Percent, fc.Status, fc.Used, fc.Max)

		if fc.Status == "compact" || fc.Status == "warning" || fc.Status == "emergency" || fc.Status == "reject" {
			res := cw.Compact(ctx)
			if res != nil {
				fmt.Printf("  -> compacted: %.1f%% -> %.1f%%\n", res.BeforePercent, res.AfterPercent)
			}
		}
	}

	// --- 2. Build the prompt the model would see. ---
	msgs := cw.BuildPrompt()
	fmt.Printf("\nprompt messages: %d\n", len(msgs))
	for _, m := range msgs {
		preview := m.Content
		if len(preview) > 64 {
			preview = preview[:61] + "..."
		}
		fenced := ""
		if m.Untrusted {
			fenced = " [untrusted]"
		}
		fmt.Printf("  %-9s%s %q\n", m.Role, fenced, preview)
	}

	// Confirm the untrusted tool output was fenced with the boundary tag.
	fencedCount := 0
	for _, m := range msgs {
		if strings.Contains(m.Content, "<"+untrustedTag()) {
			fencedCount++
		}
	}
	fmt.Printf("messages carrying an untrusted-content fence: %d\n", fencedCount)

	// --- 3. Tool-result cache with git-style short hashes. ---
	fmt.Println("\n=== tool-result cache ===")
	cache := memory.NewToolResultCache(0)
	h1 := cache.Store("read_file", "package main\nfunc main(){}\n", memory.ToolCacheMeta{FilePath: "/tmp/file_1.go"})
	h2 := cache.Store("read_file", "package main\nfunc main(){}\n", memory.ToolCacheMeta{FilePath: "/tmp/file_1.go"})
	h3 := cache.Store("ripgrep", "match: foo.go:12", memory.ToolCacheMeta{})
	fmt.Printf("len=%d identical content shares a hash: %v (h1=%s h2=%s)\n", cache.Len(), h1 == h2, h1, h2)
	entry, ok := cache.Get(h1)
	fmt.Printf("get(%s): ok=%v tool=%s contentLen=%d\n", h1, ok, entry.ToolName, len(entry.Content))
	valid, reason := cache.CheckCoherence(h3)
	fmt.Printf("coherence(%s): valid=%v reason=%q\n", h3, valid, reason)
}

func untrustedTag() string { return "untrusted-content" }
