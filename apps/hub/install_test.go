package main

import (
	"bytes"
	"testing"
)

// Windows PowerShell 5.1 decodes `irm` responses via `charset=utf-8` and keeps a
// leading UTF-8 BOM as U+FEFF, which breaks `[scriptblock]::Create(...)` on line 1.
func TestInstallPowerShellHasNoUTF8BOM(t *testing.T) {
	if bytes.HasPrefix(installConnectorPowerShell, []byte{0xef, 0xbb, 0xbf}) {
		t.Fatal("install-connector.ps1 must not start with a UTF-8 BOM")
	}
	if len(installConnectorPowerShell) == 0 || !bytes.Contains(installConnectorPowerShell, []byte(`msg="connector connected"`)) {
		t.Fatal("install-connector.ps1 must verify startup connectivity from connector.log")
	}
}
