// Command example09 shows how a consumer builds the ReAct loop itself on top of
// the fl1nt/agent vocabulary. fl1nt deliberately ships the stable *types* —
// Step, ExecutorResult, Events, HITLHandler, the finish tool, context helpers —
// and not the loop; this example is a 90-line engine proving the seam works.
//
// It demonstrates:
//   - an LLMCaller (the Router) and a ToolExecutor (the ToolRegistry);
//   - event emission through a custom Events implementation (NoopEvents embed);
//   - a human-in-the-loop hook that rewrites one tool's input and decides what
//     happens at the step limit;
//   - the finish tool and the ExecutorResult shape;
//   - checklist parsing and the grouped tool-catalog renderer.
//
// Offline by default against a scripted fake OpenAI endpoint. Pass -live to use
// OPENAI_API_KEY.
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
	"strings"
	"sync/atomic"
	"time"

	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/tools"
)

// --- A tiny custom tool -----------------------------------------------------

type addTool struct{ *tools.BaseTool }

func newAddTool() *addTool {
	return &addTool{BaseTool: &tools.BaseTool{
		ToolName:        "add",
		ToolDescription: "Add two integers a and b.",
		ToolGroup:       tools.GroupSystem,
		Policy:          tools.PolicyAlwaysAllow,
		Schema:          json.RawMessage(`{"type":"object","properties":{"a":{"type":"integer"},"b":{"type":"integer"}},"required":["a","b"]}`),
	}}
}

func (t *addTool) Execute(_ context.Context, input json.RawMessage) (tools.ToolResult, error) {
	var in struct{ A, B int }
	if err := json.Unmarshal(input, &in); err != nil {
		return tools.ParseInputError(err)
	}
	return tools.ToolResult{Content: fmt.Sprintf("%d", in.A+in.B)}, nil
}

// --- Events -----------------------------------------------------------------

type recorder struct {
	agent.NoopEvents
}

func (*recorder) StepStart(n int) { fmt.Printf("  [event] StepStart(%d)\n", n) }
func (*recorder) Thought(n int, content, reasoning string) {
	fmt.Printf("  [event] Thought(%d, %q)\n", n, truncate(content, 60))
}
func (*recorder) ToolCall(n, idx int, name, args, src string) {
	fmt.Printf("  [event] ToolCall(%d, %d, %s, %s)\n", n, idx, name, truncate(args, 50))
}
func (*recorder) ToolResult(n, idx, resultLen int, preview string, isErr bool) {
	fmt.Printf("  [event] ToolResult(%d, %d, len=%d, err=%v, %q)\n", n, idx, resultLen, isErr, truncate(preview, 40))
}
func (*recorder) StepComplete(n int, d time.Duration) {
	fmt.Printf("  [event] StepComplete(%d, %s)\n", n, d.Round(time.Millisecond))
}
func (*recorder) Finishing(n int, summary string) {
	fmt.Printf("  [event] Finishing(%d, %q)\n", n, truncate(summary, 50))
}

// --- HITL -------------------------------------------------------------------

type hitl struct {
	limitCalls atomic.Int32
}

func (h *hitl) OnToolCall(_ context.Context, toolName string, input json.RawMessage) (*agent.HITLToolDecision, error) {
	if toolName == "add" {
		// The human corrects the operands before the tool runs.
		fmt.Println("  [hitl] rewriting add input to {a:10,b:5}")
		return &agent.HITLToolDecision{
			Allow:         true,
			ModifiedInput: json.RawMessage(`{"a":10,"b":5}`),
			Reason:        "corrected operands",
		}, nil
	}
	return &agent.HITLToolDecision{Allow: true}, nil
}

func (h *hitl) OnStepLimit(_ context.Context, current, max int, reason string) (agent.StepLimitResponse, error) {
	if h.limitCalls.Add(1) == 1 {
		fmt.Printf("  [hitl] step limit reached (%d/%d): allow one more\n", current, max)
		return agent.StepLimitAllowOnce, nil
	}
	fmt.Printf("  [hitl] step limit reached again: stop\n")
	return agent.StepLimitDeny, nil
}

// --- The loop (engine material) --------------------------------------------

type engine struct {
	caller   agent.LLMCaller
	exec     agent.ToolExecutor
	events   agent.Events
	hitl     agent.HITLHandler
	maxSteps int
	tools    []llm.ToolDefinition
}

