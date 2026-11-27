package devices

import (
	"testing"

	"github.com/sinthmux/sinthmux/pkg/protocol"
)

func TestRegistryLifecycle(t *testing.T) {
	registry := NewRegistry()
	registry.Connect(protocol.ConnectorHello{DeviceID: "laptop", Name: "Laptop"})
	registry.Touch("laptop")
	if got := registry.OnlineCount(); got != 1 {
		t.Fatalf("onlineCount=%d want 1", got)
	}
	registry.Disconnect("laptop")
	if got := registry.OnlineCount(); got != 0 {
		t.Fatalf("onlineCount after disconnect=%d want 0", got)
	}

	devices := registry.List()
	if len(devices) != 1 || devices[0].Status != "offline" {
		t.Fatalf("unexpected devices: %#v", devices)
	}
}
