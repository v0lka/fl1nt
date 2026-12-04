package llmbudget

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// WireFormat selects how the transport extracts the model name from the wire.
type WireFormat int

// The wire formats: the first is the JSON-body shape most providers use, the
// second the gemini URL-path shape.
const (
	WireJSONModel WireFormat = iota // top-level JSON "model" field — the openai/anthropic shapes

	WireURLModel // request URL path — the "{baseURL}/models/{model}:generateContent" gemini shape
)

// ModelOverrides carries the per-model operator opinions fed to the resolver
// (ADR-004 D5/D7); zero values mean "no opinion", and only a wire-extracted
// model name can match config. No warmup override by design (D4) — a fixed
// request_timeout already gives a longer first-call deadline.
type ModelOverrides struct {
	RequestTimeout time.Duration // >0: fixed deadline, never escalated
	OutputLimit    int           // >0: explicit per-model output-token ceiling for out_reserve
}

// TransportOptions configures a budget Transport for one provider entry.
type TransportOptions struct {
	// Table is the session-scoped sample table. nil gets a private table
	// (useful for tests; production wiring shares one per session).
	Table *BudgetTable

	// Class is the provider's timeout class (see Classify).
	Class Class

	// Wire selects the model-extraction strategy for this provider.
	Wire WireFormat

	// ProviderName is the logical provider name; it becomes the provider-level
	// budget key ("@" + name) whenever model extraction fails.
	ProviderName string

	// Overrides resolves per-model operator opinions; may be nil.
	Overrides func(model string) ModelOverrides

	// GlobalRequestTimeout is the caller's global fixed request timeout:
	// positive means a fixed deadline that bypasses the adaptive budget
	// (ADR-004 D5).
	GlobalRequestTimeout time.Duration

	// AdaptiveEnabled is the caller's kill-switch (ADR-004 D11; the
	// host wires it from its own config); the transport also refuses to arm
	// when false — a stale wire cannot arm.
	AdaptiveEnabled bool

	// Logger receives Debug-level budget diagnostics; may be nil.
	Logger *slog.Logger
}

// Transport is the adaptive-budget http.RoundTripper (ADR-004 D9)
// installed via the llm.ProviderEntry.HTTPClient seam: it arms every main-agent request
// that carries no deadline of its own with the resolver's budget — the
// stalled-upstream invariant (load-bearing properties: always-arm, never-
// trained provider-level key, service-call pass-through, honest own-expiry,
// deadline outliving RoundTrip). The armed context and the inspected body ride
// on a clone — buffered when it fits budgetBodyPeekBytes, streamed through
// otherwise.
type Transport struct {
	base      http.RoundTripper
	opts      TransportOptions
	mu        sync.Mutex
	lastArmed map[string]time.Duration
}

// NewTransport wraps base (nil → http.DefaultTransport).
func NewTransport(base http.RoundTripper, opts TransportOptions) *Transport {
	if base == nil {
		base = http.DefaultTransport
	}
	if opts.Table == nil {
		opts.Table = NewBudgetTable()
	}
	return &Transport{
		base:      base,
		opts:      opts,
		lastArmed: make(map[string]time.Duration),
	}
}

// Base returns the transport beneath the budget arming — the seam the builder
// tests use to pin the layering contract (ensure-loaded → budget → pin →
// dial).
func (tr *Transport) Base() http.RoundTripper { return tr.base }

// CloseIdleConnections forwards to the transport beneath the budget arming:
// http.Client.CloseIdleConnections only reaches the RoundTripper it was
// handed, so a wrapper without this strands the keep-alive pool.
func (tr *Transport) CloseIdleConnections() {
	type closeIdler interface{ CloseIdleConnections() }
	if idler, ok := tr.base.(closeIdler); ok {
		idler.CloseIdleConnections()
	}
}

