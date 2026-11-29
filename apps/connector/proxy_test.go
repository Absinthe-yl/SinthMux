package main

import (
	"errors"
	"net/http"
	"net/url"
	"testing"
)

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestParseWindowsProxy(t *testing.T) {
	tests := []struct {
		name     string
		server   string
		override string
		target   string
		want     string
	}{
		{
			name:   "bare host port defaults to http",
			server: "127.0.0.1:7890",
			target: "https://sinthmux.cloud/api/v1/connectors/nonce",
			want:   "http://127.0.0.1:7890",
		},
		{
			name:   "explicit scheme preserved",
			server: "socks5://127.0.0.1:7891",
			target: "wss://sinthmux.cloud/ws/v1/connectors/connect",
			want:   "socks5://127.0.0.1:7891",
		},
		{
			name:   "per-protocol selects https for wss",
			server: "http=127.0.0.1:8001;https=127.0.0.1:8002;socks=127.0.0.1:8003",
			target: "wss://sinthmux.cloud/ws/v1/connectors/connect",
			want:   "http://127.0.0.1:8002",
		},
		{
			name:   "per-protocol falls back to http then socks",
			server: "http=127.0.0.1:8001;socks=127.0.0.1:8003",
			target: "https://sinthmux.cloud/api/v1/connectors/nonce",
			want:   "http://127.0.0.1:8001",
		},
		{
			name:   "per-protocol uses socks when only socks present",
			server: "socks=127.0.0.1:8003",
			target: "https://sinthmux.cloud/api/v1/connectors/nonce",
			want:   "socks5://127.0.0.1:8003",
		},
		{
			name:     "wildcard override matches suffix",
			server:   "127.0.0.1:7890",
			override: "*zhihu.com;*.local;192.168.*;<local>",
			target:   "https://sinthmux.local:8443/health",
			want:     "",
		},
		{
			name:     "wildcard override non-match uses proxy",
			server:   "127.0.0.1:7890",
			override: "*zhihu.com;*.local;192.168.*;<local>",
			target:   "https://sinthmux.cloud/api/v1/connectors/nonce",
			want:     "http://127.0.0.1:7890",
		},
		{
			name:     "local override bypasses single-label host",
			server:   "127.0.0.1:7890",
			override: "<local>",
			target:   "http://hub:8080/health",
			want:     "",
		},
		{
			name:     "local override does not bypass FQDN",
			server:   "127.0.0.1:7890",
			override: "<local>",
			target:   "https://sinthmux.cloud/health",
			want:     "http://127.0.0.1:7890",
		},
		{
			name:   "loopback localhost always bypassed",
			server: "127.0.0.1:7890",
			target: "http://localhost:8090/health",
			want:   "",
		},
		{
			name:   "loopback ipv4 always bypassed",
			server: "127.0.0.1:7890",
			target: "http://127.0.0.1:8090/health",
			want:   "",
		},
		{
			name:   "loopback ipv6 always bypassed",
			server: "127.0.0.1:7890",
			target: "http://[::1]:8090/health",
			want:   "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseWindowsProxy(tc.server, tc.override, mustURL(t, tc.target))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			gotStr := ""
			if got != nil {
				gotStr = got.String()
			}
			if gotStr != tc.want {
				t.Fatalf("got %q, want %q", gotStr, tc.want)
			}
		})
	}
}

func TestProxyForRequestEnvPrecedence(t *testing.T) {
	req := &http.Request{URL: mustURL(t, "https://sinthmux.cloud/api/v1/connectors/nonce")}
	origEnvProxy := envProxy
	envProxy = func(*http.Request) (*url.URL, error) {
		return url.Parse("http://127.0.0.1:9999")
	}
	t.Cleanup(func() { envProxy = origEnvProxy })

	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9999")
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("NO_PROXY", "")
	got, err := proxyForRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.String() != "http://127.0.0.1:9999" {
		t.Fatalf("got %v, want http://127.0.0.1:9999", got)
	}

	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("NO_PROXY", "*")
	got, err = proxyForRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	if got != nil {
		t.Fatalf("expected nil proxy when NO_PROXY=*, got %v", got)
	}
}

func TestIsProxyDialError(t *testing.T) {
	if isProxyDialError(nil) {
		t.Fatal("nil error should not match")
	}
	if isProxyDialError(errors.New("dial tcp 1.2.3.4:443: i/o timeout")) {
		t.Fatal("direct dial error should not match")
	}
	if !isProxyDialError(errors.New("proxyconnect tcp: dial tcp 127.0.0.1:7890: connectex: No connection could be made")) {
		t.Fatal("proxyconnect error should match")
	}
	if !isProxyDialError(errors.New("socks connect tcp 127.0.0.1:7891->example.com:443: dial tcp: connection refused")) {
		t.Fatal("socks connect error should match")
	}
}
