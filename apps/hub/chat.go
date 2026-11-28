package main

import (
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/sinthmux/sinthmux/internal/devices"
	"github.com/sinthmux/sinthmux/internal/relay"
	"github.com/sinthmux/sinthmux/pkg/protocol"
)

type chatHandler struct {
	manager  *relay.Manager
	registry *devices.Registry
}

func (h chatHandler) requireCapability(w http.ResponseWriter, deviceID string) bool {
	if !h.manager.Online(deviceID) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "device is offline"})
		return false
	}
	if !h.registry.HasCapability(deviceID, protocol.CapabilityAgentChat) {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "设备代理版本过旧，不支持聊天操控模式；请在设备上重新运行接入命令"})
		return false
	}
	return true
}

func (h chatHandler) callChat(w http.ResponseWriter, r *http.Request, req protocol.RPCRequest) {
	deviceID := chi.URLParam(r, "deviceId")
	if !h.requireCapability(w, deviceID) {
		return
	}
	resp, err := h.manager.Call(r.Context(), deviceID, req)
	if err != nil {
		fail := callError(err)
		writeJSON(w, fail.status, map[string]string{"error": fail.message})
		return
	}
	if !resp.OK {
		msg := resp.Error
		if resp.ErrorCode == "unsupported_method" {
			msg = "设备代理版本过旧，不支持聊天操控模式"
		}
		writeJSON(w, rpcStatus(resp.ErrorCode), map[string]string{"error": msg})
		return
	}
	if resp.Chat == nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "invalid connector chat response"})
		return
	}
	writeJSON(w, http.StatusOK, resp.Chat)
}

func (h chatHandler) probe(w http.ResponseWriter, r *http.Request) {
	session := chi.URLParam(r, "sessionName")
	h.callChat(w, r, protocol.RPCRequest{Method: "agent.chat.probe", Name: session})
}

func (h chatHandler) history(w http.ResponseWriter, r *http.Request) {
	session := chi.URLParam(r, "sessionName")
	q := r.URL.Query()
	var before int64
	if raw := q.Get("before"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid before cursor"})
			return
		}
		before = v
	}
	limit := protocol.DefaultChatHistory
	if raw := q.Get("limit"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid limit"})
			return
		}
		limit = min(v, protocol.MaxChatHistory)
	}
	h.callChat(w, r, protocol.RPCRequest{
		Method: "agent.chat.history",
		Name:   session,
		Chat:   &protocol.ChatRequest{Before: before, Limit: limit},
	})
}
