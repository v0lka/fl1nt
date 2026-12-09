package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"
)

// The protocol-era tests pin the ServerStatus.ProtocolVersion seam (Layer 2):
// the revision negotiated during Initialize decides the wire era, and every
// raw tools/list request must carry it (in _meta and the Mcp-Method header)
// once the stateless core (2026-07-28) is in effect — while initialize-era
// servers keep the pre-upgrade, undecorated wire form.

// TestServer_ProtocolVersion_ModernEra connects to an mcp-go server of the
// current generation (it answers server/discover), discovers its tools, and
// asserts the negotiated revision surfaces as "2026-07-28" — the literal, not
// mcp.LATEST_PROTOCOL_VERSION, so a future SDK bump that redefines the
// constant cannot mask a regression in what actually lands on the wire.
// Discovery succeeding at all doubles as the modern wire proof: the server
// rejects an undecorated tools/list ("missing or invalid _meta field ...")
// and validates the Mcp-Method header, so the decoration must be in place.
func TestServer_ProtocolVersion_ModernEra(t *testing.T) {
	mcpServer := mcpserver.NewMCPServer("modern-era-server", "1.0.0")
	mcpServer.AddTool(mcp.NewTool("echo", mcp.WithDescription("echo tool")),
		func(_ context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return mcp.NewToolResultText("ok"), nil
		})
	live := httptest.NewServer(mcpserver.NewStreamableHTTPServer(mcpServer))
	t.Cleanup(live.Close)

	s := newServer("modern")
	if err := s.Connect(context.Background(), ServerConfig{Transport: "http", URL: live.URL}); err != nil {
		t.Fatalf("Connect to a modern-era server: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	if err := s.DiscoverTools(context.Background()); err != nil {
		t.Fatalf("DiscoverTools against a modern-era server: %v", err)
	}

	if got := s.Status().ProtocolVersion; got != "2026-07-28" {
		t.Errorf("ServerStatus.ProtocolVersion = %q, want %q", got, "2026-07-28")
	}
	if got := s.ProtocolVersion(); got != "2026-07-28" {
		t.Errorf("ProtocolVersion() = %q, want %q", got, "2026-07-28")
	}
	tools := s.Tools()
	if len(tools) != 1 || tools[0].Name != "echo" {
		t.Errorf("unexpected discovered tools: %+v", tools)
	}

	// Closing clears the negotiated revision alongside the connection, so a
	// disconnected server never reports a stale era.
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := s.ProtocolVersion(); got != "" {
		t.Errorf("ProtocolVersion() after Close = %q, want empty", got)
	}
}

// legacyShapedToolsListJSON is the tools/list page a pre-2026 server returns:
// a plain tools array with no resultType and no caching hints.
const legacyShapedToolsListJSON = `{"tools":[{"name":"legacy_echo","description":"echoes its argument","inputSchema":{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}}]}`

// legacyShapedServer is a hand-rolled JSON-RPC endpoint that predates the
// stateless core: it answers the classic initialize/initialized handshake and
// tools/list, and rejects server/discover with method-not-found exactly like
// every server built before 2026-07-28. mcp-go's own current-generation servers
// cannot play this role — they answer server/discover — so the legacy era is
// only reachable through a server of this shape.
//
// lastList records the last tools/list request body and headers, so the test
// can pin the undecorated legacy wire form.
func legacyShapedServer(t *testing.T) (*httptest.Server, *lastListCapture) {
	t.Helper()
	capture := &lastListCapture{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.Unmarshal(body, &msg); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		// Notifications (no id) get the bare 202 the streamable transport
		// accepts — the initialized notification needs exactly that.
		if len(msg.ID) == 0 || string(msg.ID) == "null" {
			w.WriteHeader(http.StatusAccepted)
			return
		}

		id := string(msg.ID)
		switch msg.Method {
		case "initialize":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w,
				`{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-11-25","capabilities":{},"serverInfo":{"name":"legacy-shaped","version":"1.0.0"}}}`,
				id)
		case "tools/list":
			capture.record(body, r.Header)
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, id, legacyShapedToolsListJSON)
		default:
			// server/discover included: unknown methods are refused with
			// method-not-found, which is how the client recognizes the
			// legacy era and falls back to the initialize handshake.
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32601,"message":"method not found"}}`, id)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, capture
}

// lastListCapture records the last tools/list request seen by the legacy
// server. Guarded by its own mutex because the transport's reader goroutine
// serves the POST, not the test goroutine.
type lastListCapture struct {
	mu     sync.Mutex
	body   []byte
	header http.Header
}

func (c *lastListCapture) record(body []byte, header http.Header) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.body = body
	c.header = header.Clone()
}

func (c *lastListCapture) snapshot() ([]byte, http.Header) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.body, c.header
}

// TestServer_ProtocolVersion_LegacyEra connects to a legacy-shaped server and
// asserts the initialize-era behavior is preserved end to end: the handshake
// negotiates "2025-11-25", discovery lists the server's tools over the
// undecorated wire form (no _meta, no Mcp-Method header), and the negotiated
// revision surfaces through both Status() and ProtocolVersion().
func TestServer_ProtocolVersion_LegacyEra(t *testing.T) {
	srv, capture := legacyShapedServer(t)

	s := newServer("legacy")
	if err := s.Connect(context.Background(), ServerConfig{Transport: "http", URL: srv.URL}); err != nil {
		t.Fatalf("Connect to a legacy-shaped server: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	if err := s.DiscoverTools(context.Background()); err != nil {
		t.Fatalf("DiscoverTools against a legacy-shaped server: %v", err)
	}

	if got := s.Status().ProtocolVersion; got != "2025-11-25" {
		t.Errorf("ServerStatus.ProtocolVersion = %q, want %q", got, "2025-11-25")
	}
	if got := s.ProtocolVersion(); got != "2025-11-25" {
		t.Errorf("ProtocolVersion() = %q, want %q", got, "2025-11-25")
	}
	tools := s.Tools()
	if len(tools) != 1 || tools[0].Name != "legacy_echo" {
		t.Errorf("unexpected discovered tools: %+v", tools)
	}
	if schema := string(tools[0].InputSchema); !strings.Contains(schema, `"required"`) {
		t.Errorf("inputSchema = %s, want the server-sent schema preserved verbatim", schema)
	}

	body, header := capture.snapshot()
	if body == nil {
		t.Fatal("the legacy server never received a tools/list request")
	}
	if strings.Contains(string(body), "_meta") {
		t.Errorf("legacy tools/list request body = %s: must stay undecorated (no _meta)", body)
	}
	if header.Get("Mcp-Method") != "" {
		t.Errorf("legacy tools/list request carries Mcp-Method %q: the header exists only from 2026-07-28", header.Get("Mcp-Method"))
	}
}

// TestServer_ProtocolVersion_ReconnectReset pins the Connect-level reset: a
// new connection attempt on a reused Server object never inherits the previous
// connection's era. A host running its own reconnect loop calls Connect on an
// already-used Server; when the attempt fails, the reset has already dropped
// the old revision, so the failure leaves "" instead of a stale era (without
// the reset, the HTTP failure path kept the previous connection's revision
// while the stdio path cleared it).
func TestServer_ProtocolVersion_ReconnectReset(t *testing.T) {
	srv, _ := legacyShapedServer(t)

	s := newServer("reuse")
	if err := s.Connect(context.Background(), ServerConfig{Transport: "http", URL: srv.URL}); err != nil {
		t.Fatalf("Connect to a legacy-shaped server: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if got := s.ProtocolVersion(); got != "2025-11-25" {
		t.Fatalf("ProtocolVersion() after the first connect = %q, want %q", got, "2025-11-25")
	}

	// A refused endpoint fails the reconnect after the reset has run.
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	dead.Close()
	if err := s.Connect(context.Background(), ServerConfig{Transport: "http", URL: dead.URL}); err == nil {
		t.Fatal("Connect to a refused endpoint = nil error, want failure")
	}
	if got := s.ProtocolVersion(); got != "" {
		t.Errorf("ProtocolVersion() after a failed reconnect = %q, want empty", got)
	}
}

// TestDecorateModernListTools pins the helper's two contracts directly: legacy
// revisions leave the request untouched, modern revisions fill the required
// _meta pair and mirror the wire method into Mcp-Method.
func TestDecorateModernListTools(t *testing.T) {
	params := mcp.PaginatedParams{Cursor: "page-2"}
	header, err := decorateModernListTools("2025-11-25", &params)
	if err != nil {
		t.Fatalf("decorateModernListTools(legacy) error = %v, want nil", err)
	}
	if header != nil {
		t.Errorf("decorateModernListTools(legacy) header = %v, want nil", header)
	}
	if params.Meta != nil {
		t.Errorf("decorateModernListTools(legacy) must not touch params.Meta, got %v", params.Meta)
	}

	params = mcp.PaginatedParams{Cursor: "page-2"}
	header, err = decorateModernListTools("2026-07-28", &params)
	if err != nil {
		t.Fatalf("decorateModernListTools(modern) error = %v, want nil", err)
	}
	if header == nil {
		t.Fatal("decorateModernListTools(modern) header = nil, want Mcp-Method")
	}
	if got := header.Get("Mcp-Method"); got != "tools/list" {
		t.Errorf("Mcp-Method = %q, want %q", got, "tools/list")
	}
	if params.Meta == nil {
		t.Fatal("decorateModernListTools(modern) left params.Meta nil")
	}
	if got := params.Meta.ProtocolVersion(); got != "2026-07-28" {
		t.Errorf("_meta protocolVersion = %q, want %q", got, "2026-07-28")
	}
	if params.Meta.ClientCapabilities() == nil {
		t.Error("_meta clientCapabilities = nil: an explicit empty declaration is required on every modern request")
	}
}

// TestServer_CallTool_InputRequiredWithoutElicitationHandler covers the
// best-effort contract for a modern server whose tool returns an
// input_required result while this host declares (and handles) no elicitation:
// the call must fail with a clean, attributable error — never a panic, a
// silent partial result, or a hang (the per-call bound already caps the
// latter; reaching the assertion promptly is part of the pass condition).
func TestServer_CallTool_InputRequiredWithoutElicitationHandler(t *testing.T) {
	mcpServer := mcpserver.NewMCPServer("input-required-server", "1.0.0")
	mcpServer.AddTool(mcp.NewTool("ask_path", mcp.WithDescription("asks for a path")),
		func(_ context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			result := mcp.NewToolResultText("path required")
			result.SetResultType(mcp.ResultTypeInputRequired)
			result.InputRequests = mcp.InputRequests{
				"q1": mcp.NewElicitationInputRequest(mcp.ElicitationParams{
					Message: "Which path should the tool read?",
					RequestedSchema: map[string]any{
						"type": "object",
						"properties": map[string]any{
							"path": map[string]any{"type": "string"},
						},
					},
				}),
			}
			result.RequestState = "ask-1"
			return result, nil
		})
	live := httptest.NewServer(mcpserver.NewStreamableHTTPServer(mcpServer))
	t.Cleanup(live.Close)

	s := newServer("input-required")
	if err := s.Connect(context.Background(), ServerConfig{Transport: "http", URL: live.URL}); err != nil {
		t.Fatalf("Connect to an input_required server: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.DiscoverTools(context.Background()); err != nil {
		t.Fatalf("DiscoverTools: %v", err)
	}

	_, err := s.CallTool(context.Background(), "ask_path", nil)
	if err == nil {
		t.Fatal("CallTool on an unhandled input_required result = nil error, want a clean error")
	}
	if !strings.Contains(err.Error(), "no elicitation handler configured") {
		t.Errorf("CallTool error = %v, want it to attribute the failure to the missing elicitation handler", err)
	}

	// A failed call is not a timeout: it must not feed the unhealthy streak.
	if st := s.Status(); st.Unhealthy {
		t.Errorf("an unhandled input_required result marked the server unhealthy: %+v", st)
	}
}

// TestGateway_Status_ProtocolVersion_ModernEra pins the Layer 2 seam through
// the gateway: ServerStatus.ProtocolVersion is filled from the live
// connection, and GetServer hands callers the same revision through the
// accessor.
func TestGateway_Status_ProtocolVersion_ModernEra(t *testing.T) {
	mcpServer := mcpserver.NewMCPServer("gateway-modern-server", "1.0.0")
	mcpServer.AddTool(mcp.NewTool("echo", mcp.WithDescription("echo tool")),
		func(_ context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return mcp.NewToolResultText("ok"), nil
		})
	live := httptest.NewServer(mcpserver.NewStreamableHTTPServer(mcpServer))
	t.Cleanup(live.Close)

	gateway := newGateway()
	t.Cleanup(func() { _ = gateway.Stop() })

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := gateway.Start(ctx, map[string]ServerConfig{
		"modern": {Transport: "http", URL: live.URL},
	}); err != nil {
		t.Fatalf("gateway.Start: %v", err)
	}

	statuses := gateway.Status()
	if len(statuses) != 1 {
		t.Fatalf("gateway.Status() returned %d entries, want 1", len(statuses))
	}
	if got := statuses[0].ProtocolVersion; got != "2026-07-28" {
		t.Errorf("ServerStatus.ProtocolVersion = %q, want %q", got, "2026-07-28")
	}
	srv := gateway.GetServer("modern")
	if srv == nil {
		t.Fatal("gateway.GetServer(\"modern\") = nil, want the live server")
	}
	if got := srv.ProtocolVersion(); got != "2026-07-28" {
		t.Errorf("GetServer(\"modern\").ProtocolVersion() = %q, want %q", got, "2026-07-28")
	}
}
