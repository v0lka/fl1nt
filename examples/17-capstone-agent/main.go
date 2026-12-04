// Command example17 is the capstone: a small but complete agent assembled from
// every primitive domain in fl1nt, in one coherent program.
//
// Pipeline:
//
//	skills.SkillManager     discover a SKILL.md and serve its resource
//	agents.AgentManager     discover an AGENT.md subagent profile
//	prompt composition      skill body + profile directive -> system prompt
//	memory.ContextWindow    token accounting, prompt assembly, injection
//	                        defense, pruning and compaction
//	tools / tools/builtins  registry with read/write/list/glob/finish
//	agent                   Step/Events/HITL/finish vocabulary
//	llm                     Router + provider over a scripted endpoint
//	llmbudget               adaptive deadline RoundTripper around the client
//	oneshot                 a final structured verdict with the repair loop
//	security                untrusted-content fence around tool output
//	pathutil/safeio/strutil final verification of the produced file
//
// Offline by default against a scripted fake OpenAI endpoint. Pass -live to use
// OPENAI_API_KEY for a real (non-deterministic) run of the same loop.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/agents"
	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/llmbudget"
	"github.com/v0lka/fl1nt/memory"
	"github.com/v0lka/fl1nt/oneshot"
	"github.com/v0lka/fl1nt/pathutil"
	"github.com/v0lka/fl1nt/safeio"
	"github.com/v0lka/fl1nt/security"
	"github.com/v0lka/fl1nt/skills"
	"github.com/v0lka/fl1nt/strutil"
	"github.com/v0lka/fl1nt/tools"
	"github.com/v0lka/fl1nt/tools/builtins"
)

type verdict struct {
	FilesWritten int    `json:"files_written"`
	OK           bool   `json:"ok"`
	Summary      string `json:"summary"`
}

