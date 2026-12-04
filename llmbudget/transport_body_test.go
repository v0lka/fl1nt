package llmbudget

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// blockingBody blocks every read until ctx ends, then reports the context's
// error — a streamed response that dies with the armed deadline.
type blockingBody struct{ ctx context.Context }

func (b *blockingBody) Read([]byte) (int, error) {
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (b *blockingBody) Close() error { return nil }

// countingReadCloser counts the bytes pulled from the source request body and
// records whether the transport closed it.
type countingReadCloser struct {
	r      io.Reader
	n      *atomic.Int64
	closed atomic.Bool
}

func (c *countingReadCloser) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

func (c *countingReadCloser) Close() error {
	c.closed.Store(true)
	return nil
}

// stalledBody never delivers a byte: every read blocks until the body is
// closed — a request body that would hang RoundTrip if nothing bounded it.
type stalledBody struct {
	closed    chan struct{}
	closeOnce sync.Once
}

func newStalledBody() *stalledBody { return &stalledBody{closed: make(chan struct{})} }

func (b *stalledBody) Read([]byte) (int, error) {
	<-b.closed
	return 0, errors.New("stalled body closed")
}

func (b *stalledBody) Close() error {
	b.closeOnce.Do(func() { close(b.closed) })
	return nil
}

func (b *stalledBody) isClosed() bool {
	select {
	case <-b.closed:
		return true
	default:
		return false
	}
}

// An oversized request body is never buffered: the transport reads exactly the
// inspection cap plus one byte, hands the base transport the original stream
// byte-for-byte, prices the request at the cap under the provider-level key
// (model extraction is skipped) and leaves GetBody unset.
func TestTransportStreamsOversizedBodyWithoutBuffering(t *testing.T) {
	// The head is valid JSON with a model field: if extraction were (wrongly)
	// attempted on the peeked prefix, the model key would be used.
	payload := append([]byte(`{"model":"gpt-test","data":"`), bytes.Repeat([]byte("x"), budgetBodyPeekBytes+4096)...)

	var pulled atomic.Int64
	src := &countingReadCloser{r: bytes.NewReader(payload), n: &pulled}

	readAtEntry := int64(-1)
	stub := &stubTransport{onEnter: func() { readAtEntry = pulled.Load() }}
	// A logger makes the transport record the key it armed (diagnostics trail).
	tr := budgetTransport(t, stub, NewBudgetTable(), func(o *TransportOptions) {
		o.Logger = slog.New(&captureHandler{})
	})

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://api.example.com/v1/chat/completions", http.NoBody)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Body = src

	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	_ = resp.Body.Close()

	// The peek is bounded: the base transport must start reading after exactly
	// cap+1 bytes, never after the whole (larger) body.
	if want := int64(budgetBodyPeekBytes + 1); readAtEntry != want {
		t.Fatalf("bytes pulled from the source before the base transport ran = %d, want %d", readAtEntry, want)
	}

	stub.mu.Lock()
	defer stub.mu.Unlock()
	if !bytes.Equal(stub.gotBody, payload) {
		t.Fatalf("downstream body differs from the source: got %d bytes, want %d", len(stub.gotBody), len(payload))
	}
	if !stub.hasDeadline {
		t.Fatal("an oversized body must still be armed (stalled-upstream invariant)")
	}
	if stub.sawGetBody {
		t.Fatal("GetBody must stay nil for an oversized body whose caller supplied none: nothing was buffered")
	}
	if !src.closed.Load() {
		t.Fatal("the transport must close the request body it consumed")
	}

	// Model extraction is skipped for an oversized body: the provider-level
	// key prices the request.
	tr.mu.Lock()
	_, sawModelKey := tr.lastArmed["gpt-test"]
	_, sawProviderKey := tr.lastArmed["@prov"]
	tr.mu.Unlock()
	if sawModelKey {
		t.Fatal("an oversized body must not be searched for its model")
	}
	if !sawProviderKey {
		t.Fatalf("an oversized body must fall back to the provider-level key; armed keys: %v", tr.lastArmed)
	}
}

// A body reader that never delivers bytes is bounded by the provisional
// body-inspection deadline: RoundTrip fails promptly, the watchdog closes the
// body to unblock the read, and the base transport is never reached. The
// provisional kill is not an armed-budget death, so nothing escalates.
func TestTransportStalledBodyReadIsBoundedByProvisionalDeadline(t *testing.T) {
	const provisional = 60 * time.Millisecond
	body := newStalledBody()
	stub := &stubTransport{}
	tb := NewBudgetTable()
	tr := budgetTransport(t, stub, tb, func(o *TransportOptions) {
		o.GlobalRequestTimeout = provisional
	})

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://api.example.com/v1/chat/completions", http.NoBody)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Body = body

	start := time.Now()
	resp, err := tr.RoundTrip(req)
	elapsed := time.Since(start)
	if err == nil {
		if resp != nil {
			_ = resp.Body.Close()
		}
		t.Fatal("expected the provisional body-inspection deadline to fail the request")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error must chain context.DeadlineExceeded (retryable); got %v", err)
	}
	if elapsed < provisional/2 || elapsed > 5*time.Second {
		t.Fatalf("RoundTrip returned after %v, want ~%v", elapsed, provisional)
	}
	if !body.isClosed() {
		t.Fatal("the watchdog must close the stalled body to unblock the read")
	}
	if IsOwnBudgetExpiry(err) {
		t.Fatalf("a provisional inspection kill is not an armed-budget death; got %v", err)
	}
	stub.mu.Lock()
	entered := stub.entered
	stub.mu.Unlock()
	if entered {
		t.Fatal("the base transport must not be handed a request whose body could not be framed")
	}
	if _, escal := tb.state("@prov"); escal != 1 {
		t.Fatalf("escalation latch = %v, want 1 (no escalation)", escal)
	}
}

// A body that fits is buffered exactly as before: replay is byte-identical and
// GetBody works, which is the contract the oversized path gives up.
func TestTransportBuffersBodyWithinCap(t *testing.T) {
	payload := append([]byte(`{"model":"gpt-test","data":"`), bytes.Repeat([]byte("x"), budgetBodyPeekBytes-64)...)
	stub := &stubTransport{}
	tr := budgetTransport(t, stub, NewBudgetTable(), nil)

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://api.example.com/v1/chat/completions", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	_ = resp.Body.Close()

	stub.mu.Lock()
	defer stub.mu.Unlock()
	if !bytes.Equal(stub.gotBody, payload) {
		t.Fatalf("downstream body differs: got %d bytes, want %d", len(stub.gotBody), len(payload))
	}
	if !stub.getBodyOK {
		t.Fatal("a body within the cap must keep a replayable GetBody")
	}
	if !stub.sawGetBody {
		t.Fatal("GetBody must be set for a buffered body")
	}
}

// TestTransportKeepsCallerGetBodyForOversizedBody pins the replay contract on
// the streaming path: the body content is unchanged (only the read is split
// into peek + remainder), so a replay function the caller installed must
// survive arming. net/http consults GetBody to decide that a body-bearing
// request is replayable — clearing it for every oversized body stopped a POST
// from being retried after a reset reused connection and removed the only way
// a 307/308 redirect can re-send the body. The distinct case of a caller that
// supplied no GetBody is covered by
// TestTransportStreamsOversizedBodyWithoutBuffering.
func TestTransportKeepsCallerGetBodyForOversizedBody(t *testing.T) {
	payload := append([]byte(`{"model":"gpt-test","data":"`), bytes.Repeat([]byte("x"), budgetBodyPeekBytes+4096)...)
	payload = append(payload, []byte(`"}`)...)

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
		"https://api.example.com/v1/chat/completions", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if req.GetBody == nil {
		t.Fatal("premise: http.NewRequest over a *bytes.Reader installs GetBody")
	}

	stub := &stubTransport{}
	tr := budgetTransport(t, stub, NewBudgetTable(), nil)
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	_ = resp.Body.Close()

	stub.mu.Lock()
	defer stub.mu.Unlock()
	if !bytes.Equal(stub.gotBody, payload) {
		t.Fatalf("downstream body differs from the source: got %d bytes, want %d", len(stub.gotBody), len(payload))
	}
	if !stub.sawGetBody {
		t.Fatal("the caller's GetBody was dropped for an oversized body; a body-bearing request is then not replayable")
	}
	if !stub.getBodyOK {
		t.Fatal("the preserved GetBody must replay the same bytes as the streamed body")
	}
}
