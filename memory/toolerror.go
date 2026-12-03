package memory

// ToolErrorKind classifies an error ToolResult (IsError=true) by what the
// MODEL must do about it, so emitters and hosts can distinguish "the call
// itself was wrong — fix the arguments" from "the call was fine and the work
// failed" without parsing prose. The zero value ("") means unspecified — the
// legacy behaviour of ErrorResult and of any ToolResult built before the
// field existed.
type ToolErrorKind string

const (
	// ToolErrorInvalidCall marks a result whose call violated its argument
	// contract, so the fix is on the caller's side — correct the arguments
	// and retry: a schema violation caught by the registry's pre-dispatch
	// validator or the batch pre-flight, an input the tool could not parse
	// (ParseInputError), a name that resolved to no tool (ToolNotFoundResult),
	// or a builtin's own contract check (InvalidCallResult), which may follow
	// a cheap look at the argument's referent (a path of the wrong kind for
	// the tool, an old_string that does not match the file). What makes a
	// result invalid_call is that remedy, not whether a syscall ran first;
	// an environmental failure after the arguments were accepted is
	// execution, never invalid_call.
	ToolErrorInvalidCall ToolErrorKind = "invalid_call"
	// ToolErrorExecution marks a result whose arguments were acceptable but
	// whose work failed: a tool that ran (or was dispatched) and reported an
	// error (a missing path or URL, permission denied, a timeout, a failed
	// write), or an executor-synthesised error that is not a call-shape
	// problem (a truncation interception, a HITL rejection, a user denial, a
	// repeat-circuit-breaker interception, or the batch path's
	// infrastructure-error conversion). The validation/parse breaker aborts
	// are call-shape problems and stamp invalid_call instead; a non-error
	// breaker nudge (the fruitless breaker) carries no class.
	ToolErrorExecution ToolErrorKind = "execution"
)
