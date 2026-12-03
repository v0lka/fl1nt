package llm

import "log/slog"

// FinalizeToolCallArgumentsForTest exposes the internal tool-call argument
// repair pass (finalizeToolCallArguments) to cross-module regression tests:
// sp4rk/tools/builtins (package builtins_test) pins that repaired payloads
// decode into the real tool input types the tools layer unmarshals. builtins
// imports llm, so that pin cannot live in this module's own external test
// package (and this module never imports sp4rk). Test-only seam — production
// code must not call it.
func FinalizeToolCallArgumentsForTest(logger *slog.Logger, provider, finishReason, model string, calls []ToolCall) {
	finalizeToolCallArguments(logger, provider, finishReason, model, calls)
}
