package mcp

import (
	"context"
	"encoding/json"
	"errors"
)

// Multi round-trip elicitation (SEP-2322, manual mode) — the host seam.
//
// A modern-era (2026-07-28+) MCP server can answer a tools/call with an
// input_required result carrying elicitation questions the caller must answer
// before retrying the call. The wire loop that fulfils those questions lives
// in Server.CallTool's raw path (see callToolRaw); this file defines the
// host-facing seam it calls through. The types are deliberately fl1nt-native:
// the host never sees mcp-go's wire structs, so the SDK's elicitation types
// cannot leak into host code and a future mcp-go bump stays an internal
// concern of this package.

// ElicitationAction is how the host's user answered a form-mode elicitation.
// It mirrors the wire actions without exposing the wire enums.
type ElicitationAction string

const (
	// ElicitationActionAccept means the user supplied the requested content.
	ElicitationActionAccept ElicitationAction = "accept"
	// ElicitationActionDecline means the user explicitly refused to answer.
	ElicitationActionDecline ElicitationAction = "decline"
	// ElicitationActionCancel means the user dismissed the question without
	// answering either way.
	ElicitationActionCancel ElicitationAction = "cancel"
)

// ElicitationQuestion is one form-mode elicitation question from an MCP
// server, translated out of the wire shape. URL-mode elicitations never reach
// the host: the raw path refuses them (ADR-019) before the seam is called.
type ElicitationQuestion struct {
	// Server is the MCP server name asking the question, so one host
	// handler can attribute and render questions from many servers.
	Server string
	// Message is the server's human-readable explanation of what is being
	// asked and why. Bounded by maxElicitationMessageBytes before the seam
	// is called.
	Message string
	// RequestedSchema is the JSON Schema of the expected answer, preserved
	// as raw bytes. Bounded by maxElicitationSchemaBytes before the seam is
	// called.
	RequestedSchema json.RawMessage
}

// ElicitationAnswer is the host's answer to one ElicitationQuestion. The
// action must be one of the ElicitationAction constants; an empty action is
// invalid (fail closed — the host must state what the user did).
type ElicitationAnswer struct {
	// Action is what the user did with the question.
	Action ElicitationAction
	// Content carries the answer conforming to the question's schema when
	// Action is ElicitationActionAccept, and must be empty for decline and
	// cancel: the answer contract fails closed on the contradiction (an
	// answer that refuses the question while carrying answer bytes is a host
	// bug, and silently dropping the bytes would hide it).
	Content json.RawMessage
}

// ElicitationFunc answers one elicitation question. It is the host seam for
// the raw tools/call round-trip loop: Server.CallTool invokes it with the
// CALLER's context — deliberately without the per-leg callTimeout deadline,
// because a human-in-the-loop wait is the host's own budget to bind (a
// host that binds none accepts an unbounded wait, which is its decision).
type ElicitationFunc func(ctx context.Context, question ElicitationQuestion) (ElicitationAnswer, error)

// errNoElicitationHandler reproduces mcp-go's missing-handler error text
// verbatim, so a server that asks for elicitation while the raw path is
// active without a handler fails with the same attribution on both paths
// (the client path produces the identical text from inside mcp-go).
var errNoElicitationHandler = errors.New("no elicitation handler configured")

// Input-request caps enforced by the raw tools/call path before the elicitation
// seam is ever called. They are fixed SDK policy (not host knobs) in the
// spirit of defaultMCPTimeout: untrusted-server payloads need hard bounds,
// and the elicitation channel is untrusted input by definition.
const (
	// maxElicitationRequests bounds how many elicitation questions one
	// input_required result may carry.
	maxElicitationRequests = 8
	// maxElicitationMessageBytes bounds one question's message.
	maxElicitationMessageBytes = 8 * 1024
	// maxElicitationSchemaBytes bounds one question's requested schema.
	maxElicitationSchemaBytes = 64 * 1024
)

// Elicitation round-trip budget policy (ADR-019): the raw loop retries a call
// at most a bounded number of times per invocation.
const (
	// defaultElicitationMaxRoundTrips is the budget when a server entry
	// leaves ElicitationMaxRoundTrips unset (zero or negative).
	defaultElicitationMaxRoundTrips = 3
	// maxElicitationRoundTripsCeiling is the hard ceiling any configured
	// budget is clamped to — a server that keeps asking for more input
	// past this is spinning, and the call must fail instead of looping.
	maxElicitationRoundTripsCeiling = 10
)

// resolveElicitationMaxRoundTrips normalizes the configured elicitation
// round-trip budget: unset (zero or negative) selects the default 3, and any
// larger value clamps to the ceiling of 10. It is the single normalization
// for the budget — Server.Connect applies it when capturing the live bound
// and Gateway.configChanged applies it when diffing configs, so an edit that
// leaves the effective budget unchanged does not churn the connection.
func resolveElicitationMaxRoundTrips(configured int) int {
	if configured <= 0 {
		return defaultElicitationMaxRoundTrips
	}
	if configured > maxElicitationRoundTripsCeiling {
		return maxElicitationRoundTripsCeiling
	}
	return configured
}
