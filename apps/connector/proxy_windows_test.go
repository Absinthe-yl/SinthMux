//go:build windows

package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func unusedLoopbackAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func TestWindowsSystemProxyFallbackDirect(t *testing.T) {
	// Ensure no env proxy interferes.
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("http_proxy", "")
	t.Setenv("https_proxy", "")
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ws" {
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			_ = conn.Close(websocket.StatusNormalClosure, "ok")
			return
		}
		body, _ := io.ReadAll(r.Body)
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)
	serverHostPort := strings.TrimPrefix(server.URL, "http://")

	deadProxy := unusedLoopbackAddr(t)
	origRead := readWindowsProxySettings
	readWindowsProxySettings = func() (bool, string, string, error) {
		return true, deadProxy, "<local>", nil
	}
	t.Cleanup(func() { readWindowsProxySettings = origRead })

	// Route hub.example.test in directTransport to the local httptest server
	// so direct fallback succeeds offline without DNS.
	origDial := directTransport.DialContext
	directTransport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if strings.HasPrefix(addr, "hub.example.test:") {
			addr = serverHostPort
		}
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	t.Cleanup(func() {
		directTransport.DialContext = origDial
		closeHubIdleConnections()
	})

	// 1. Verify proxyForRequest resolves deadProxy for hub.example.test.
	targetURL := "http://hub.example.test:8080/echo"
	u, _ := url.Parse(targetURL)
	gotProxy, err := proxyForRequest(&http.Request{URL: u})
	if err != nil || gotProxy == nil || gotProxy.Host != deadProxy {
		t.Fatalf("proxyForRequest got (%v, %v), want host %s", gotProxy, err, deadProxy)
	}

	// 2. HTTP POST with body should hit deadProxy, fail with proxyconnect, and fall back to direct.
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, targetURL, bytes.NewReader([]byte("hello-fallback")))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := doHubHTTP(req)
	if err != nil {
		t.Fatalf("doHubHTTP failed: %v", err)
	}
	respBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(respBody) != "hello-fallback" {
		t.Fatalf("unexpected body %q", respBody)
	}

	// 3. WebSocket dial should also fall back to direct when system proxy refuses connection.
	wsConn, _, err := dialHubWebSocket(context.Background(), "ws://hub.example.test:8080/ws", nil)
	if err != nil {
		t.Fatalf("dialHubWebSocket failed: %v", err)
	}
	_ = wsConn.CloseNow()

	// 4. Explicit HTTP_PROXY env var must NOT fall back to direct.
	origEnvProxy := envProxy
	envProxy = func(*http.Request) (*url.URL, error) {
		return url.Parse("http://" + deadProxy)
	}
	t.Cleanup(func() { envProxy = origEnvProxy })
	t.Setenv("HTTP_PROXY", "http://"+deadProxy)
	closeHubIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req2, _ := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if _, err := doHubHTTP(req2); err == nil {
		t.Fatal("expected explicit HTTP_PROXY failure without direct fallback")
	}
}
