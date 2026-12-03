// Package agent provides the type and interface half of the ReAct agent loop:
// the step model surface, executor-facing interfaces (LLMCaller,
// ToolExecutor, ContextManager), the Events emission contract, HITL hooks,
// context plumbing (step outputs, fact memory, tool-call bindings), the
// finish tool, and the pause/timeout sentinels hosts check with errors.Is.
//
// The executor loop itself — the ReAct iteration, subagent parallelism,
// router and reflector — is engine material and lives in sp4rk/agent, which
// consumes these types. fl1nt/agent deliberately knows nothing about the
// loop's control flow: everything here is the stable vocabulary the engine
// and hosts share.
package agent