// RoundTrip implements http.RoundTripper.
func (tr *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil {
		return nil, errors.New("llmbudget: nil request")
	}
	if _, hasDeadline := req.Context().Deadline(); !tr.opts.AdaptiveEnabled || hasDeadline {
		// Kill-switch off, or the caller owns the deadline — forward untouched;
		// passThrough still reports the attempt's duration.
		return tr.passThrough(req)
	}

	bodyHad := req.Body != nil
	peek, fits, rest, err := tr.peekBody(req.Context(), req.Body)
	if err != nil {
		return nil, err
	}
	// Only a body that fit the inspection cap is inspected for its model: an
	// oversized body is piped through unbuffered, so the provider-level key
	// (never trained, resolves to warmup) prices it against the cap it could
	// read, not against a size it never measured.
	bodyBytes := len(peek)
	var (
		model string
		ok    bool
	)
	if fits {
		model, ok = ExtractModel(tr.opts.Wire, req.URL, peek)
	} else {
		bodyBytes = budgetBodyPeekBytes
		// A streamed body is priced at the peek cap — unless the caller
		// declared its length (ContentLength > 0, i.e. not chunked), which
		// sizes the request honestly without buffering a byte of it. The model
		// stays unknown either way, so the key remains the never-trained
		// provider-level one.
		if cl := req.ContentLength; cl > int64(bodyBytes) {
			if cl > maxPricedBodyBytes {
				cl = maxPricedBodyBytes
			}
			bodyBytes = int(cl)
		}
	}
	key := tr.budgetKey(model, ok)
	ov := tr.overridesFor(model, ok)
	budget := tr.opts.Table.ResolveDeadline(ResolverInput{
		Class:                  tr.opts.Class,
		Key:                    key,
		BodyBytes:              bodyBytes,
		OutputLimit:            ov.OutputLimit,
		PerModelRequestTimeout: ov.RequestTimeout,
		GlobalRequestTimeout:   tr.opts.GlobalRequestTimeout,
		AdaptiveEnabled:        true,
	})
	tr.logBudgetChange(key, budget)

	// The caller-installed AttemptRecorder receives the winning attempt's
	// duration (ADR-004 D1); nil when none was installed.
	rec := attemptRecorderFrom(req.Context())

	parent := req.Context()
	armedCtx, cancel := context.WithTimeout(parent, budget)
	armed := req.Clone(armedCtx)
	if bodyHad {
		if fits {
			armed.Body = io.NopCloser(bytes.NewReader(peek))
			armed.GetBody = func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(peek)), nil
			}
		} else {
			// The inspected head replays ahead of the untouched remainder, so
			// the base transport sees the exact original stream: only the READ
			// is split, the content is unchanged. The caller's GetBody
			// therefore stays valid and is deliberately kept (it rides over
			// from the clone). net/http consults it to decide that a
			// body-bearing request is replayable, so clearing it would stop a
			// POST from being retried after a reset reused connection, and it
			// is also how a 307/308 redirect re-sends the body — both of which
			// worked while the old code buffered every body.
			armed.Body = &prefixReadCloser{Reader: io.MultiReader(bytes.NewReader(peek), rest), Closer: rest}
		}
	}

	start := time.Now()
	resp, err := tr.base.RoundTrip(armed)
	if err != nil {
		// The own-expiry verdict must be taken before cancel() flips the armed
		// context to Canceled.
		own := isOwnExpiry(armedCtx, parent, err)
		cancel()
		if own {
			tr.escalate(key, budget)
			// Chains context.DeadlineExceeded (%w), so the caller's
			// transient-network classification still retries under a fresh
			// budget (ADR-004 D9).
			return nil, ownExpiryError(budget, key, err)
		}
		return nil, err
	}
	if resp == nil {
		// A RoundTripper must not return (nil, nil); a base that does would
		// strand the deadline's timer.
		cancel()
		return nil, errors.New("llmbudget: the wrapped transport returned no response")
	}
	if resp.Body == nil {
		if rec != nil {
			rec.record(time.Since(start))
		}
		cancel()
		return resp, nil
	}
	resp.Body = &budgetBody{
		ReadCloser: resp.Body,
		cancel:     cancel,
		armed:      armedCtx,
		parent:     parent,
		budget:     budget,
		key:        key,
		escalate: func() {
			tr.escalate(key, budget)
		},
		rec:   rec,
		start: start,
	}
	return resp, nil
}

