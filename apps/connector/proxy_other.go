//go:build !windows

package main

import (
	"net/http"
	"net/url"
)

func systemProxyForRequest(*http.Request) (*url.URL, error) {
	return nil, nil
}
