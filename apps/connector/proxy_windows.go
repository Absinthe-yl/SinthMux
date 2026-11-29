//go:build windows

package main

import (
	"net/http"
	"net/url"

	"golang.org/x/sys/windows/registry"
)

var readWindowsProxySettings = readWindowsProxyFromRegistry

func readWindowsProxyFromRegistry() (enabled bool, server, override string, err error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Internet Settings`, registry.QUERY_VALUE)
	if err != nil {
		return false, "", "", err
	}
	defer key.Close()

	enableVal, _, err := key.GetIntegerValue("ProxyEnable")
	if err != nil || enableVal == 0 {
		return false, "", "", nil
	}
	server, _, err = key.GetStringValue("ProxyServer")
	if err != nil || server == "" {
		return false, "", "", nil
	}
	override, _, _ = key.GetStringValue("ProxyOverride")
	return true, server, override, nil
}

func systemProxyForRequest(req *http.Request) (*url.URL, error) {
	enabled, server, override, err := readWindowsProxySettings()
	if err != nil || !enabled {
		return nil, nil
	}
	return parseWindowsProxy(server, override, req.URL)
}
