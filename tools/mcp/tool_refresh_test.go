package mcp

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"

	sdktools "github.com/v0lka/fl1nt/tools"
)

// The tool-refresh tests pin the live tool-list refresh contract (ADR-020):
// a per-connection goroutine turns notifications/tools/list_changed into a
// debounced re-list that re-registers the server's tools, delivering through
// the modern era's opt-in subscriptions/listen stream (SEP-2575) and the
// legacy era's transport notifications alike, with a failed re-list never
// tearing the connection down. The debounce timing is pinned under virtual
// time (testing/synctest); the delivery paths run against real mcp-go
// servers of both eras.

// waitFor polls cond until it holds or the deadline elapses, failing the
// test with message on the latter.
func waitFor(t *testing.T, deadline time.Duration, message string, cond func() bool) {
	t.Helper()
	expiry := time.Now().Add(deadline)
	for time.Now().Before(expiry) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s (waited %s)", message, deadline)
}

// TestRunDebouncedRefresh_CoalescesBurst pins the coalescing contract under
// virtual time: a burst of notifications inside one debounce window must
// produce exactly one fire, the fire happens only after the window has been
// quiet (trailing edge), and the loop does not fire again without a new
// signal. Virtual time advances through the main goroutine's Sleeps (the
// bubble clock only moves when every goroutine in the bubble is blocked —
// synctest.Wait would return the instant the loop blocked on its pending
// timer, before the timer ever fired).
func TestRunDebouncedRefresh_CoalescesBurst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		signals := make(chan struct{}, 1)
		var fires, firedAt atomic.Int64
		start := time.Now()
		done := make(chan struct{})
		go func() {
			defer close(done)
			runDebouncedRefresh(ctx, signals,
				func() time.Duration { return 500 * time.Millisecond },
				func() { fires.Add(1); firedAt.Store(int64(time.Since(start))) })
		}()

		// Three notifications land at virtual t=0/100/200ms — all inside the
		// 500ms window, so they must coalesce into a single re-list that
		// fires 500ms after the LAST signal (trailing edge: t=700ms).
		for i := 0; i < 3; i++ {
			select {
			case signals <- struct{}{}:
			default:
			}
			time.Sleep(100 * time.Millisecond)
		}
		// Sleep past the debounce window: the pending timer fires during the
		// sleep, at virtual t=700ms.
		time.Sleep(600 * time.Millisecond)
		if got := fires.Load(); got != 1 {
			t.Errorf("a burst of three signals inside one window fired %d times, want 1", got)
		}
		if at := time.Duration(firedAt.Load()); at < 700*time.Millisecond {
			t.Errorf("debounce fired at %s, want no earlier than 500ms after the last signal (700ms)", at)
		}

		// No further notifications: no further fires, however long the loop
		// idles.
		time.Sleep(2 * time.Second)
		if got := fires.Load(); got != 1 {
			t.Errorf("fires after a quiet period = %d, want 1", got)
		}

		cancel()
		<-done
	})
}

// TestRunDebouncedRefresh_SignalDuringFireArmsNextWindow pins the
// no-loss-during-refresh property: a notification that arrives while a fire
// is in flight is buffered by the one-slot signal channel and arms the next
// window instead of being dropped.
func TestRunDebouncedRefresh_SignalDuringFireArmsNextWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		signals := make(chan struct{}, 1)
		var fires atomic.Int32
		var once sync.Once
		done := make(chan struct{})
		go func() {
			defer close(done)
			runDebouncedRefresh(ctx, signals,
				func() time.Duration { return 200 * time.Millisecond },
				func() {
					fires.Add(1)
					// A change notification lands while the FIRST re-list
					// runs — exactly once, so the loop can settle after
					// proving the buffered signal is not lost.
					once.Do(func() {
						select {
						case signals <- struct{}{}:
						default:
						}
					})
				})
		}()

		select {
		case signals <- struct{}{}:
		default:
		}
		// First fire at t=200ms, the buffered signal re-arms, second fire at
		// t=400ms — both inside this sleep.
		time.Sleep(1 * time.Second)
		if got := fires.Load(); got != 2 {
			t.Errorf("a signal arriving during a fire produced %d fires total, want 2 (the buffered signal must arm the next window)", got)
		}
		time.Sleep(1 * time.Second)
		if got := fires.Load(); got != 2 {
			t.Errorf("fires after settling = %d, want 2", got)
		}

		cancel()
		<-done
	})
}

