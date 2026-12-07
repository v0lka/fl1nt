package builtins

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/v0lka/fl1nt/proxy"
)

func TestWebFetchTool_ConfiguredLoopbackSOCKS5PinsDestination(t *testing.T) {
	const (
		timeout    = 3 * time.Second
		originName = "origin.example.invalid"
		originPort = 8080
		authority  = originName + ":8080"
		path       = "/pinned"
		body       = "served inside the SOCKS5 tunnel"
	)
	publicIP := net.IPv4(93, 184, 216, 34)
	var lc net.ListenConfig
	listener, err := lc.Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for SOCKS5: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			done <- fmt.Errorf("accept SOCKS5 connection: %w", err)
			return
		}
		defer func() { _ = conn.Close() }()
		if err := conn.SetDeadline(time.Now().Add(timeout)); err != nil {
			done <- fmt.Errorf("set SOCKS5 fixture deadline: %w", err)
			return
		}
		done <- checkWebFetchSOCKS5Exchange(conn, publicIP, originPort, authority, path, body)
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		if err := <-done; err != nil {
			t.Errorf("SOCKS5 fixture: %v", err)
		}
	})

	client, err := proxy.BuildClient(proxy.Config{
		Enabled: true,
		URL:     "socks5://" + listener.Addr().String(),
	}, timeout, nil)
	if err != nil {
		t.Fatalf("BuildClient: %v", err)
	}
	tool := NewWebFetchToolWithClient(WebFetchLimits{Timeout: timeout}, client)
	guard, ok := tool.client.Transport.(*webFetchProxyTransport)
	if !ok {
		t.Fatalf("web_fetch transport = %T, want *webFetchProxyTransport", tool.client.Transport)
	}
	t.Cleanup(guard.CloseIdleConnections)
	guard.lookupIP = func(_ context.Context, host string) ([]net.IPAddr, error) {
		if host != originName {
			return nil, fmt.Errorf("lookup host = %q, want %q", host, originName)
		}
		return []net.IPAddr{{IP: publicIP}}, nil
	}

	result, err := tool.Execute(t.Context(), []byte(`{"url":"http://`+authority+path+`"}`))
	if err != nil || result.IsError || !strings.Contains(result.Content, body) {
		t.Fatalf("web_fetch = %q (IsError=%t, err=%v), want success containing %q", result.Content, result.IsError, err, body)
	}
}

func TestWebFetchTool_LiteralSOCKS5Cancellation(t *testing.T) {
	var lc net.ListenConfig
	listener, err := lc.Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	started := make(chan struct{})
	peerDone := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			peerDone <- err
			return
		}
		defer func() { _ = conn.Close() }()
		if err := conn.SetDeadline(time.Now().Add(4 * time.Second)); err != nil {
			peerDone <- err
			return
		}
		if _, err := io.CopyN(io.Discard, conn, 3); err != nil { // SOCKS5 greeting
			peerDone <- err
			return
		}
		close(started)
		_, err = io.Copy(io.Discard, conn)
		peerDone <- err
	}()
	client, err := proxy.BuildClient(proxy.Config{Enabled: true, URL: "socks5://" + listener.Addr().String()}, 8*time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	tool := NewWebFetchToolWithClient(WebFetchLimits{Retries: 1}, client)
	defer tool.client.CloseIdleConnections()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, _, err := tool.fetchPage(ctx, "http://93.184.216.34/")
		result <- err
	}()
	select {
	case <-started:
	case err := <-result:
		t.Fatalf("fetch ended before SOCKS5 negotiation: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("proxy did not start SOCKS5 negotiation")
	}
	cancel()
	select {
	case err := <-peerDone:
		if err != nil {
			t.Fatalf("proxy did not observe a clean close: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("proxy socket still open after request cancellation")
	}
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("fetch error = %v; want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("fetch did not return after cancellation")
	}
}

// checkWebFetchSOCKS5Exchange acts as both proxy and origin; it never dials the target.
func checkWebFetchSOCKS5Exchange(conn net.Conn, wantIP net.IP, wantPort uint16, wantHost, wantPath, body string) error {
	var greeting [3]byte
	if _, err := io.ReadFull(conn, greeting[:]); err != nil {
		return fmt.Errorf("read SOCKS5 greeting: %w", err)
	}
	if want := [3]byte{5, 1, 0}; greeting != want {
		return fmt.Errorf("SOCKS5 greeting = %v, want %v", greeting, want)
	}
	if _, err := conn.Write([]byte{5, 0}); err != nil {
		return fmt.Errorf("write SOCKS5 method selection: %w", err)
	}

	var header [4]byte
	if _, err := io.ReadFull(conn, header[:]); err != nil {
		return fmt.Errorf("read SOCKS5 CONNECT header: %w", err)
	}
	if want := [4]byte{5, 1, 0, 1}; header != want {
		return fmt.Errorf("SOCKS5 CONNECT header = %v, want %v (IPv4 literal)", header, want)
	}
	var target [6]byte
	if _, err := io.ReadFull(conn, target[:]); err != nil {
		return fmt.Errorf("read SOCKS5 CONNECT target: %w", err)
	}
	ip, port := net.IP(target[:4]), binary.BigEndian.Uint16(target[4:])
	if !ip.Equal(wantIP) || port != wantPort {
		return fmt.Errorf("SOCKS5 CONNECT target = %s:%d, want %s:%d", ip, port, wantIP, wantPort)
	}
	if _, err := conn.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 0}); err != nil {
		return fmt.Errorf("write SOCKS5 CONNECT success: %w", err)
	}

	req, err := http.ReadRequest(bufio.NewReader(io.LimitReader(conn, 8<<10)))
	if err != nil {
		return fmt.Errorf("read tunneled HTTP request: %w", err)
	}
	if req.Method != http.MethodGet || req.RequestURI != wantPath || req.Host != wantHost {
		return fmt.Errorf("tunneled request = %s %q with Host %q, want GET %q with Host %q", req.Method, req.RequestURI, req.Host, wantPath, wantHost)
	}
	if _, err := fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body); err != nil {
		return fmt.Errorf("write tunneled HTTP response: %w", err)
	}
	return nil
}
