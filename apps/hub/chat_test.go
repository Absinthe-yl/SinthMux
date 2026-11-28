package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/go-chi/chi/v5"
	"github.com/sinthmux/sinthmux/internal/devices"
	"github.com/sinthmux/sinthmux/internal/relay"
	"github.com/sinthmux/sinthmux/pkg/protocol"
)

func TestHubChatEndpointsAndReadOnlyStream(t *testing.T) {
	registry := devices.NewRegistry()
	manager := relay.NewManager()
	terminalAPI := relay.NewTerminalHandler(manager)
	chatAPI := chatHandler{manager: manager, registry: registry}

	r := chi.NewRouter()
	r.Get("/api/v1/devices/{deviceId}/sessions/{sessionName}/chat/probe", chatAPI.probe)
	r.Get("/api/v1/devices/{deviceId}/sessions/{sessionName}/chat/history", chatAPI.history)
	r.Post("/api/v1/devices/{deviceId}/sessions/{sessionName}/chat/ticket", func(w http.ResponseWriter, req *http.Request) {
		deviceID := chi.URLParam(req, "deviceId")
		if !chatAPI.requireCapability(w, deviceID) {
			return
		}
		ticket, err := terminalAPI.IssueChatWithGrant(deviceID, chi.URLParam(req, "sessionName"), relay.TerminalGrant{ReadOnly: true})
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"ticket": ticket})
	})
	r.Handle("/ws/v1/chat", terminalAPI)
	r.Handle("/ws/v1/connectors/connect", relay.ConnectorHandler{Registry: registry, Manager: manager, DevToken: "dev-token"})

	srv := httptest.NewServer(r)
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/v1/connectors/connect"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Connect mock connector advertising agent.chat.v1.
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer dev-token"}},
	})
	if err != nil {
		t.Fatalf("connector dial: %v", err)
	}
	defer conn.CloseNow()

	hello, _ := json.Marshal(protocol.Envelope{
		Version: protocol.Version,
		Type:    protocol.MessageConnectorHello,
		Hello: &protocol.ConnectorHello{
			DeviceID:     "dev-chat-1",
			Name:         "test-mac",
			Platform:     "darwin",
			Capabilities: []string{protocol.CapabilityAgentChat},
		},
	})
	if err := conn.Write(ctx, websocket.MessageText, hello); err != nil {
		t.Fatal(err)
	}
	// Read hub.ack
	if _, _, err := conn.Read(ctx); err != nil {
		t.Fatal(err)
	}

	// Mock connector responder loop.
	go func() {
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var env protocol.Envelope
			if json.Unmarshal(data, &env) != nil {
				continue
			}
			switch env.Type {
			case protocol.MessageRPCRequest:
				resp := protocol.Envelope{
					Version:   protocol.Version,
					Type:      protocol.MessageRPCResponse,
					RequestID: env.RequestID,
					Response: &protocol.RPCResponse{
						OK: true,
						Chat: &protocol.ChatResult{
							Available: true,
							AgentKind: "claude",
							SessionID: "sess-1",
							Events:    []protocol.ChatEvent{{Seq: 1, Kind: "assistant", Role: "assistant", Text: "你好"}},
						},
					},
				}
				b, _ := json.Marshal(resp)
				_ = conn.Write(ctx, websocket.MessageText, b)
			case protocol.MessageStreamOpen:
				if env.StreamOpen != nil && env.StreamOpen.Kind == protocol.StreamKindChat {
					batch, _ := json.Marshal(protocol.ChatEventBatch{
						AgentKind: "claude",
						Events:    []protocol.ChatEvent{{Seq: 2, Kind: "assistant", Role: "assistant", Text: "实时增量消息"}},
					})
					msg, _ := json.Marshal(protocol.Envelope{
						Version:    protocol.Version,
						Type:       protocol.MessageStreamData,
						StreamData: &protocol.StreamData{StreamID: env.StreamOpen.StreamID, Data: batch},
					})
					_ = conn.Write(ctx, websocket.MessageText, msg)
				}
			}
		}
	}()

	// 1. Probe
	resp, err := http.Get(srv.URL + "/api/v1/devices/dev-chat-1/sessions/work/chat/probe")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("probe failed: err=%v status=%v", err, resp)
	}
	var probe protocol.ChatResult
	_ = json.NewDecoder(resp.Body).Decode(&probe)
	resp.Body.Close()
	if !probe.Available || probe.AgentKind != "claude" {
		t.Fatalf("unexpected probe: %+v", probe)
	}

	// 2. Ticket + live WS chat stream
	ticketResp, err := http.Post(srv.URL+"/api/v1/devices/dev-chat-1/sessions/work/chat/ticket", "application/json", nil)
	if err != nil || ticketResp.StatusCode != 200 {
		t.Fatalf("chat ticket failed: %v", err)
	}
	var tb struct{ Ticket string }
	_ = json.NewDecoder(ticketResp.Body).Decode(&tb)
	ticketResp.Body.Close()

	chatWSURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/v1/chat"
	browserConn, _, err := websocket.Dial(ctx, chatWSURL, &websocket.DialOptions{
		Subprotocols: []string{"sinthmux.v1", "sinthmux.ticket." + tb.Ticket},
	})
	if err != nil {
		t.Fatalf("chat ws dial: %v", err)
	}
	defer browserConn.CloseNow()

	mt, payload, err := browserConn.Read(ctx)
	if err != nil || mt != websocket.MessageText {
		t.Fatalf("expected text chat batch frame, got mt=%v err=%v", mt, err)
	}
	var batch protocol.ChatEventBatch
	if err := json.Unmarshal(payload, &batch); err != nil || len(batch.Events) != 1 || batch.Events[0].Text != "实时增量消息" {
		t.Fatalf("unexpected batch: %s", string(payload))
	}
}