// TestRunDebouncedRefresh_CancelBeforeFire pins the stop-on-Close semantics
// at the loop level: cancelling the context while a refresh is pending exits
// the loop without firing it, promptly.
func TestRunDebouncedRefresh_CancelBeforeFire(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		signals := make(chan struct{}, 1)
		var fires atomic.Int32
		done := make(chan struct{})
		go func() {
			defer close(done)
			runDebouncedRefresh(ctx, signals,
				func() time.Duration { return 500 * time.Millisecond },
				func() { fires.Add(1) })
		}()

		select {
		case signals <- struct{}{}:
		default:
		}
		time.Sleep(100 * time.Millisecond) // still inside the window
		cancel()
		<-done
		if got := fires.Load(); got != 0 {
			t.Errorf("a cancelled pending refresh fired %d times, want 0", got)
		}
	})
}

// TestRunDebouncedRefresh_DebounceResolverReadPerArm pins the injectable
// debounce: the window is resolved through the function at every (re)arm, so
// a live change of the window takes effect on the next notification.
func TestRunDebouncedRefresh_DebounceResolverReadPerArm(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		signals := make(chan struct{}, 1)
		var fires atomic.Int32
		window := int64(500)
		done := make(chan struct{})
		go func() {
			defer close(done)
			runDebouncedRefresh(ctx, signals,
				func() time.Duration { return time.Duration(atomic.LoadInt64(&window)) * time.Millisecond },
				func() { fires.Add(1) })
		}()

		select {
		case signals <- struct{}{}:
		default:
		}
		time.Sleep(600 * time.Millisecond) // past the 500ms window
		if got := fires.Load(); got != 1 {
			t.Fatalf("first window fired %d times, want 1", got)
		}

		// Shrink the live window and signal again: the next arm must pick
		// the new value up — the second fire lands well inside the old
		// 500ms window, inside this 200ms sleep.
		atomic.StoreInt64(&window, 50)
		select {
		case signals <- struct{}{}:
		default:
		}
		time.Sleep(200 * time.Millisecond)
		if got := fires.Load(); got != 2 {
			t.Errorf("second window fired %d times total, want 2 (the resolver must be re-read per arm)", got)
		}

		cancel()
		<-done
	})
}

// methodRecorder wraps an mcp-go HTTP server and records what the client
// sends: whether a subscriptions/listen request was ever seen (the
// modern-era opt-in proof — and the legacy-era never-send proof) and how
// many tools/list requests arrived. breakList, when set, fails tools/list
// requests with a 500 before they reach the inner server, turning the
// re-list path into a transport error without touching any other method.
//
// For a subscriptions/listen request the response writer is wrapped in an
// ackWatcher, whose channel closes when the server first writes on the
// stream — the subscriptions/acknowledged notification, which the server
// sends after installing the subscription filter. Awaiting that channel is
// the deterministic barrier proving the subscription is live server-side,
// so a broadcast emitted after it cannot be missed.
type methodRecorder struct {
	inner     http.Handler
	mu        sync.Mutex
	sawListen bool
	listCalls int
	breakList atomic.Bool
	ackSeen   chan struct{}
	ackOnce   sync.Once
}

func newMethodRecorder(inner http.Handler) *methodRecorder {
	return &methodRecorder{inner: inner, ackSeen: make(chan struct{})}
}

