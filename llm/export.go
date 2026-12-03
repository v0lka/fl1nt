package llm

import "log/slog"

// FinalizeToolCallArgumentsForTest exposes the internal tool-call argument
// repair pass (finalizeToolCallArguments) to cross-module regression tests:
// a consumer's tools package pins that repaired payloads decode into the real
// tool input types its tool layer unmarshals. That consumer imports llm, so
// the pin cannot live in this module's own external test package (and this
// module never imports a consumer). Test-only seam — production code must
// not call it.
func FinalizeToolCallArgumentsForTest(logger *slog.Logger, provider, finishReason, model string, calls []ToolCall) {
	finalizeToolCallArguments(logger, provider, finishReason, model, calls)
}