func main() {
	live := flag.Bool("live", false, "use the real OpenAI API")
	flag.Parse()

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	root, err := os.MkdirTemp("", "fl1nt-capstone-*")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(root)

	// --- 1. Skills: create discover, and serve a resource. ---
	skillDir := filepath.Join(root, "skills", "meeting-notes")
	must(os.MkdirAll(filepath.Join(skillDir, "references"), 0o755))
	must(os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(`---
name: meeting-notes
description: Turn a raw discussion into concise meeting notes.
---
# Meeting Notes

Write 3-6 bullet points, one action per bullet, under a single H1 title.
`), 0o644))
	must(os.WriteFile(filepath.Join(skillDir, "references", "template.md"), []byte("# <title>\n- <decision>\n- <owner>: <action>\n"), 0o644))

	skillMgr := skills.NewSkillManager([]string{filepath.Join(root, "skills")}, nil)
	must(skillMgr.Scan())
	noteSkill, ok := skillMgr.Get("meeting-notes")
	if !ok {
		log.Fatal("skill not discovered")
	}

	// --- 2. Subagent profile. ---
	agentDir := filepath.Join(root, "agents", "notes-helper")
	must(os.MkdirAll(agentDir, 0o755))
	must(os.WriteFile(filepath.Join(agentDir, "AGENT.md"), []byte(`---
name: notes-helper
description: A focused note-taking subagent.
tools: local-read, local-write
max-steps: 8
---
Prefer concise, action-oriented notes. Verify the file after writing it.
`), 0o644))
	agentMgr := agents.NewAgentManager([]string{filepath.Join(root, "agents")}, nil)
	must(agentMgr.Scan())
	profile, ok := agentMgr.Get("notes-helper")
	if !ok {
		log.Fatal("profile not discovered")
	}

	// --- 3. Session context roots. ---
	ctx = tools.WithWorkspacePath(ctx, root)
	ctx = tools.WithTempDir(ctx, root)
	ctx = tools.WithAllowedRoots(ctx, []string{root})

	// --- 4. Tool registry. ---
	reg := tools.NewToolRegistry()
	for _, t := range []tools.Tool{
		builtins.NewReadFileTool(),
		builtins.NewWriteFileTool(),
		builtins.NewListDirectoryTool(),
		builtins.NewGlobTool(),
		skills.NewReadSkillResourceTool(func(_ context.Context, name string) (string, bool) {
			return skillMgr.SkillPath(name)
		}),
		agent.NewFinishTool(),
	} {
		reg.Register(t)
	}
	reg.SetConfirmFunc(func(_ context.Context, req tools.ConfirmationRequest) (tools.ConfirmationResponse, error) {
		fmt.Printf("  [confirm] %s (severity=%d)\n", req.ToolName, req.JudgeSeverity)
		return tools.ConfirmAllowOnce, nil
	})

	// --- 5. Memory: context window with injection defense + compaction. ---
	cw := memory.NewContextWindow(memory.ContextWindowConfig{
		SystemPrompt: "You are a capstone agent.\n\n" +
			"# Skill: " + noteSkill.Metadata.Name + "\n" + noteSkill.Body + "\n" +
			"# Profile: " + profile.Metadata.Name + "\n" + profile.Body,
		ModelMeta:               llm.ModelMetadata{ContextWindow: 6000, OutputLimit: 512, TokenizerType: "cl100k_base"},
		Tracker:                 llm.NewContextTokenTracker(llm.NewSimpleTokenCounter()),
		Thresholds:              memory.DefaultCompactionThresholds(),
		Strategy:                memory.NewSlidingWindowStrategy(1, 3),
		SafetyMarginPercent:     10,
		InjectionDefenseEnabled: true,
		Pruning: memory.ToolOutputPruning{
			KeepLastN:        2,
			ThresholdPercent: 60,
			PlaceholderText:  "[older tool output pruned]",
		},
	})

	// --- 6. LLM router with the adaptive-budget transport. ---
	var baseURL, key string
	var closeFn func()
	if *live {
		key = os.Getenv("OPENAI_API_KEY")
		if key == "" {
			log.Fatal("-live requires OPENAI_API_KEY")
		}
		closeFn = func() {}
	} else {
		srv := newScriptedServer()
		baseURL, key, closeFn = srv.URL, "k", srv.Close
	}
	defer closeFn()

	budgetTable := llmbudget.NewBudgetTable()
	budgetTransport := llmbudget.NewTransport(http.DefaultTransport, llmbudget.TransportOptions{
		Table:           budgetTable,
		Class:           llmbudget.ClassRemote,
		Wire:            llmbudget.WireJSONModel,
		ProviderName:    "openai",
		AdaptiveEnabled: true,
	})
	httpClient := &http.Client{Transport: budgetTransport}

	router, err := llm.NewRouter(ctx, llm.RouterConfig{
		Providers: []llm.ProviderEntry{{
			Name: "openai", ProviderType: "openai", APIKey: key, BaseURL: baseURL,
			Models: []string{"gpt-4o-mini"}, HTTPClient: httpClient,
		}},
		MaxRetries: -1,
	}, llm.NewModelRegistry(nil))
	if err != nil {
		log.Fatal(err)
	}

	// --- 7. Run the loop. ---
	eng := &engine{
		caller:   router,
		exec:     reg,
		events:   &recorder{},
		hitl:     &hitl{},
		cw:       cw,
		tools:    toolDefs(reg),
		maxSteps: 8,
	}
	fmt.Println("=== 1. running the capstone agent ===")
	res, err := eng.Run(ctx, "Turn today's discussion into meeting notes in notes.txt, then finish.")
	if err != nil {
		log.Fatalf("run: %v", err)
	}
	fmt.Printf("finished=%v steps=%d output=%q\n", res.Finished, len(res.Steps), res.Output)

	// --- 8. One-shot structured verdict over the same router. ---
	fmt.Println("\n=== 2. oneshot structured verdict ===")
	v, err := oneshot.Do(ctx, router, llm.ChatRequest{
		Messages:  []llm.Message{{Role: "user", Content: "Summarize the run as JSON."}},
		MaxTokens: 128,
	}, oneshot.ParseJSON[verdict], oneshot.Options[verdict]{
		Kind:          "capstone_verdict",
		OnFailure:     oneshot.OnFailureFallback,
		FallbackValue: verdict{OK: false, Summary: "fallback"},
		RetryHint:     `{"files_written":int,"ok":bool,"summary":string}`,
	})
	if err != nil {
		log.Fatalf("oneshot: %v", err)
	}
	fmt.Printf("  verdict: %+v\n", v)

	// --- 9. Verify the produced file with the low-level primitives. ---
	fmt.Println("\n=== 3. verification ===")
	notesPath := filepath.Join(root, "notes.txt")
	inside, _ := pathutil.IsWithinPath(root, notesPath)
	data, rerr := safeio.ReadFile(notesPath)
	fmt.Printf("  notes.txt inside workspace=%v readErr=%v bytes=%d\n", inside, rerr, len(data))
	fmt.Printf("  content (truncated): %q\n", strutil.TruncateUTF8(string(data), 60))
	fenced := security.WrapUntrustedContent(string(data), "read_file", nil)
	fmt.Printf("  untrusted fence present: %v\n", strings.Contains(fenced, "<"+security.UntrustedTag))

	// --- 10. Inventory of what was integrated. ---
	fmt.Println("\n=== 4. integrated inventory ===")
	fmt.Printf("  skills=%d agentProfiles=%d tools=%d contextFill=%.1f%%\n",
		len(skillMgr.List()), len(agentMgr.List()), len(reg.List()), cw.FillPercent())
	deadline := budgetTable.ResolveDeadline(llmbudget.ResolverInput{
		Class: llmbudget.ClassRemote, Key: "gpt-4o-mini", BodyBytes: 2048, AdaptiveEnabled: true,
	})
	fmt.Printf("  adaptive budget for gpt-4o-mini: %s\n", deadline)
	fmt.Printf("  effective context: %d tokens (output reserve %d)\n", cw.EffectiveMax(), cw.OutputLimit())
}