func (r *methodRecorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method == http.MethodPost {
		body, err := io.ReadAll(req.Body)
		if err == nil {
			req.Body = io.NopCloser(bytes.NewReader(body))
			if bytes.Contains(body, []byte(`"subscriptions/listen"`)) {
				r.mu.Lock()
				r.sawListen = true
				r.mu.Unlock()
				w = &ackWatcher{ResponseWriter: w, rec: r}
			}
			if bytes.Contains(body, []byte(`"tools/list"`)) {
				r.mu.Lock()
				r.listCalls++
				r.mu.Unlock()
				if r.breakList.Load() {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
			}
		}
	}
	r.inner.ServeHTTP(w, req)
}

func (r *methodRecorder) listCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.listCalls
}

func (r *methodRecorder) setBreakList(broken bool) {
	r.breakList.Store(broken)
}

// markAck records the first write on a listen stream's response.
func (r *methodRecorder) markAck() {
	r.ackOnce.Do(func() { close(r.ackSeen) })
}

// acked reports whether the listen stream has delivered its first bytes (the
// subscriptions acknowledgement), bounded by deadline.
func (r *methodRecorder) acked(deadline time.Duration) bool {
	select {
	case <-r.ackSeen:
		return true
	case <-time.After(deadline):
		return false
	}
}

// ackWatcher marks the first non-empty write on the wrapped response writer.
type ackWatcher struct {
	http.ResponseWriter
	rec *methodRecorder
}

func (w *ackWatcher) Write(p []byte) (int, error) {
	if len(p) > 0 {
		w.rec.markAck()
	}
	return w.ResponseWriter.Write(p)
}

// Flush forwards flushing so the streamable server's streaming-capability
// check keeps passing through the wrapper (a subscriptions/listen stream is
// rejected outright when the writer cannot flush).
func (w *ackWatcher) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// addEchoTool registers a trivial echo tool on an mcp-go test server.
func addEchoTool(s *mcpserver.MCPServer, name string) {
	s.AddTool(mcp.NewTool(name, mcp.WithDescription("echo tool")),
		func(_ context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return mcp.NewToolResultText("ok"), nil
		})
}

// TestGateway_ToolListRefresh_ModernEra is the modern-era integration leg:
// the gateway connects to a current-generation mcp-go streamable HTTP server,
// opts its tool refresh into notifications through subscriptions/listen
// (SEP-2575 — without the stream the server would deliver nothing), and a
// server-side tool add/remove re-registers the fresh tool set in the host
// registry: added tools appear, removed tools disappear, and unchanged tools
// survive. The connection itself stays up throughout.
func TestGateway_ToolListRefresh_ModernEra(t *testing.T) {
	mcpServer := mcpserver.NewMCPServer("refresh-modern", "1.0.0")
	addEchoTool(mcpServer, "echo")
	addEchoTool(mcpServer, "ping")
	rec := newMethodRecorder(mcpserver.NewStreamableHTTPServer(mcpServer))
	live := httptest.NewServer(rec)
	t.Cleanup(live.Close)

	gateway := newGateway()
	// t.Cleanup runs LIFO: stop the gateway (which tears the subscriptions/
	// listen stream down) BEFORE the httptest server closes.
	t.Cleanup(func() { _ = gateway.Stop() })

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := gateway.Start(ctx, map[string]ServerConfig{
		"refreshsrv": {Transport: "http", URL: live.URL, Timeout: 10 * time.Second},
	}); err != nil {
		t.Fatalf("gateway.Start: %v", err)
	}
	registry := sdktools.NewToolRegistry()
	if err := gateway.RegisterTools(registry); err != nil {
		t.Fatalf("gateway.RegisterTools: %v", err)
	}
	server := gateway.GetServer("refreshsrv")
	if server == nil {
		t.Fatal("gateway.GetServer(\"refreshsrv\") = nil, want the live server")
	}
	// Shrink the debounce so the refresh lands within the test's polling
	// budget; the window is injectable exactly for this.
	server.setRefreshDebounce(25 * time.Millisecond)

	// The modern era is opt-in: the refresh only hears about tool changes
	// because it opened a subscriptions/listen stream after Connect. Waiting
	// for the acknowledgement (the stream's first write) proves the
	// subscription is live server-side, so the broadcast below cannot race
	// the stream's establishment.
	if !rec.acked(5 * time.Second) {
		t.Fatal("the client never opened an acknowledged subscriptions/listen stream")
	}

	// A server-side tool add broadcasts tools/list_changed; the debounced
	// refresh must re-list and re-register the fresh tool set.
	addEchoTool(mcpServer, "upper")
	waitFor(t, 5*time.Second, "an added tool never reached the registry",
		func() bool { _, ok := registry.Get("upper"); return ok })
	for _, kept := range []string{"echo", "ping"} {
		if _, ok := registry.Get(kept); !ok {
			t.Errorf("tool %q fell out of the registry when an unrelated tool was added", kept)
		}
	}
	waitFor(t, 5*time.Second, "the server snapshot never picked up the added tool",
		func() bool {
			for _, name := range server.Status().Tools {
				if name == "upper" {
					return true
				}
			}
			return false
		})

	// A server-side removal must unregister the tool and keep the rest.
	mcpServer.DeleteTools("echo")
	waitFor(t, 5*time.Second, "a removed tool stayed registered",
		func() bool { _, ok := registry.Get("echo"); return !ok })
	if _, ok := registry.Get("ping"); !ok {
		t.Error("tool \"ping\" fell out of the registry when \"echo\" was removed")
	}
	if _, ok := registry.Get("upper"); !ok {
		t.Error("tool \"upper\" fell out of the registry when \"echo\" was removed")
	}
	if !server.IsConnected() {
		t.Error("the refresh tore the connection down; it must stay connected")
	}
	if server.Status().Unhealthy {
		t.Error("a tool-list refresh marked the server unhealthy; only call timeouts may")
	}
}