// passThrough forwards the request untouched but still reports the attempt's
// duration to a caller-installed recorder (measured to body completion like
// the armed path), so no router retries pollute the sample.
func (tr *Transport) passThrough(req *http.Request) (*http.Response, error) {
	rec := attemptRecorderFrom(req.Context())
	if rec == nil {
		return tr.base.RoundTrip(req)
	}
	start := time.Now()
	resp, err := tr.base.RoundTrip(req)
	if err != nil || resp == nil {
		return resp, err
	}
	if resp.Body == nil {
		rec.record(time.Since(start))
		return resp, nil
	}
	resp.Body = &recordingBody{ReadCloser: resp.Body, rec: rec, start: start}
	return resp, nil
}

// recordingBody reports the attempt's duration to the caller's
// AttemptRecorder once the body is over — the pass-through counterpart of
// budgetBody.
type recordingBody struct {
	io.ReadCloser
	rec   *AttemptRecorder
	start time.Time
	once  sync.Once
}

func (b *recordingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.once.Do(func() { b.rec.recordSince(err, b.start) })
	}
	return n, err
}

func (b *recordingBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(func() { b.rec.recordSince(nil, b.start) })
	return err
}

// budgetBody ends the request exactly once the response is over: releases the
// armed deadline, escalates on own expiry, reports the duration to the
// caller's recorder. One sync.Once guards the handler — a Close concurrent
// with a Read is legal, and an unsynchronised flag could escalate twice.
type budgetBody struct {
	io.ReadCloser
	cancel   context.CancelFunc
	armed    context.Context // the context.WithTimeout product whose expiry is ours
	parent   context.Context
	budget   time.Duration
	key      string
	escalate func()
	once     sync.Once
	rec      *AttemptRecorder
	start    time.Time
}

func (b *budgetBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		err = b.own(err)
		b.finish(err)
	}
	return n, err
}

func (b *budgetBody) Close() error {
	err := b.ReadCloser.Close()
	b.finish(nil)
	return err
}

// own converts a body-read error into this transport's own-budget-expiry
// error when (and only when) the armed deadline itself expired: the wrapped
// error keeps the (n, err) Read contract and carries the stable marker, so
// IsOwnBudgetExpiry reports a budget death rather than a provider abort.
func (b *budgetBody) own(err error) error {
	if err == nil || errors.Is(err, io.EOF) || !isOwnExpiry(b.armed, b.parent, err) {
		return err
	}
	return ownExpiryError(b.budget, b.key, err)
}

// finish ends the request's budget exactly once: an own-budget-expiry error
// escalates (the once keeps the latch single-shot even on a Read/Close race);
// the duration is reported only on a cleanly-ended body (a retried attempt
// overwrites).
func (b *budgetBody) finish(err error) {
	b.once.Do(func() {
		if IsOwnBudgetExpiry(err) {
			b.escalate()
		}
		if b.rec != nil {
			b.rec.recordSince(err, b.start)
		}
		b.cancel()
	})
}

// isOwnExpiry reports whether err is the deadline this transport armed: the
// exceeded deadline must chain, the ARMED context (the context.WithTimeout
// product) must be the one that expired, and the caller's context must still
// be alive. A DeadlineExceeded raised while the armed context is live belongs
// to the provider or the base transport — someone else's timeout, which must
// not escalate.
func isOwnExpiry(armed, parent context.Context, err error) bool {
	return err != nil &&
		errors.Is(err, context.DeadlineExceeded) &&
		armed != nil && errors.Is(armed.Err(), context.DeadlineExceeded) &&
		(parent == nil || parent.Err() == nil)
}

// ownExpiryError wraps err as this transport's own-budget-expiry error. It is
// the single producer of the wrapper's message: ownBudgetExpiryMarker and the
// format string are the classification seam, so every path (RoundTrip failure
// and body-phase failure alike) must go through here.
func ownExpiryError(budget time.Duration, key string, err error) error {
	return fmt.Errorf("adaptive request budget exhausted: %s armed for %q (%s): %w", budget, key, ownBudgetExpiryMarker, err)
}