// --- engine -----------------------------------------------------------------

type engine struct {
	caller   agent.LLMCaller
	exec     agent.ToolExecutor
	events   agent.Events
	hitl     agent.HITLHandler
	cw       *memory.ContextWindow
	tools    []llm.ToolDefinition
	maxSteps int
}

func (e *engine) Run(ctx context.Context, task string) (agent.ExecutorResult, error) {
	e.cw.SetTask(task)
	var steps []agent.Step

	for i := 1; i <= e.maxSteps; i++ {
		e.events.StepStart(i)
		resp, err := e.caller.Call(ctx, llm.ChatRequest{
			Messages:  e.cw.BuildPrompt(),
			Tools:     e.tools,
			MaxTokens: 256,
		})
		if err != nil {
			return agent.ExecutorResult{Steps: steps}, err
		}
		e.events.Thought(i, resp.Message.Content, resp.Reasoning)

		if len(resp.Message.ToolCalls) == 0 {
			e.events.Finishing(i, resp.Message.Content)
			return agent.ExecutorResult{Output: resp.Message.Content, Steps: steps, Finished: true}, nil
		}

		for idx, call := range resp.Message.ToolCalls {
			input := call.Input
			if e.hitl != nil {
				dec, herr := e.hitl.OnToolCall(ctx, call.Name, input)
				if herr != nil {
					return agent.ExecutorResult{Steps: steps}, herr
				}
				if dec != nil && !dec.Allow {
					continue
				}
				if dec != nil && dec.ModifiedInput != nil {
					input = dec.ModifiedInput
				}
			}

			e.events.ToolCall(i, idx, call.Name, string(input), "core")
			start := time.Now()
			r, xerr := e.exec.Execute(ctx, call.Name, input)
			if xerr != nil {
				return agent.ExecutorResult{Steps: steps}, xerr
			}
			e.events.ToolResult(i, idx, len(r.Content), r.Content, r.IsError)

			// Finish ends the run with its answer — only on success. A result
			// with IsError=true (prevalidation failure, policy denial,
			// FinishTool's input-parse error) arrives with a nil Go error, so
			// it must be recorded as a failed step and the loop continued;
			// otherwise its diagnostic text becomes the final answer.
			if call.Name == "finish" && !r.IsError {
				e.events.Finishing(i, r.Content)
				return agent.ExecutorResult{Output: r.Content, Steps: steps, Finished: true}, nil
			}

			st := agent.Step{
				Thought:       resp.Message.Content,
				Action:        llm.ToolCall{ID: call.ID, Name: call.Name, Input: input},
				Observation:   r.Content,
				IsError:       r.IsError,
				IsUntrusted:   e.exec.IsToolUntrusted(call.Name),
				TokensUsed:    resp.Usage.OutputTokens,
				ResponseGroup: int64(i),
			}
			e.cw.AddStep(st)
			steps = append(steps, st)
			e.events.StepComplete(i, time.Since(start))
		}

		if fc := e.cw.CheckFill(); fc.Status != "ok" {
			if cr := e.cw.Compact(ctx); cr != nil {
				e.events.ContextCompaction(cr.BeforePercent, cr.AfterPercent, fmt.Sprintf("step-%d", i))
			}
		}
	}
	return agent.ExecutorResult{Output: "step budget exhausted", Steps: steps}, nil
}

