package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/coder/websocket"
)

const (
	hubDialTimeout = 15 * time.Second
	hubHTTPTimeout = 10 * time.Second
)

var (
	hubTransport       = newHubTransport(proxyForRequest)
	directTransport    = newHubTransport(nil)
	envProxy           = http.ProxyFromEnvironment
	noRedirect         = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	httpClient         = &http.Client{Transport: hubTransport, Timeout: hubHTTPTimeout, CheckRedirect: noRedirect}
	directHTTPClient   = &http.Client{Transport: directTransport, Timeout: hubHTTPTimeout, CheckRedirect: noRedirect}
	wsHTTPClient       = &http.Client{Transport: hubTransport}
	directWSHTTPClient = &http.Client{Transport: directTransport}
)

func newHubTransport(proxyFn func(*http.Request) (*url.URL, error)) *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = proxyFn
	t.TLSHandshakeTimeout = 10 * time.Second
	return t
}

func closeHubIdleConnections() {
	httpClient.CloseIdleConnections()
	directHTTPClient.CloseIdleConnections()
}

func hasEnvProxy() bool {
	for _, key := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy"} {
		if strings.TrimSpace(os.Getenv(key)) != "" {
			return true
		}
	}
	return false
}

func proxyForRequest(req *http.Request) (*url.URL, error) {
	if hasEnvProxy() {
		return envProxy(req)
	}
	if strings.TrimSpace(os.Getenv("NO_PROXY")) == "*" || strings.TrimSpace(os.Getenv("no_proxy")) == "*" {
		return nil, nil
	}
	return systemProxyForRequest(req)
}

// parseWindowsProxy resolves Windows Internet Settings ProxyServer/ProxyOverride
// into a proxy URL for reqURL, returning (nil, nil) when bypassed or empty.
func parseWindowsProxy(proxyServer, proxyOverride string, reqURL *url.URL) (*url.URL, error) {
	if reqURL == nil {
		return nil, nil
	}
	proxyServer = strings.TrimSpace(proxyServer)
	if proxyServer == "" {
		return nil, nil
	}
	host := strings.ToLower(reqURL.Hostname())
	if host == "localhost" {
		return nil, nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil, nil
	}
	if windowsProxyBypassed(proxyOverride, strings.ToLower(reqURL.Host), host) {
		return nil, nil
	}

	selected := ""
	if strings.Contains(proxyServer, "=") {
		entries := map[string]string{}
		for _, part := range strings.Split(proxyServer, ";") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			k, v, ok := strings.Cut(part, "=")
			if !ok {
				continue
			}
			k = strings.ToLower(strings.TrimSpace(k))
			v = strings.TrimSpace(v)
			if k != "" && v != "" {
				entries[k] = v
			}
		}
		scheme := strings.ToLower(reqURL.Scheme)
		switch scheme {
		case "wss":
			scheme = "https"
		case "ws":
			scheme = "http"
		}
		var order []string
		if scheme == "https" {
			order = []string{"https", "http", "socks"}
		} else {
			order = []string{"http", "socks"}
		}
		for _, key := range order {
			if addr, ok := entries[key]; ok {
				if key == "socks" && !strings.Contains(addr, "://") {
					selected = "socks5://" + addr
				} else if !strings.Contains(addr, "://") {
					selected = "http://" + addr
				} else {
					selected = addr
				}
				break
			}
		}
	} else {
		selected = proxyServer
		if !strings.Contains(selected, "://") {
			selected = "http://" + selected
		}
	}
	if selected == "" {
		return nil, nil
	}
	parsed, err := url.Parse(selected)
	if err != nil || parsed.Host == "" {
		return nil, nil
	}
	return parsed, nil
}

func windowsProxyBypassed(override, hostPort, host string) bool {
	if strings.TrimSpace(override) == "" {
		return false
	}
	for _, rule := range strings.Split(override, ";") {
		rule = strings.TrimSpace(rule)
		if rule == "" {
			continue
		}
		if strings.EqualFold(rule, "<local>") {
			if net.ParseIP(host) == nil && !strings.Contains(host, ".") {
				return true
			}
			continue
		}
		lower := strings.ToLower(rule)
		lower = strings.TrimPrefix(lower, "http://")
		lower = strings.TrimPrefix(lower, "https://")
		target := host
		if strings.Contains(lower, ":") {
			target = hostPort
		}
		if wildcardMatch(lower, target) {
			return true
		}
	}
	return false
}

// wildcardMatch matches pattern containing '*' and '?' against value in O(N*M) worst case, O(N) typical.
func wildcardMatch(pattern, value string) bool {
	pi, vi := 0, 0
	starIdx, matchIdx := -1, 0
	for vi < len(value) {
		if pi < len(pattern) && (pattern[pi] == '?' || pattern[pi] == value[vi]) {
			pi++
			vi++
		} else if pi < len(pattern) && pattern[pi] == '*' {
			starIdx = pi
			matchIdx = vi
			pi++
		} else if starIdx != -1 {
			pi = starIdx + 1
			matchIdx++
			vi = matchIdx
		} else {
			return false
		}
	}
	for pi < len(pattern) && pattern[pi] == '*' {
		pi++
	}
	return pi == len(pattern)
}

func isProxyDialError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "proxyconnect") || strings.Contains(msg, "socks connect")
}

func shouldFallbackDirect(target *url.URL, err error) bool {
	if hasEnvProxy() || target == nil || !isProxyDialError(err) {
		return false
	}
	proxyURL, proxyErr := systemProxyForRequest(&http.Request{URL: target})
	return proxyErr == nil && proxyURL != nil
}

func doHubHTTP(req *http.Request) (*http.Response, error) {
	resp, err := httpClient.Do(req)
	if err != nil && shouldFallbackDirect(req.URL, err) && (req.Body == nil || req.GetBody != nil) {
		retry := req.Clone(req.Context())
		if req.GetBody != nil {
			body, bodyErr := req.GetBody()
			if bodyErr != nil {
				return nil, err
			}
			retry.Body = body
		}
		return directHTTPClient.Do(retry)
	}
	return resp, err
}

func dialHubWebSocket(ctx context.Context, hubURL string, headers http.Header) (*websocket.Conn, *http.Response, error) {
	dialCtx, cancel := context.WithTimeout(ctx, hubDialTimeout)
	defer cancel()
	conn, resp, err := websocket.Dial(dialCtx, hubURL, &websocket.DialOptions{HTTPHeader: headers, HTTPClient: wsHTTPClient})
	if err != nil && !errors.Is(ctx.Err(), context.Canceled) {
		parsed, parseErr := url.Parse(hubURL)
		if parseErr == nil {
			switch strings.ToLower(parsed.Scheme) {
			case "wss":
				parsed.Scheme = "https"
			case "ws":
				parsed.Scheme = "http"
			}
			if shouldFallbackDirect(parsed, err) {
				directCtx, cancelDirect := context.WithTimeout(ctx, hubDialTimeout)
				defer cancelDirect()
				return websocket.Dial(directCtx, hubURL, &websocket.DialOptions{HTTPHeader: headers, HTTPClient: directWSHTTPClient})
			}
		}
	}
	return conn, resp, err
}