// ownBudgetExpiryMarker is the stable signature of this transport's
// own-budget-expiry wrapper (kept in lockstep with the format string above —
// the wrapper's message is the seam, so the two must not drift).
const ownBudgetExpiryMarker = "own budget expiry, not a provider abort; the next budget escalates"

// IsOwnBudgetExpiry reports whether the error chain carries this transport's
// own-budget-expiry wrapper: the adaptive request budget's OWN deadline
// expiry (ADR-004 D9), not a provider abort. Transient-provider
// classification seams must exclude this signature explicitly (a
// budget death escalates in-flight instead of qualifying as a provider-side
// timeout), because the chained context.DeadlineExceeded would otherwise
// satisfy any naive timeout predicate.
func IsOwnBudgetExpiry(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), ownBudgetExpiryMarker)
}

// escalate latches the ×2 escalation for the key and logs it.
func (tr *Transport) escalate(key string, budget time.Duration) {
	tr.opts.Table.Escalate(key)
	if tr.opts.Logger != nil {
		tr.opts.Logger.Debug("llm request budget escalated", "key", key, "budget", budget)
	}
}

// budgetKey returns the table key: the wire-extracted model name, else the
// "@"-prefixed provider name (collision-proof); a nameless provider is "@unknown".
func (tr *Transport) budgetKey(model string, ok bool) string {
	if ok && model != "" {
		return model
	}
	if tr.opts.ProviderName == "" {
		return "@unknown"
	}
	return "@" + tr.opts.ProviderName
}

// overridesFor looks up the per-model operator opinions. Only a
// wire-extracted model name can match config; the provider-level key has none.
func (tr *Transport) overridesFor(model string, ok bool) ModelOverrides {
	if !ok || tr.opts.Overrides == nil {
		return ModelOverrides{}
	}
	return tr.opts.Overrides(model)
}

// logBudgetChange emits a Debug line when the key's armed budget first appears
// or moves — the diagnostic trail of the budget converging (ADR-004 D6).
func (tr *Transport) logBudgetChange(key string, budget time.Duration) {
	if tr.opts.Logger == nil {
		return
	}
	tr.mu.Lock()
	prev, seen := tr.lastArmed[key]
	tr.lastArmed[key] = budget
	tr.mu.Unlock()
	switch {
	case !seen:
		tr.opts.Logger.Debug("llm request budget armed", "key", key, "budget", budget, "class", string(tr.opts.Class))
	case prev != budget:
		tr.opts.Logger.Debug("llm request budget changed", "key", key, "from", prev, "to", budget)
	}
}

// budgetBodyPeekBytes bounds how much of an outbound request body the
// transport buffers for wire inspection: bodies up to this size are read,
// inspected for the model field and replayed from memory; a larger body is
// forwarded as a stream that is never held in RAM. Such a request is priced at
// the peek cap, or at the length the caller declared (ContentLength) when that
// is larger — see maxPricedBodyBytes.
const budgetBodyPeekBytes = 1 << 20

// maxPricedBodyBytes clamps the declared ContentLength used to price a streamed
// body, so the conversion to int is safe on 32-bit builds and a bogus declared
// length cannot inflate a budget without bound.
const maxPricedBodyBytes = 1 << 30

// provisionalBudget is the deadline that covers the request-body inspection:
// the caller's global fixed timeout when one is configured, else the
// resolver's answer for a body of unknown (zero) size under the provider-level
// key. Without it a body reader that blocks would hang RoundTrip before any
// budget exists.
func (tr *Transport) provisionalBudget() time.Duration {
	if tr.opts.GlobalRequestTimeout > 0 {
		return tr.opts.GlobalRequestTimeout
	}
	return tr.opts.Table.ResolveDeadline(ResolverInput{
		Class:           tr.opts.Class,
		Key:             tr.budgetKey("", false),
		BodyBytes:       0,
		AdaptiveEnabled: true,
	})
}

