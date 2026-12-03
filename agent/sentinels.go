package agent

import (
	"errors"
	"time"
)

// ErrPaused is the cooperative-pause sentinel: the executor checkpoints (a
// recoverable state, not a failure) when a pause signal trips at a step
// boundary or while a tool call is in flight. It accompanies a non-nil
// executor result whose Steps hold the trajectory collected so far (including
// the last completed tool result); Finished is false. Callers should
// errors.Is-check for ErrPaused to distinguish a recoverable checkpoint from
// cancellation (context.Canceled) or a genuine failure, and may resume the
// run using the returned Steps.
//
// A cancellation that reaches the run while the pause signal is tripped also
// surfaces as ErrPaused rather than context.Canceled: it is the pause
// manifesting through an abandoned ancestor context (a host dismissed a
// blocking tool on pause), and the run checkpoints cooperatively instead of
// failing.
//
// The definition lives here so hosts — including a host-side loop that drives
// the executor — can errors.Is-check the sentinel without importing the
// engine; a consumer that still exposes the historical agent.ErrPaused
// spelling re-exports this value.
var ErrPaused = errors.New("executor paused at step boundary")

// ErrToolTimeout is the per-tool-call ceiling sentinel: a single tool call
// did not complete within the timeout configured by the executor's
// SetToolCallTimeout / WithToolCallTimeout (dispatch sites wrap it with the
// tool name, so a surfaced error reads `tool "name": tool call timed out`).
// The run returns promptly with a nil result instead of blocking the ReAct
// loop indefinitely on a stuck tool; the tool's derived call context is
// cancelled (a cooperative request), so an uninterruptible tool may still
// keep running in its detached goroutine beyond that.
//
// errors.Is-check for ErrToolTimeout to distinguish it from cancellation or
// a genuine tool failure.
var ErrToolTimeout = errors.New("tool call timed out")

// DefaultToolCallTimeout is the recommended per-tool-call ceiling: five
// minutes. A zero value passed to SetToolCallTimeout / WithToolCallTimeout
// DISABLES the timeout (the default executor behavior, fully backward
// compatible). Callers that want the class-wide "no single tool call may
// block the loop indefinitely" guarantee install this value (or a smaller
// one).
const DefaultToolCallTimeout = 5 * time.Minute
