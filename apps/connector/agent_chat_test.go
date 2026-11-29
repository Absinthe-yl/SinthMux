package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sinthmux/sinthmux/pkg/protocol"
)

func TestAgentChatClaudeAndCodexParsing(t *testing.T) {
	tmp := t.TempDir()
	cwd := filepath.Join(tmp, "work", "demo")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	chatRoot := filepath.Join(tmp, "chatlogs")
	claudeDir := filepath.Join(chatRoot, "claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SINTHMUX_AGENT_CHAT_DIR", chatRoot)

	bigOut := strings.Repeat("line output data 1234567890\n", 600) // > 16 KiB
	claudeLines := []string{
		`{"type":"user","cwd":` + mustJSON(cwd) + `,"timestamp":"2026-11-28T12:00:00Z","message":{"role":"user","content":"帮我修复 relay 测试"}}`,
		`{"type":"assistant","cwd":` + mustJSON(cwd) + `,"timestamp":"2026-11-28T12:00:01Z","message":{"role":"assistant","content":[{"type":"thinking","thinking":"先检查 terminal.go"},{"type":"text","text":"我来查看并修复。"},{"type":"tool_use","id":"toolu_1","name":"Edit","input":{"file_path":"internal/relay/terminal.go","old_string":"return","new_string":"cancel()\nreturn"}}]}}`,
		`{"type":"user","cwd":` + mustJSON(cwd) + `,"timestamp":"2026-11-28T12:00:02Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":` + mustJSON(bigOut) + `}]}}`,
	}
	logPath := filepath.Join(claudeDir, "sess-001.jsonl")
	if err := os.WriteFile(logPath, []byte(strings.Join(claudeLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	origQuery := queryPaneInfo
	origDesc := queryPaneDescendants
	queryPaneInfo = func(_ context.Context, session string) (paneInfo, error) {
		return paneInfo{PID: 1234, CWD: cwd, Command: "claude"}, nil
	}
	queryPaneDescendants = func(_ context.Context, _ int) []procInfo { return nil }
	t.Cleanup(func() {
		queryPaneInfo = origQuery
		queryPaneDescendants = origDesc
	})

	// 1. Probe
	probeResp := handleRPC(context.Background(), protocol.Envelope{
		Version:   protocol.Version,
		Type:      protocol.MessageRPCRequest,
		RequestID: "req-probe",
		Request:   &protocol.RPCRequest{Method: "agent.chat.probe", Name: "dev"},
	})
	if !probeResp.Response.OK || probeResp.Response.Chat == nil || !probeResp.Response.Chat.Available || probeResp.Response.Chat.AgentKind != "claude" {
		t.Fatalf("unexpected probe response: %+v", probeResp.Response)
	}

	// 2. History & truncation check
	histResp := handleRPC(context.Background(), protocol.Envelope{
		Version:   protocol.Version,
		Type:      protocol.MessageRPCRequest,
		RequestID: "req-hist",
		Request:   &protocol.RPCRequest{Method: "agent.chat.history", Name: "dev", Chat: &protocol.ChatRequest{Limit: 10}},
	})
	if !histResp.Response.OK || histResp.Response.Chat == nil {
		t.Fatalf("history failed: %+v", histResp.Response)
	}
	events := histResp.Response.Chat.Events
	if len(events) != 5 {
		t.Fatalf("expected 5 events (user, thinking, assistant, tool_call, tool_result), got %d: %+v", len(events), events)
	}
	if events[3].Diff == nil || !strings.Contains(events[3].Diff.Hunks, "+ cancel()") {
		t.Fatalf("expected diff hunks on Edit tool_call, got %+v", events[3])
	}
	if events[4].Tool == nil || !events[4].Tool.Truncated || len(events[4].Text) > protocol.MaxChatToolResultBytes {
		t.Fatalf("expected truncated tool_result <= 8KiB, got len=%d tool=%+v", len(events[4].Text), events[4].Tool)
	}

	// 3. Pagination with before cursor
	pageResp := handleRPC(context.Background(), protocol.Envelope{
		Version:   protocol.Version,
		Type:      protocol.MessageRPCRequest,
		RequestID: "req-page",
		Request:   &protocol.RPCRequest{Method: "agent.chat.history", Name: "dev", Chat: &protocol.ChatRequest{Before: events[3].Seq, Limit: 2}},
	})
	if !pageResp.Response.OK || len(pageResp.Response.Chat.Events) != 2 || !pageResp.Response.Chat.HasMore {
		t.Fatalf("unexpected paginated history: %+v", pageResp.Response.Chat)
	}

	// 4. Live tailer streams newly appended line
	var mu sync.Mutex
	var got []protocol.ChatEvent
	done := make(chan struct{}, 1)
	streams := newChatStreams(func(env protocol.Envelope) error {
		if env.Type == protocol.MessageStreamData && env.StreamData != nil {
			var batch protocol.ChatEventBatch
			if err := json.Unmarshal(env.StreamData.Data, &batch); err == nil {
				mu.Lock()
				got = append(got, batch.Events...)
				mu.Unlock()
				select {
				case done <- struct{}{}:
				default:
				}
			}
		}
		return nil
	})
	defer streams.closeAll()
	streams.open(&protocol.StreamOpen{StreamID: "cs-1", Session: "dev", Kind: protocol.StreamKindChat})
	time.Sleep(150 * time.Millisecond)

	f, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"assistant","cwd":` + mustJSON(cwd) + `,"message":{"role":"assistant","content":"所有测试均已通过"}}` + "\n")
	_ = f.Close()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for live chat event")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) == 0 || !strings.Contains(got[len(got)-1].Text, "所有测试均已通过") {
		t.Fatalf("unexpected live events: %+v", got)
	}
}

func TestAgentChatWhitelistRejectsOutsidePath(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "secret.jsonl")
	if err := os.WriteFile(outside, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SINTHMUX_AGENT_CHAT_DIR", filepath.Join(t.TempDir(), "allowed-only"))
	if _, ok := allowedChatPath(outside); ok {
		t.Fatalf("expected outside path %s to be rejected", outside)
	}
}

func TestCodexAdapterParsing(t *testing.T) {
	var seq int64
	adapter := codexAdapter{}
	ev1 := adapter.parseLine([]byte(`{"type":"event_msg","payload":{"type":"user_message","message":"检查构建"}}`), &seq)
	ev2 := adapter.parseLine([]byte(`{"type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"c1","arguments":"{\"cmd\":\"go test ./...\"}"}}`), &seq)
	ev3 := adapter.parseLine([]byte(`{"type":"response_item","payload":{"type":"function_call_output","call_id":"c1","output":"ok"}}`), &seq)
	ev4 := adapter.parseLine([]byte(`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"你好"}]}}`), &seq)
	ev5 := adapter.parseLine([]byte(`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"你好！有什么需要我帮你处理的？"}]}}`), &seq)
	if len(ev1) != 1 || ev1[0].Kind != "user" || len(ev2) != 1 || ev2[0].Kind != "tool_call" || len(ev3) != 1 || ev3[0].Kind != "tool_result" || len(ev4) != 1 || ev4[0].Kind != "user" || ev4[0].Text != "你好" || len(ev5) != 1 || ev5[0].Kind != "assistant" {
		t.Fatalf("unexpected codex parse: %+v %+v %+v %+v %+v", ev1, ev2, ev3, ev4, ev5)
	}
}

func TestSameCWDDisambiguatesCodexOverClaude(t *testing.T) {
	tmp := t.TempDir()
	cwd := filepath.Join(tmp, "home")
	_ = os.MkdirAll(cwd, 0o755)
	chatRoot := filepath.Join(tmp, "logs")
	_ = os.MkdirAll(filepath.Join(chatRoot, "claude"), 0o755)
	_ = os.MkdirAll(filepath.Join(chatRoot, "codex"), 0o755)
	t.Setenv("SINTHMUX_AGENT_CHAT_DIR", chatRoot)

	_ = os.WriteFile(filepath.Join(chatRoot, "claude", "c.jsonl"), []byte(`{"type":"user","cwd":`+mustJSON(cwd)+`,"message":{"role":"user","content":"from claude"}}`+"\n"), 0o600)
	_ = os.WriteFile(filepath.Join(chatRoot, "codex", "x.jsonl"), []byte(`{"type":"session_meta","payload":{"cwd":`+mustJSON(cwd)+`}}`+"\n"+`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"from codex"}]}}`+"\n"), 0o600)

	origInfo, origScreen := queryPaneInfo, queryPaneScreen
	queryPaneInfo = func(_ context.Context, _ string) (paneInfo, error) { return paneInfo{CWD: cwd, Command: "node"}, nil }
	queryPaneScreen = func(_ context.Context, _ string) string { return ">_ OpenAI Codex (v0.165.0)\n> Ask Codex to do anything" }
	t.Cleanup(func() { queryPaneInfo, queryPaneScreen = origInfo, origScreen })

	found, err := discoverSessionChat(context.Background(), "work")
	if err != nil || found.adapter == nil || found.adapter.kind() != "codex" {
		t.Fatalf("expected codex adapter, got %+v err=%v", found, err)
	}
}

func TestIdleShellNamedCodexDoesNotMatchOldChatLog(t *testing.T) {
	tmp := t.TempDir()
	cwd := filepath.Join(tmp, "home")
	_ = os.MkdirAll(cwd, 0o755)
	chatRoot := filepath.Join(tmp, "logs")
	_ = os.MkdirAll(filepath.Join(chatRoot, "codex"), 0o755)
	t.Setenv("SINTHMUX_AGENT_CHAT_DIR", chatRoot)

	_ = os.WriteFile(
		filepath.Join(chatRoot, "codex", "old.jsonl"),
		[]byte(`{"type":"session_meta","payload":{"cwd":`+mustJSON(cwd)+`}}`+"\n"+`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"old conversation"}]}}`+"\n"),
		0o600,
	)

	origInfo, origDesc, origScreen := queryPaneInfo, queryPaneDescendants, queryPaneScreen
	queryPaneInfo = func(_ context.Context, _ string) (paneInfo, error) {
		return paneInfo{PID: 99999, CWD: cwd, Command: "powershell"}, nil
	}
	queryPaneDescendants = func(_ context.Context, _ int) []procInfo { return nil }
	queryPaneScreen = func(_ context.Context, _ string) string { return "(base) PS " + cwd + ">" }
	t.Cleanup(func() { queryPaneInfo, queryPaneDescendants, queryPaneScreen = origInfo, origDesc, origScreen })

	probeResp := handleRPC(context.Background(), protocol.Envelope{
		Version:   protocol.Version,
		Type:      protocol.MessageRPCRequest,
		RequestID: "req-idle-probe",
		Request:   &protocol.RPCRequest{Method: "agent.chat.probe", Name: "codex"},
	})
	if !probeResp.Response.OK || probeResp.Response.Chat == nil || probeResp.Response.Chat.Available {
		t.Fatalf("expected idle shell named codex to report Available=false, got %+v", probeResp.Response)
	}
}

func TestFreshAgentIgnoresStaleHistoryUntilNewLogAppears(t *testing.T) {
	tmp := t.TempDir()
	cwd := filepath.Join(tmp, "home")
	_ = os.MkdirAll(cwd, 0o755)
	chatRoot := filepath.Join(tmp, "logs")
	codexDir := filepath.Join(chatRoot, "codex")
	_ = os.MkdirAll(codexDir, 0o755)
	t.Setenv("SINTHMUX_AGENT_CHAT_DIR", chatRoot)

	stalePath := filepath.Join(codexDir, "stale.jsonl")
	_ = os.WriteFile(
		stalePath,
		[]byte(`{"type":"session_meta","payload":{"cwd":`+mustJSON(cwd)+`}}`+"\n"+`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"stale conversation"}]}}`+"\n"),
		0o600,
	)
	staleTime := time.Now().Add(-1 * time.Hour)
	if err := os.Chtimes(stalePath, staleTime, staleTime); err != nil {
		t.Fatal(err)
	}

	startedAt := time.Now()
	origInfo, origDesc := queryPaneInfo, queryPaneDescendants
	queryPaneInfo = func(_ context.Context, _ string) (paneInfo, error) {
		return paneInfo{PID: 5555, CWD: cwd, Command: "powershell"}, nil
	}
	queryPaneDescendants = func(_ context.Context, _ int) []procInfo {
		return []procInfo{{PID: 5556, Name: "codex", Args: "codex", StartedAt: startedAt}}
	}
	t.Cleanup(func() { queryPaneInfo, queryPaneDescendants = origInfo, origDesc })

	// 1. Before new log exists: probe says available, history is empty (does NOT leak stale log).
	probeResp := handleRPC(context.Background(), protocol.Envelope{
		Version:   protocol.Version,
		Type:      protocol.MessageRPCRequest,
		RequestID: "req-fresh-probe",
		Request:   &protocol.RPCRequest{Method: "agent.chat.probe", Name: "codex"},
	})
	if !probeResp.Response.OK || probeResp.Response.Chat == nil || !probeResp.Response.Chat.Available || probeResp.Response.Chat.AgentKind != "codex" || probeResp.Response.Chat.SessionID != "" {
		t.Fatalf("unexpected fresh probe: %+v", probeResp.Response)
	}
	histResp := handleRPC(context.Background(), protocol.Envelope{
		Version:   protocol.Version,
		Type:      protocol.MessageRPCRequest,
		RequestID: "req-fresh-hist",
		Request:   &protocol.RPCRequest{Method: "agent.chat.history", Name: "codex", Chat: &protocol.ChatRequest{Limit: 10}},
	})
	if !histResp.Response.OK || histResp.Response.Chat == nil || !histResp.Response.Chat.Available || len(histResp.Response.Chat.Events) != 0 {
		t.Fatalf("expected empty events before new log is written, got %+v", histResp.Response)
	}

	// 2. Write a new session log after startedAt: history now returns ONLY the new session's events.
	newPath := filepath.Join(codexDir, "fresh.jsonl")
	_ = os.WriteFile(
		newPath,
		[]byte(`{"type":"session_meta","payload":{"cwd":`+mustJSON(cwd)+`}}`+"\n"+`{"type":"event_msg","payload":{"type":"user_message","message":"new session prompt"}}`+"\n"),
		0o600,
	)
	histResp2 := handleRPC(context.Background(), protocol.Envelope{
		Version:   protocol.Version,
		Type:      protocol.MessageRPCRequest,
		RequestID: "req-fresh-hist-2",
		Request:   &protocol.RPCRequest{Method: "agent.chat.history", Name: "codex", Chat: &protocol.ChatRequest{Limit: 10}},
	})
	if !histResp2.Response.OK || histResp2.Response.Chat == nil || len(histResp2.Response.Chat.Events) != 1 || histResp2.Response.Chat.Events[0].Text != "new session prompt" {
		t.Fatalf("expected only new session events, got %+v", histResp2.Response)
	}
}

func TestChatStreamWaitsForNewLogAndResetsOnRotation(t *testing.T) {
	tmp := t.TempDir()
	cwd := filepath.Join(tmp, "home")
	_ = os.MkdirAll(cwd, 0o755)
	chatRoot := filepath.Join(tmp, "logs")
	codexDir := filepath.Join(chatRoot, "codex")
	_ = os.MkdirAll(codexDir, 0o755)
	t.Setenv("SINTHMUX_AGENT_CHAT_DIR", chatRoot)

	stalePath := filepath.Join(codexDir, "stale.jsonl")
	_ = os.WriteFile(
		stalePath,
		[]byte(`{"type":"session_meta","payload":{"cwd":`+mustJSON(cwd)+`}}`+"\n"+`{"type":"event_msg","payload":{"type":"user_message","message":"stale"}}`+"\n"),
		0o600,
	)
	staleTime := time.Now().Add(-1 * time.Hour)
	_ = os.Chtimes(stalePath, staleTime, staleTime)

	startedAt := time.Now()
	origInfo, origDesc := queryPaneInfo, queryPaneDescendants
	queryPaneInfo = func(_ context.Context, _ string) (paneInfo, error) {
		return paneInfo{PID: 7777, CWD: cwd, Command: "powershell"}, nil
	}
	queryPaneDescendants = func(_ context.Context, _ int) []procInfo {
		return []procInfo{{PID: 7778, Name: "codex", Args: "codex", StartedAt: startedAt}}
	}
	t.Cleanup(func() { queryPaneInfo, queryPaneDescendants = origInfo, origDesc })

	var mu sync.Mutex
	var batches []protocol.ChatEventBatch
	gotReset := make(chan struct{}, 1)
	streams := newChatStreams(func(env protocol.Envelope) error {
		if env.Type == protocol.MessageStreamData && env.StreamData != nil {
			var batch protocol.ChatEventBatch
			if json.Unmarshal(env.StreamData.Data, &batch) == nil {
				mu.Lock()
				batches = append(batches, batch)
				mu.Unlock()
				if batch.Reset {
					select {
					case gotReset <- struct{}{}:
					default:
					}
				}
			}
		}
		return nil
	})
	defer streams.closeAll()

	streams.open(&protocol.StreamOpen{StreamID: "cs-wait", Session: "codex", Kind: protocol.StreamKindChat})
	time.Sleep(250 * time.Millisecond)

	newPath := filepath.Join(codexDir, "new.jsonl")
	_ = os.WriteFile(
		newPath,
		[]byte(`{"type":"session_meta","payload":{"cwd":`+mustJSON(cwd)+`}}`+"\n"+`{"type":"event_msg","payload":{"type":"user_message","message":"fresh stream event"}}`+"\n"),
		0o600,
	)

	select {
	case <-gotReset:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for reset batch when new log appeared")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(batches) == 0 || !batches[0].Reset || len(batches[0].Events) != 1 || batches[0].Events[0].Text != "fresh stream event" {
		t.Fatalf("unexpected batches: %+v", batches)
	}
}

func TestParsePSEtime(t *testing.T) {
	tests := []struct {
		raw  string
		want time.Duration
		ok   bool
	}{
		{"00:15", 15 * time.Second, true},
		{"12:34", 12*time.Minute + 34*time.Second, true},
		{"01:02:03", time.Hour + 2*time.Minute + 3*time.Second, true},
		{"2-03:04:05", 2*24*time.Hour + 3*time.Hour + 4*time.Minute + 5*time.Second, true},
		{"bad", 0, false},
		{"2-25:00:00", 0, false},
	}
	for _, tc := range tests {
		got, ok := parsePSEtime(tc.raw)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("parsePSEtime(%q) = (%v, %v), want (%v, %v)", tc.raw, got, ok, tc.want, tc.ok)
		}
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