// prefixReadCloser replays already-inspected bytes ahead of the untouched
// remainder of a request body, closing the original reader on Close.
type prefixReadCloser struct {
	io.Reader
	io.Closer
}

// peekBody reads at most budgetBodyPeekBytes+1 bytes of the request body and
// closes it once the whole body has been consumed. fits reports whether the
// body ended inside the cap; when it did not, rest is the still-open remainder
// so the caller can hand the base transport the exact original stream.
//
// The read runs under the provisional deadline: a watchdog goroutine closes
// the body when that deadline expires (closing unblocks a stalled Read), and
// the goroutine is joined before returning, so neither a hung reader nor a
// leaked goroutine outlives the call. An unreadable body is a hard error — it
// could not be forwarded intact anyway.
func (tr *Transport) peekBody(parent context.Context, body io.ReadCloser) (peeked []byte, fits bool, rest io.ReadCloser, err error) {
	if body == nil {
		return nil, true, nil, nil
	}
	provisional := tr.provisionalBudget()
	pctx, pcancel := context.WithTimeout(parent, provisional)
	defer pcancel()

	// One close shared by both racers: the watchdog and the normal path must
	// never close the reader twice.
	var (
		closeOnce sync.Once
		closeErr  error
	)
	closeBody := func() {
		closeOnce.Do(func() { closeErr = body.Close() })
	}

	readDone := make(chan struct{})
	var watchdog sync.WaitGroup
	watchdog.Add(1)
	go func() {
		defer watchdog.Done()
		select {
		case <-pctx.Done():
			closeBody()
		case <-readDone:
		}
	}()

	peeked, readErr := io.ReadAll(io.LimitReader(body, budgetBodyPeekBytes+1))
	close(readDone)
	watchdog.Wait()

	// A provisional-deadline (or caller-cancellation) kill is the diagnosis;
	// the read error it provokes is only the symptom.
	if cause := pctx.Err(); cause != nil {
		closeBody()
		if errors.Is(cause, context.DeadlineExceeded) {
			return nil, false, nil, fmt.Errorf("llmbudget: request body inspection exceeded the provisional %s deadline: %w", provisional, cause)
		}
		return nil, false, nil, fmt.Errorf("llmbudget: reading request body: %w", cause)
	}
	if readErr != nil {
		closeBody()
		return nil, false, nil, fmt.Errorf("llmbudget: buffering request body: %w", readErr)
	}
	if len(peeked) <= budgetBodyPeekBytes {
		closeBody()
		if closeErr != nil {
			return nil, false, nil, fmt.Errorf("llmbudget: closing buffered request body: %w", closeErr)
		}
		return peeked, true, nil, nil
	}
	// Oversized: the body stays open — the remainder is the rest of the stream.
	return peeked, false, body, nil
}

// ExtractModel pulls the model name out of one outbound request per the wire
// format (see the WireFormat variants); ok is false on any failure, and the
// caller falls back to the provider-level key.
func ExtractModel(w WireFormat, u *url.URL, body []byte) (string, bool) {
	switch w {
	case WireURLModel:
		return extractURLModel(u)
	default:
		return extractJSONModel(body)
	}
}

// extractJSONModel reads the top-level "model" field of the JSON request body.
func extractJSONModel(body []byte) (string, bool) {
	if len(body) == 0 {
		return "", false
	}
	var probe struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(body, &probe); err != nil {
		return "", false
	}
	return probe.Model, probe.Model != ""
}

// extractURLModel reads the model from the gemini wire path
// "{baseURL}/models/{model}:generateContent". The colon action suffix and any
// deeper path segment end the name.
func extractURLModel(u *url.URL) (string, bool) {
	if u == nil {
		return "", false
	}
	const marker = "/models/"
	i := strings.Index(u.Path, marker)
	if i < 0 {
		return "", false
	}
	rest := u.Path[i+len(marker):]
	if end := strings.IndexAny(rest, "/:"); end >= 0 {
		rest = rest[:end]
	}
	return rest, rest != ""
}
