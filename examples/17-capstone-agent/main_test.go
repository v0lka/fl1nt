package main

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/memory"
	"github.com/v0lka/fl1nt/tools"
)

// The registry reports a rejected call as a ToolResult with IsError=true and a
// nil Go error — prevalidation failure, policy denial, or FinishTool's own
// input-parse error. The capstone engine must treat such a `finish` as a failed
// tool call, not as completion: otherwise the diagnostic string becomes the
// run's final answer.

// scriptedCaller always answers with a single `finish` tool call, so the run
// only ends when the engine decides the finish result is successful.
type scriptedCaller struct{ calls int }

func (c *scriptedCaller) Call(_ context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
	c.calls++
	return &llm.ChatResponse{
		Message: llm.Message{
			Role: "assistant",
			ToolCalls: []llm.ToolCall{{
				ID:    fmt.Sprintf("call-%d", c.calls),
				Name:  "finish",
				Input: json.RawMessage(`{"answer":"the answer"}`),
			}},
		},
	}, nil
}

// finishExec replays scripted finish results; past the end it repeats the last
// one so a test can model "every finish is rejected".
type finishExec struct {
	results []tools.ToolResult
	calls   int
}

func (s *finishExec) Execute(_ context.Context, name string, _ json.RawMessage) (tools.ToolResult, error) {
	if name != "finish" {
		return tools.ToolResult{Content: "unexpected tool: " + name, IsError: true}, nil
	}
	i := s.calls
	s.calls++
	if i >= len(s.results) {
		i = len(s.results) - 1
	}
	return s.results[i], nil
}

func (s *finishExec) GetToolSource(string) string { return "core" }
func (s *finishExec) IsToolUntrusted(string) bool { return false }
func (s *finishExec) CacheStrategy(context.Context, string, json.RawMessage) tools.CacheMode {
	return tools.CacheModeDefault
}

// newTestEngine wires the same context window the example's main() builds,
// minus the filesystem-backed skills/profiles.
func newTestEngine(caller agent.LLMCaller, exec agent.ToolExecutor, maxSteps int) *engine {
	return &engine{
		caller: caller,
		exec:   exec,
		events: &agent.NoopEvents{},
		hitl:   agent.NoopHITLHandler{},
		cw: memory.NewContextWindow(memory.ContextWindowConfig{
			SystemPrompt:            "You are a capstone agent.",
			ModelMeta:               llm.ModelMetadata{ContextWindow: 6000, OutputLimit: 512, TokenizerType: "cl100k_base"},
			Tracker:                 llm.NewContextTokenTracker(llm.NewSimpleTokenCounter()),
			Thresholds:              memory.DefaultCompactionThresholds(),
			Strategy:                memory.NewSlidingWindowStrategy(1, 3),
			SafetyMarginPercent:     10,
			InjectionDefenseEnabled: true,
		}),
		maxSteps: maxSteps,
	}
}

func TestRunRejectedFinishContinues(t *testing.T) {
	caller := &scriptedCaller{}
	exec := &finishExec{results: []tools.ToolResult{
		{Content: `failed to parse finish input: missing "answer"`, IsError: true},
		{Content: "the answer"},
	}}
	e := newTestEngine(caller, exec, 5)

	res, err := e.Run(context.Background(), "what is 1+1?")
	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	if exec.calls != 2 {
		t.Fatalf("finish executed %d time(s), want 2: a rejected finish must not end the run", exec.calls)
	}
	if caller.calls != 2 {
		t.Fatalf("caller invoked %d time(s), want 2", caller.calls)
	}
	if !res.Finished {
		t.Fatal("Run() Finished = false, want true once finish succeeds")
	}
	if res.Output != "the answer" {
		t.Fatalf("Run() Output = %q, want %q", res.Output, "the answer")
	}
	if len(res.Steps) != 1 {
		t.Fatalf("len(Steps) = %d, want 1 (the rejected finish is recorded like any failed tool call)", len(res.Steps))
	}
	if st := res.Steps[0]; st.Action.Name != "finish" || !st.IsError {
		t.Fatalf("Steps[0] = {Name:%q IsError:%v}, want {Name:%q IsError:true}",
			st.Action.Name, st.IsError, "finish")
	}
}

func TestRunRejectedFinishNeverFinishes(t *testing.T) {
	exec := &finishExec{results: []tools.ToolResult{
		{Content: "denied by policy", IsError: true},
	}}
	e := newTestEngine(&scriptedCaller{}, exec, 2)

	res, err := e.Run(context.Background(), "what is 1+1?")
	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	if res.Finished {
		t.Fatalf("Run() Finished = true with Output %q, want false: every finish was rejected", res.Output)
	}
	if res.Output != "step budget exhausted" {
		t.Fatalf("Run() Output = %q, want %q", res.Output, "step budget exhausted")
	}
	if len(res.Steps) != 2 {
		t.Fatalf("len(Steps) = %d, want 2 rejected finishes recorded as failed steps", len(res.Steps))
	}
	for i, st := range res.Steps {
		if !st.IsError {
			t.Fatalf("Steps[%d].IsError = false, want true", i)
		}
	}
}