// TestServer_ToolListRefresh_LegacyEraTransportNotifications is the
// legacy-era leg: the scripted stdio helper negotiates the initialize-era
// revision (2025-11-25), emits tools/list_changed on its stdout — the
// transport's own notification stream, no opt-in — and the debounced refresh
// re-lists over the same transport. The client must never send
// subscriptions/listen on a legacy connection: the helper answers that
// method with an "unexpected_listen" sentinel tool, which must never appear.
func TestServer_ToolListRefresh_LegacyEraTransportNotifications(t *testing.T) {
	s := newServer("legacy-refresh")
	s.setRefreshDebounce(25 * time.Millisecond)
	cfg := stdioHelperServerConfig(t, stdioHelperListChanged, 10*time.Second, 10*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.Connect(ctx, cfg); err != nil {
		t.Fatalf("Connect to the legacy-era stdio helper: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.DiscoverTools(ctx); err != nil {
		t.Fatalf("DiscoverTools: %v", err)
	}
	if got := s.ProtocolVersion(); got != "2025-11-25" {
		t.Fatalf("ProtocolVersion() = %q, want the initialize-era %q", got, "2025-11-25")
	}
	if tools := s.Tools(); len(tools) != 1 || tools[0].Name != "echo" {
		t.Fatalf("Tools() after discovery = %+v, want the initial single tool", tools)
	}

	// The helper emitted notifications/tools/list_changed right after the
	// first tools/list response — the legacy-era delivery path. The debounced
	// refresh must re-list and pick up the expanded set.
	waitFor(t, 5*time.Second, "a legacy-era notification never refreshed the tool list",
		func() bool {
			for _, tool := range s.Tools() {
				if tool.Name == "upper" {
					return true
				}
			}
			return false
		})
	if tools := s.Tools(); len(tools) != 2 {
		t.Errorf("Tools() after the refresh = %+v, want the added tool alongside the kept one", tools)
	}
	if !s.IsConnected() {
		t.Error("the refresh tore the legacy connection down; it must stay connected")
	}
	// The sentinel: a legacy-era connection that had sent subscriptions/listen
	// would see the extra tool from the helper's next tools/list.
	for _, tool := range s.Tools() {
		if tool.Name == "unexpected_listen" {
			t.Error("a legacy-era connection sent subscriptions/listen; the method exists only from protocol 2026-07-28")
		}
	}
}

// syncedBuffer is a mutex-guarded byte buffer: the refresh goroutine writes
// log records through the slog handler while the test goroutine polls the
// captured output, and bytes.Buffer alone is not safe for that.
type syncedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestServer_ToolListRefresh_ListErrorIsNonFatal pins the non-fatal
// invariant: a refresh whose re-list fails (here: the endpoint fails
// tools/list with a 500 while every other method keeps working) logs the
// failure, keeps the previously discovered tool list in force, and keeps
// both the connection and the refresh loop alive — the next notification
// re-lists again and lands the change. Closing the server stops the
// refresh: no further tools/list leaves the client afterwards.
func TestServer_ToolListRefresh_ListErrorIsNonFatal(t *testing.T) {
	mcpServer := mcpserver.NewMCPServer("refresh-error", "1.0.0")
	addEchoTool(mcpServer, "echo")
	rec := newMethodRecorder(mcpserver.NewStreamableHTTPServer(mcpServer))
	live := httptest.NewServer(rec)
	t.Cleanup(live.Close)

	s := newServer("refresh-error")
	s.setRefreshDebounce(25 * time.Millisecond)
	// Capture the logger the refresh goroutine emits its non-fatal warning
	// through, so the expected diagnostic is asserted at its source instead
	// of leaking into the test output.
	var logs syncedBuffer
	s.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.Connect(ctx, ServerConfig{Transport: "http", URL: live.URL, Timeout: 10 * time.Second}); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.DiscoverTools(ctx); err != nil {
		t.Fatalf("DiscoverTools: %v", err)
	}

	waitFor(t, 5*time.Second, "the initial discovery never reached the server",
		func() bool { return rec.listCount() >= 1 })
	if !rec.acked(5 * time.Second) {
		t.Fatal("the subscriptions/listen stream never established; the refresh would hear nothing")
	}
	mark := rec.listCount()

	// Break tools/list only, then emit a change notification: the refresh
	// runs, its re-list fails, and the old tool list stays in force.
	rec.setBreakList(true)
	addEchoTool(mcpServer, "upper")
	waitFor(t, 5*time.Second, "the refresh never attempted its re-list against the broken endpoint",
		func() bool { return rec.listCount() > mark })
	if tools := s.Tools(); len(tools) != 1 || tools[0].Name != "echo" {
		t.Errorf("Tools() after a failed refresh = %+v, want the previous list kept in force", tools)
	}
	if !s.IsConnected() {
		t.Fatal("a failed re-list tore the connection down; the failure must be non-fatal")
	}
	if st := s.Status(); st.Unhealthy {
		t.Errorf("a failed re-list marked the server unhealthy: %+v", st)
	}
	// The failure itself is surfaced as a warning — named for the server,
	// attributing the failure, and stating the fallback that took effect.
	waitFor(t, 5*time.Second, "the failed re-list never logged its warning",
		func() bool {
			out := logs.String()
			return strings.Contains(out, `"level":"WARN"`) &&
				strings.Contains(out, "tool-list refresh failed") &&
				strings.Contains(out, "refresh-error") &&
				strings.Contains(out, "status 500")
		})

	// Unbreak the endpoint and emit another change: the loop is still alive,
	// the re-list succeeds and lands the full change (the earlier failure
	// is not replayed as a stale diff — the re-list is authoritative).
	rec.setBreakList(false)
	addEchoTool(mcpServer, "rotate")
	waitFor(t, 5*time.Second, "the refresh loop never recovered after a failed re-list",
		func() bool {
			names := make(map[string]bool)
			for _, tool := range s.Tools() {
				names[tool.Name] = true
			}
			return names["upper"] && names["rotate"] && names["echo"]
		})
	if !s.IsConnected() {
		t.Error("the connection died during the recovered refresh")
	}

	// Stop-on-Close: after the connection closes, no further tools/list may
	// leave the client, no matter how the server's tool set changes.
	afterClose := rec.listCount()
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	addEchoTool(mcpServer, "posthumous")
	time.Sleep(150 * time.Millisecond)
	if got := rec.listCount(); got != afterClose {
		t.Errorf("tools/list calls after Close = %d (was %d at close); the refresh goroutine must stop with the connection", got, afterClose)
	}
}
