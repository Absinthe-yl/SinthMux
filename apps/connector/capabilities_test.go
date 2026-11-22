package main

import (
	"testing"

	"github.com/sinthmux/sinthmux/pkg/protocol"
)

func TestCapabilitiesFollowPlatformSupport(t *testing.T) {
	caps := capabilities()
	has := func(capability string) bool {
		for _, item := range caps {
			if item == capability {
				return true
			}
		}
		return false
	}
	if !has(protocol.CapabilityFileUpload) || !has("terminal.stream") {
		t.Fatalf("core capabilities missing: %v", caps)
	}
	if got := has(protocol.CapabilityTerminalExport); got != exportHistory {
		t.Fatalf("terminal export advertised=%v, platform support=%v", got, exportHistory)
	}
	if got := has(protocol.CapabilitySessionNotify); got != sessionNotify {
		t.Fatalf("session notify advertised=%v, platform support=%v", got, sessionNotify)
	}
}
