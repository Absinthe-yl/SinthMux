package relay

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/coder/websocket"
	"github.com/sinthmux/sinthmux/internal/devices"
	"github.com/sinthmux/sinthmux/pkg/protocol"
)

type ConnectorHandler struct {
	Registry *devices.Registry
	Manager  *Manager
	DevToken string
	// AuthenticateDevice returns the device ID proven by the request credential.
	AuthenticateDevice func(*http.Request) (string, bool)
	// ConfirmDevice rechecks that the device is still active right before hello
	// registration, preventing a revocation during the WebSocket handshake from
	// leaving a revoked connector online.
	ConfirmDevice func(context.Context, string) bool
	// IdleTimeout closes a connector that sent nothing for this long; 0 means
	// 45 seconds. Connectors send a heartbeat every 15 seconds, so silence means
	// the path is dead even if TCP has not noticed (NAT mapping lost, cable
	// pulled), and the device must not stay listed as online.
	IdleTimeout time.Duration
	// PingInterval probes connector liveliness with WebSocket pings. When 0 and
	// IdleTimeout <= 0, it defaults to 15s; when < 0 or when a custom IdleTimeout
	// is set with PingInterval == 0, active pings are disabled.
	PingInterval time.Duration
	PingTimeout  time.Duration
}

const (
	defaultConnectorIdleTimeout  = 45 * time.Second
	defaultConnectorPingInterval = 15 * time.Second
	defaultConnectorPingTimeout  = 8 * time.Second
)

func (h ConnectorHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	authorizedID := ""
	if h.AuthenticateDevice != nil {
		var ok bool
		if authorizedID, ok = h.AuthenticateDevice(r); !ok || authorizedID == "" {
			http.Error(w, "invalid device credential", http.StatusUnauthorized)
			return
		}
	} else if r.Header.Get("Authorization") != "Bearer "+h.DevToken {
		http.Error(w, "invalid development token", http.StatusUnauthorized)
		return
	}

	connection, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: []string{"localhost:*", "127.0.0.1:*"}})
	if err != nil {
		return
	}
	defer connection.CloseNow()
	connection.SetReadLimit(64 << 10)

	ctx := r.Context()
	var deviceID string
	var connector *connectorConnection
	var pingCancel context.CancelFunc
	var pingDone chan struct{}
	defer func() {
		if pingCancel != nil {
			pingCancel()
			<-pingDone
		}
		if connector != nil {
			h.Manager.UnregisterWith(deviceID, connector, func() {
				h.Registry.Disconnect(deviceID)
			})
		}
	}()

	idle := h.IdleTimeout
	if idle <= 0 {
		idle = defaultConnectorIdleTimeout
	}
	pingInterval := h.PingInterval
	if pingInterval == 0 && h.IdleTimeout <= 0 {
		pingInterval = defaultConnectorPingInterval
	}
	pingTimeout := h.PingTimeout
	if pingTimeout <= 0 {
		pingTimeout = defaultConnectorPingTimeout
	}
	for {
		// A read that times out closes the WebSocket, which is what we want.
		readCtx, cancel := context.WithTimeout(ctx, idle)
		messageType, payload, err := connection.Read(readCtx)
		cancel()
		if err != nil {
			return
		}
		if messageType != websocket.MessageText {
			continue
		}

		var envelope protocol.Envelope
		if err := json.Unmarshal(payload, &envelope); err != nil {
			_ = writeEnvelope(ctx, connection, protocol.Envelope{Version: protocol.Version, Type: protocol.MessageError, Error: &protocol.Error{Code: "invalid_message", Message: err.Error()}})
			continue
		}

		switch envelope.Type {
		case protocol.MessageConnectorHello:
			if connector != nil || envelope.Version != protocol.Version || envelope.Hello == nil || envelope.Hello.DeviceID == "" || (authorizedID != "" && envelope.Hello.DeviceID != authorizedID) {
				_ = writeEnvelope(ctx, connection, protocol.Envelope{Version: protocol.Version, Type: protocol.MessageError, Error: &protocol.Error{Code: "invalid_hello", Message: "deviceId is required"}})
				return
			}
			deviceID = envelope.Hello.DeviceID
			revokedSeq := h.Manager.RevokeSeq(deviceID)
			if h.ConfirmDevice != nil && !h.ConfirmDevice(ctx, deviceID) {
				_ = writeEnvelope(ctx, connection, protocol.Envelope{Version: protocol.Version, Type: protocol.MessageError, Error: &protocol.Error{Code: "device_revoked", Message: "device is no longer active"}})
				return
			}
			hello := *envelope.Hello
			connector = h.Manager.RegisterIfNotRevoked(deviceID, connection, revokedSeq, func() {
				h.Registry.Connect(hello)
			})
			if connector == nil {
				_ = writeEnvelope(ctx, connection, protocol.Envelope{Version: protocol.Version, Type: protocol.MessageError, Error: &protocol.Error{Code: "device_revoked", Message: "device is no longer active"}})
				return
			}
			_ = connector.send(ctx, protocol.Envelope{Version: protocol.Version, Type: protocol.MessageAck, Ack: &protocol.Ack{Message: "connector registered"}})
			if pingInterval > 0 {
				var pingCtx context.Context
				pingCtx, pingCancel = context.WithCancel(ctx)
				pingDone = make(chan struct{})
				go func() {
					defer close(pingDone)
					pingConnector(pingCtx, connection, pingInterval, pingTimeout)
				}()
			}
		case protocol.MessageHeartbeat:
			if connector != nil && envelope.Heartbeat != nil && envelope.Heartbeat.DeviceID == deviceID {
				h.Registry.Touch(deviceID)
			}
		case protocol.MessageRPCResponse:
			if connector == nil || envelope.RequestID == "" {
				continue
			}
			if envelope.Version != protocol.Version || envelope.Response == nil || (envelope.Response.OK && envelope.Response.Error != "") || (!envelope.Response.OK && envelope.Response.Error == "") {
				connector.finish(envelope.RequestID, rpcResult{err: ErrInvalidResponse})
				continue
			}
			connector.finish(envelope.RequestID, rpcResult{response: envelope.Response})
		case protocol.MessageNotifications:
			if connector != nil && envelope.Version == protocol.Version && envelope.Notifications != nil {
				h.Registry.SetNotifications(deviceID, envelope.Notifications.Items)
			}
		case protocol.MessageStreamData, protocol.MessageStreamClose:
			if connector != nil && envelope.Version == protocol.Version {
				connector.streamEvent(envelope)
			}
		default:
			_ = writeEnvelope(ctx, connection, protocol.Envelope{Version: protocol.Version, Type: protocol.MessageError, Error: &protocol.Error{Code: "unsupported_message", Message: string(envelope.Type)}})
		}
	}
}

func writeEnvelope(parent context.Context, connection *websocket.Conn, envelope protocol.Envelope) error {
	payload, err := json.Marshal(envelope)
	if err != nil {
		return err
	}
	if err := parent.Err(); err != nil {
		return err
	}
	// websocket closes the whole connection when a write context ends, so a
	// cancelled HTTP request or upload chunk must not cancel this write; only
	// the timeout, which means the peer is stuck, may.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
	defer cancel()
	if err := connection.Write(ctx, websocket.MessageText, payload); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

func pingConnector(ctx context.Context, connection *websocket.Conn, interval, timeout time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pingCtx, cancel := context.WithTimeout(ctx, timeout)
			err := connection.Ping(pingCtx)
			cancel()
			if err != nil && ctx.Err() == nil {
				_ = connection.CloseNow()
				return
			}
		}
	}
}