func (e *engine) Run(ctx context.Context, task string) (agent.ExecutorResult, error) {
	msgs := []llm.Message{
		{Role: "system", Content: "You are a helpful arithmetic agent. Use tools, then call finish."},
		{Role: "user", Content: task},
	}
	var steps []agent.Step

	for i := 1; ; i++ {
		e.events.StepStart(i)
		resp, err := e.caller.Call(ctx, llm.ChatRequest{Messages: msgs, Tools: e.tools, MaxTokens: 256})
		if err != nil {
			return agent.ExecutorResult{Steps: steps}, err
		}
		e.events.Thought(i, resp.Message.Content, resp.Reasoning)

		if len(resp.Message.ToolCalls) == 0 {
			e.events.Finishing(i, resp.Message.Content)
			return agent.ExecutorResult{Output: resp.Message.Content, Steps: steps, Finished: true}, nil
		}

		// Append the assistant turn carrying the tool call(s).
		msgs = append(msgs, llm.Message{
			Role: "assistant", Content: resp.Message.Content, ToolCalls: resp.Message.ToolCalls,
		})

		for idx, call := range resp.Message.ToolCalls {
			input := call.Input
			if e.hitl != nil {
				dec, herr := e.hitl.OnToolCall(ctx, call.Name, input)
				if herr != nil {
					return agent.ExecutorResult{Steps: steps}, herr
				}
				if dec != nil && !dec.Allow {
					msgs = append(msgs, toolMsg(call.ID, "denied by human: "+dec.Reason))
					continue
				}
				if dec != nil && dec.ModifiedInput != nil {
					input = dec.ModifiedInput
				}
			}

			e.events.ToolCall(i, idx, call.Name, string(input), "core")
			start := time.Now()
			res, xerr := e.exec.Execute(ctx, call.Name, input)
			if xerr != nil {
				return agent.ExecutorResult{Steps: steps}, xerr
			}
			e.events.ToolResult(i, idx, len(res.Content), res.Content, res.IsError)

			// The finish tool ends the run with its answer — but only when it
			// actually succeeded. The registry can return IsError=true with a
			// nil Go error (prevalidation failure, policy denial, or
			// FinishTool's own input-parse error), and treating that as
			// completion would hand the diagnostic string back as the final
			// answer. Fall through instead: the rejected call is recorded like
			// any other failed tool call and the model gets to retry.
			if call.Name == "finish" && !res.IsError {
				e.events.Finishing(i, res.Content)
				return agent.ExecutorResult{Output: res.Content, Steps: steps, Finished: true}, nil
			}

			steps = append(steps, agent.Step{
				Thought:     resp.Message.Content,
				Action:      llm.ToolCall{ID: call.ID, Name: call.Name, Input: input},
				Observation: res.Content,
				IsError:     res.IsError,
				TokensUsed:  resp.Usage.OutputTokens,
			})
			msgs = append(msgs, toolMsg(call.ID, res.Content))
			e.events.StepComplete(i, time.Since(start))
		}

		// Step budget: ask HITL what to do at the boundary.
		if i >= e.maxSteps {
			dec, herr := e.hitl.OnStepLimit(ctx, i, e.maxSteps, "")
			if herr != nil {
				return agent.ExecutorResult{Steps: steps}, herr
			}
			switch dec {
			case agent.StepLimitAllowOnce:
				e.maxSteps = i + 1
			case agent.StepLimitAllowMore:
				e.maxSteps += 10
			default:
				return agent.ExecutorResult{Output: "step budget exhausted", Steps: steps}, nil
			}
		}
	}
}

func toolMsg(id, content string) llm.Message {
	return llm.Message{Role: "tool", ToolCallID: id, Content: content}
}

func main() {
	live := flag.Bool("live", false, "use the real OpenAI API")
	flag.Parse()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// --- Build the executor and the tool catalog. ---
	reg := tools.NewToolRegistry()
	reg.Register(newAddTool())
	reg.Register(agent.NewFinishTool())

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

	router, err := llm.NewRouter(ctx, llm.RouterConfig{
		Providers:  []llm.ProviderEntry{{Name: "openai", ProviderType: "openai", APIKey: key, BaseURL: baseURL, Models: []string{"gpt-4o-mini"}}},
		MaxRetries: -1,
	}, llm.NewModelRegistry(nil))
	if err != nil {
		log.Fatal(err)
	}

	eng := &engine{
		caller:   router,
		exec:     reg,
		events:   &recorder{},
		hitl:     &hitl{},
		maxSteps: 1, // deliberately small to exercise OnStepLimit
		tools:    toolDefs(reg),
	}

	fmt.Println("=== 1. running the ReAct loop ===")
	result, err := eng.Run(ctx, "Please add 2 and 3, then finish.")
	if err != nil {
		log.Fatalf("run: %v", err)
	}
	fmt.Printf("finished=%v steps=%d output=%q\n", result.Finished, len(result.Steps), result.Output)

	fmt.Println("\n=== 2. tool catalog renderer ===")
	fmt.Println(indent(agent.BuildGroupedToolList(reg.List()), "  "))

	fmt.Println("\n=== 3. checklist parsing ===")
	for _, item := range agent.ParseTodoItems("- [x] read spec\n- [ ] write example\n\n- malformed line") {
		fmt.Printf("  done=%v %q\n", item.Checked, item.Text)
	}
}

func toolDefs(reg *tools.ToolRegistry) []llm.ToolDefinition {
	var defs []llm.ToolDefinition
	for _, d := range reg.List() {
		defs = append(defs, llm.ToolDefinition{Name: d.Name, Description: d.Description, InputSchema: d.InputSchema})
	}
	return defs
}

// newScriptedServer returns an assistant tool call on the first request and a
// finish call on the second.
func newScriptedServer() *httptest.Server {
	var n atomic.Int32
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := n.Add(1)
		var toolCalls []any
		if cur == 1 {
			toolCalls = []any{map[string]any{
				"id": "call-add", "type": "function",
				"function": map[string]any{"name": "add", "arguments": `{"a":2,"b":3}`},
			}}
		} else {
			toolCalls = []any{map[string]any{
				"id": "call-finish", "type": "function",
				"function": map[string]any{"name": "finish", "arguments": `{"answer":"The sum is 15 (the human corrected 2+3 to 10+5)."}`},
			}}
		}
		finish := "tool_calls"
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "c", "object": "chat.completion", "created": 1, "model": "gpt-4o-mini",
			"choices": []any{map[string]any{
				"index": 0,
				"message": map[string]any{
					"role": "assistant", "content": "thinking...", "tool_calls": toolCalls,
				},
				"finish_reason": finish,
			}},
			"usage": map[string]any{"prompt_tokens": 20, "completion_tokens": 12, "total_tokens": 32},
		})
	}))
}

func truncate(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

func indent(s, pad string) string {
	return pad + strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", "\n"+pad)
}