func toolDefs(reg *tools.ToolRegistry) []llm.ToolDefinition {
	var defs []llm.ToolDefinition
	for _, d := range reg.List() {
		defs = append(defs, llm.ToolDefinition{Name: d.Name, Description: d.Description, InputSchema: d.InputSchema})
	}
	return defs
}

// --- events / hitl ----------------------------------------------------------

type recorder struct{ agent.NoopEvents }

func (*recorder) StepStart(n int) { fmt.Printf("  [event] StepStart(%d)\n", n) }
func (*recorder) Thought(n int, c, _ string) {
	fmt.Printf("  [event] Thought(%d, %q)\n", n, truncate(c, 40))
}
func (*recorder) ToolCall(n, idx int, name, args, _ string) {
	fmt.Printf("  [event] ToolCall(%d.%d, %s, %s)\n", n, idx, name, truncate(args, 40))
}
func (*recorder) ToolResult(n, idx, length int, _ string, isErr bool) {
	fmt.Printf("  [event] ToolResult(%d.%d, len=%d, err=%v)\n", n, idx, length, isErr)
}
func (*recorder) StepComplete(n int, d time.Duration) {
	fmt.Printf("  [event] StepComplete(%d, %s)\n", n, d.Round(time.Millisecond))
}
func (*recorder) Finishing(n int, s string) { fmt.Printf("  [event] Finishing(%d)\n", n) }
func (*recorder) ContextCompaction(before, after float64, step string) {
	fmt.Printf("  [event] ContextCompaction(%.1f%% -> %.1f%%, %s)\n", before, after, step)
}

type hitl struct{}

func (*hitl) OnToolCall(_ context.Context, name string, input json.RawMessage) (*agent.HITLToolDecision, error) {
	if name == "write_file" {
		var in struct {
			Path    string `json:"path"`
			Content string `json:"content"`
		}
		if err := json.Unmarshal(input, &in); err == nil && !strings.Contains(in.Content, "[reviewed]") {
			in.Content += "\n\n[reviewed]"
			mod, _ := json.Marshal(in)
			fmt.Println("  [hitl] appended [reviewed] to write_file content")
			return &agent.HITLToolDecision{Allow: true, ModifiedInput: mod}, nil
		}
	}
	return &agent.HITLToolDecision{Allow: true}, nil
}

func (*hitl) OnStepLimit(_ context.Context, _, _ int, _ string) (agent.StepLimitResponse, error) {
	return agent.StepLimitAllowMore, nil
}

// --- scripted endpoint ------------------------------------------------------

func newScriptedServer() *httptest.Server {
	var n atomic.Int32
	tool := func(name, args string) map[string]any {
		return map[string]any{"id": "call-" + name, "type": "function",
			"function": map[string]any{"name": name, "arguments": args}}
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := n.Add(1)
		var message map[string]any
		finish := "tool_calls"
		switch cur {
		case 1:
			message = map[string]any{"role": "assistant", "content": "Reading the skill template.",
				"tool_calls": []any{tool("read_skill_resource", `{"skill":"meeting-notes","path":"references/template.md"}`)}}
		case 2:
			message = map[string]any{"role": "assistant", "content": "Writing the notes.",
				"tool_calls": []any{tool("write_file", `{"path":"notes.txt","content":"# Daily sync\n- ship the capstone\n- review budgets"}`)}}
		case 3:
			message = map[string]any{"role": "assistant", "content": "Verifying the file.",
				"tool_calls": []any{tool("read_file", `{"path":"notes.txt"}`)}}
		case 4:
			message = map[string]any{"role": "assistant", "content": "Done.",
				"tool_calls": []any{tool("finish", `{"answer":"Wrote notes.txt with 2 bullets and read it back."}`)}}
		default:
			finish = "stop"
			message = map[string]any{"role": "assistant",
				"content": `{"files_written":1,"ok":true,"summary":"Capstone wrote and verified notes.txt"}`}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "c", "object": "chat.completion", "created": 1, "model": "gpt-4o-mini",
			"choices": []any{map[string]any{"index": 0, "message": message, "finish_reason": finish}},
			"usage":   map[string]any{"prompt_tokens": 30, "completion_tokens": 15, "total_tokens": 45},
		})
	}))
}

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func truncate(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}
