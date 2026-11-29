package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sinthmux/sinthmux/pkg/protocol"
)

const (
	chatPollInterval   = 300 * time.Millisecond
	maxChatLineBytes   = 2 << 20 // 2 MiB max single JSONL line
	maxChatHistoryFile = 32 << 20
)

type paneInfo struct {
	PID     int
	CWD     string
	Command string
}

type procInfo struct {
	PID       int
	Name      string
	Args      string
	StartedAt time.Time
}

type activeAgent struct {
	kind      string
	startedAt time.Time
	resumed   bool
}

// queryPaneInfo is a variable so unit tests can stub tmux pane inspection.
var queryPaneInfo = func(ctx context.Context, session string) (paneInfo, error) {
	out, err := runTmux(ctx, "list-panes", "-t", paneTarget(session), "-F", "#{pane_pid}|#{pane_current_path}|#{pane_current_command}")
	if err != nil {
		return paneInfo{}, err
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "|", 3)
		if len(parts) < 2 {
			continue
		}
		pid, _ := strconv.Atoi(strings.TrimSpace(parts[0]))
		info := paneInfo{PID: pid, CWD: parts[1]}
		if len(parts) == 3 {
			info.Command = parts[2]
		}
		return info, nil
	}
	return paneInfo{}, &tmuxError{code: "not_found", message: "session not found"}
}

// queryPaneDescendants is a variable so unit tests can stub descendant process inspection.
var queryPaneDescendants = listDescendantProcesses

type agentAdapter interface {
	kind() string
	discover(cwd string, minModTime time.Time) (filePath, sessionID string, ok bool)
	parseLine(raw []byte, seq *int64) []protocol.ChatEvent
}

var chatAdapters = []agentAdapter{
	claudeAdapter{},
	codexAdapter{},
}

func allowedChatRoots() []string {
	roots := []string{}
	if custom := strings.TrimSpace(os.Getenv("SINTHMUX_AGENT_CHAT_DIR")); custom != "" {
		if abs, err := filepath.Abs(custom); err == nil {
			if real, err := filepath.EvalSymlinks(abs); err == nil {
				roots = append(roots, real)
			} else {
				roots = append(roots, abs)
			}
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		for _, sub := range []string{
			filepath.Join(home, ".claude", "projects"),
			filepath.Join(home, ".codex", "sessions"),
		} {
			if real, err := filepath.EvalSymlinks(sub); err == nil {
				roots = append(roots, real)
			} else {
				roots = append(roots, sub)
			}
		}
	}
	return roots
}

func isWithinRoot(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// allowedChatPath resolves symlinks and ensures target stays inside an
// approved Agent session log directory.
func allowedChatPath(target string) (string, bool) {
	if target == "" {
		return "", false
	}
	real, err := filepath.EvalSymlinks(target)
	if err != nil {
		return "", false
	}
	for _, root := range allowedChatRoots() {
		if isWithinRoot(real, root) {
			return real, true
		}
	}
	return "", false
}

func normalizeCWD(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	p = filepath.Clean(p)
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	return strings.ToLower(filepath.ToSlash(p))
}

func encodeClaudeProjectDir(cwd string) string {
	cleaned := filepath.Clean(cwd)
	replacer := strings.NewReplacer("/", "-", "\\", "-", ":", "-", "_", "-")
	return replacer.Replace(cleaned)
}

func newestJSONLInDir(dir string, minModTime time.Time) (string, time.Time, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", time.Time{}, false
	}
	var bestPath string
	var bestMod time.Time
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if !minModTime.IsZero() && info.ModTime().Before(minModTime) {
			continue
		}
		if bestPath == "" || info.ModTime().After(bestMod) {
			bestPath = filepath.Join(dir, entry.Name())
			bestMod = info.ModTime()
		}
	}
	return bestPath, bestMod, bestPath != ""
}

func jsonlMatchesCWD(path, wantCWD string) bool {
	if wantCWD == "" {
		return true
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64<<10), maxChatLineBytes)
	want := normalizeCWD(wantCWD)
	for i := 0; i < 8 && scanner.Scan(); i++ {
		var probe struct {
			CWD     string `json:"cwd"`
			Payload struct {
				CWD string `json:"cwd"`
			} `json:"payload"`
		}
		if json.Unmarshal(scanner.Bytes(), &probe) != nil {
			continue
		}
		if probe.CWD != "" && normalizeCWD(probe.CWD) == want {
			return true
		}
		if probe.Payload.CWD != "" && normalizeCWD(probe.Payload.CWD) == want {
			return true
		}
	}
	return false
}

// --- Claude Code adapter ---

type claudeAdapter struct{}

func (claudeAdapter) kind() string { return "claude" }

func (claudeAdapter) discover(cwd string, minModTime time.Time) (string, string, bool) {
	// Support explicit test override directory first.
	if custom := strings.TrimSpace(os.Getenv("SINTHMUX_AGENT_CHAT_DIR")); custom != "" {
		if p, _, ok := newestJSONLInDir(filepath.Join(custom, "claude"), minModTime); ok {
			if real, ok := allowedChatPath(p); ok && jsonlMatchesCWD(real, cwd) {
				return real, strings.TrimSuffix(filepath.Base(real), ".jsonl"), true
			}
		}
		if p, _, ok := newestJSONLInDir(custom, minModTime); ok {
			if real, ok := allowedChatPath(p); ok && jsonlMatchesCWD(real, cwd) {
				if looksLikeClaudeFile(real) {
					return real, strings.TrimSuffix(filepath.Base(real), ".jsonl"), true
				}
			}
		}
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" || cwd == "" {
		return "", "", false
	}
	base := filepath.Join(home, ".claude", "projects")
	encoded := encodeClaudeProjectDir(cwd)
	if p, _, ok := newestJSONLInDir(filepath.Join(base, encoded), minModTime); ok {
		if real, ok := allowedChatPath(p); ok {
			return real, strings.TrimSuffix(filepath.Base(real), ".jsonl"), true
		}
	}
	// Fallback: scan project subdirs for a recent file whose cwd matches.
	dirs, err := os.ReadDir(base)
	if err != nil {
		return "", "", false
	}
	var bestPath string
	var bestMod time.Time
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		p, mod, ok := newestJSONLInDir(filepath.Join(base, d.Name()), minModTime)
		if !ok {
			continue
		}
		real, ok := allowedChatPath(p)
		if !ok || !jsonlMatchesCWD(real, cwd) {
			continue
		}
		if bestPath == "" || mod.After(bestMod) {
			bestPath, bestMod = real, mod
		}
	}
	if bestPath != "" {
		return bestPath, strings.TrimSuffix(filepath.Base(bestPath), ".jsonl"), true
	}
	return "", "", false
}

func looksLikeClaudeFile(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), maxChatLineBytes)
	for i := 0; i < 5 && sc.Scan(); i++ {
		var entry struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(sc.Bytes(), &entry) == nil {
			if entry.Type == "user" || entry.Type == "assistant" {
				return true
			}
		}
	}
	return false
}

func (claudeAdapter) parseLine(raw []byte, seq *int64) []protocol.ChatEvent {
	var record struct {
		Type      string `json:"type"`
		Timestamp string `json:"timestamp"`
		Message   struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(raw, &record) != nil {
		return nil
	}
	if record.Type != "user" && record.Type != "assistant" {
		return nil
	}
	ts := parseTimestamp(record.Timestamp)
	// Content can be either a plain JSON string or an array of content blocks.
	var plain string
	if json.Unmarshal(record.Message.Content, &plain) == nil {
		plain = strings.TrimSpace(plain)
		if plain == "" {
			return nil
		}
		*seq++
		kind := "user"
		role := "user"
		if record.Type == "assistant" {
			kind = "assistant"
			role = "assistant"
		}
		return []protocol.ChatEvent{{Seq: *seq, TS: ts, Kind: kind, Role: role, Text: truncateUTF8(plain, protocol.MaxChatToolResultBytes)}}
	}
	var blocks []struct {
		Type     string          `json:"type"`
		Text     string          `json:"text"`
		Thinking string          `json:"thinking"`
		ID       string          `json:"id"`
		ToolUse  string          `json:"tool_use_id"`
		Name     string          `json:"name"`
		Input    json.RawMessage `json:"input"`
		Content  json.RawMessage `json:"content"`
	}
	if json.Unmarshal(record.Message.Content, &blocks) != nil {
		return nil
	}
	events := make([]protocol.ChatEvent, 0, len(blocks))
	for _, block := range blocks {
		switch block.Type {
		case "text":
			text := strings.TrimSpace(block.Text)
			if text == "" {
				continue
			}
			*seq++
			kind := "assistant"
			role := "assistant"
			if record.Type == "user" {
				kind = "user"
				role = "user"
			}
			events = append(events, protocol.ChatEvent{Seq: *seq, TS: ts, Kind: kind, Role: role, Text: truncateUTF8(text, protocol.MaxChatToolResultBytes)})
		case "thinking":
			text := strings.TrimSpace(block.Thinking)
			if text == "" {
				continue
			}
			*seq++
			events = append(events, protocol.ChatEvent{Seq: *seq, TS: ts, Kind: "thinking", Role: "assistant", Text: truncateUTF8(text, protocol.MaxChatToolResultBytes)})
		case "tool_use":
			*seq++
			summary, diff := summarizeToolInput(block.Name, block.Input)
			events = append(events, protocol.ChatEvent{
				Seq:  *seq,
				TS:   ts,
				Kind: "tool_call",
				Role: "assistant",
				Tool: &protocol.ChatTool{ID: block.ID, Name: block.Name, Summary: summary},
				Diff: diff,
			})
		case "tool_result":
			*seq++
			text := extractBlockText(block.Content)
			short, truncated, rawBytes := truncateToolText(text)
			events = append(events, protocol.ChatEvent{
				Seq:  *seq,
				TS:   ts,
				Kind: "tool_result",
				Role: "system",
				Text: short,
				Tool: &protocol.ChatTool{ID: block.ToolUse, Name: "result", Truncated: truncated, RawBytes: rawBytes},
			})
		}
	}
	return events
}

// --- Codex CLI adapter ---

type codexAdapter struct{}

func (codexAdapter) kind() string { return "codex" }

func (codexAdapter) discover(cwd string, minModTime time.Time) (string, string, bool) {
	searchRoots := []string{}
	if custom := strings.TrimSpace(os.Getenv("SINTHMUX_AGENT_CHAT_DIR")); custom != "" {
		searchRoots = append(searchRoots, filepath.Join(custom, "codex"), custom)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		searchRoots = append(searchRoots, filepath.Join(home, ".codex", "sessions"))
	}
	var bestPath string
	var bestMod time.Time
	for _, root := range searchRoots {
		if _, err := os.Stat(root); err != nil {
			continue
		}
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".jsonl") {
				return nil
			}
			info, err := d.Info()
			if err != nil || !info.Mode().IsRegular() {
				return nil
			}
			if !minModTime.IsZero() && info.ModTime().Before(minModTime) {
				return nil
			}
			real, ok := allowedChatPath(p)
			if !ok || !looksLikeCodexFile(real) || !jsonlMatchesCWD(real, cwd) {
				return nil
			}
			if bestPath == "" || info.ModTime().After(bestMod) {
				bestPath, bestMod = real, info.ModTime()
			}
			return nil
		})
		if bestPath != "" {
			return bestPath, strings.TrimSuffix(filepath.Base(bestPath), ".jsonl"), true
		}
	}
	return "", "", false
}

func looksLikeCodexFile(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), maxChatLineBytes)
	for i := 0; i < 5 && sc.Scan(); i++ {
		var entry struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(sc.Bytes(), &entry) == nil {
			if entry.Type == "session_meta" || entry.Type == "event_msg" || entry.Type == "response_item" {
				return true
			}
		}
	}
	return false
}

func (codexAdapter) parseLine(raw []byte, seq *int64) []protocol.ChatEvent {
	var record struct {
		Type      string          `json:"type"`
		Timestamp string          `json:"timestamp"`
		Payload   json.RawMessage `json:"payload"`
	}
	if json.Unmarshal(raw, &record) != nil {
		return nil
	}
	ts := parseTimestamp(record.Timestamp)
	switch record.Type {
	case "event_msg":
		var msg struct {
			Type    string `json:"type"`
			Message string `json:"message"`
			Text    string `json:"text"`
		}
		if json.Unmarshal(record.Payload, &msg) != nil {
			return nil
		}
		body := strings.TrimSpace(msg.Message)
		if body == "" {
			body = strings.TrimSpace(msg.Text)
		}
		if body == "" {
			return nil
		}
		switch msg.Type {
		case "user_message":
			*seq++
			return []protocol.ChatEvent{{Seq: *seq, TS: ts, Kind: "user", Role: "user", Text: truncateUTF8(body, protocol.MaxChatToolResultBytes)}}
		case "agent_message":
			*seq++
			return []protocol.ChatEvent{{Seq: *seq, TS: ts, Kind: "assistant", Role: "assistant", Text: truncateUTF8(body, protocol.MaxChatToolResultBytes)}}
		case "agent_reasoning":
			*seq++
			return []protocol.ChatEvent{{Seq: *seq, TS: ts, Kind: "thinking", Role: "assistant", Text: truncateUTF8(body, protocol.MaxChatToolResultBytes)}}
		}
	case "response_item":
		var item struct {
			Type      string          `json:"type"`
			Name      string          `json:"name"`
			CallID    string          `json:"call_id"`
			Arguments string          `json:"arguments"`
			Output    string          `json:"output"`
			Role      string          `json:"role"`
			Content   json.RawMessage `json:"content"`
		}
		if json.Unmarshal(record.Payload, &item) != nil {
			return nil
		}
		switch item.Type {
		case "message":
			if item.Role != "user" && item.Role != "assistant" {
				return nil
			}
			body := strings.TrimSpace(extractBlockText(item.Content))
			if body == "" || strings.HasPrefix(body, "<environment_context>") || strings.HasPrefix(body, "# AGENTS.md") {
				return nil
			}
			*seq++
			kind := "assistant"
			if item.Role == "user" {
				kind = "user"
			}
			return []protocol.ChatEvent{{Seq: *seq, TS: ts, Kind: kind, Role: item.Role, Text: truncateUTF8(body, protocol.MaxChatToolResultBytes)}}
		case "function_call", "custom_tool_call":
			*seq++
			summary, diff := summarizeToolInput(item.Name, []byte(item.Arguments))
			return []protocol.ChatEvent{{
				Seq:  *seq,
				TS:   ts,
				Kind: "tool_call",
				Role: "assistant",
				Tool: &protocol.ChatTool{ID: item.CallID, Name: item.Name, Summary: summary},
				Diff: diff,
			}}
		case "function_call_output", "custom_tool_call_output":
			*seq++
			short, truncated, rawBytes := truncateToolText(item.Output)
			return []protocol.ChatEvent{{
				Seq:  *seq,
				TS:   ts,
				Kind: "tool_result",
				Role: "system",
				Text: short,
				Tool: &protocol.ChatTool{ID: item.CallID, Name: "output", Truncated: truncated, RawBytes: rawBytes},
			}}
		}
	}
	return nil
}

// --- Shared parsing & truncation helpers ---

func parseTimestamp(raw string) int64 {
	if raw == "" {
		return 0
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UnixMilli()
	}
	return 0
}

func extractBlockText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		var b strings.Builder
		for _, p := range parts {
			if p.Text != "" {
				if b.Len() > 0 {
					b.WriteByte('\n')
				}
				b.WriteString(p.Text)
			}
		}
		return b.String()
	}
	return string(raw)
}

func summarizeToolInput(name string, raw []byte) (string, *protocol.ChatDiff) {
	var args map[string]any
	if json.Unmarshal(raw, &args) != nil {
		return truncateUTF8(strings.TrimSpace(string(raw)), 160), nil
	}
	str := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := args[k].(string); ok && v != "" {
				return v
			}
		}
		return ""
	}
	if cmd := str("command", "cmd"); cmd != "" {
		return truncateUTF8(cmd, 180), nil
	}
	path := str("file_path", "path", "target_file")
	oldStr := str("old_string", "old_str")
	newStr := str("new_string", "new_str")
	if path != "" && (oldStr != "" || newStr != "") {
		hunks := buildSimpleDiff(oldStr, newStr)
		return path, &protocol.ChatDiff{Path: path, Hunks: truncateUTF8(hunks, 4096)}
	}
	if path != "" {
		return path, nil
	}
	if pattern := str("pattern", "query"); pattern != "" {
		return truncateUTF8(pattern, 160), nil
	}
	return truncateUTF8(strings.TrimSpace(string(raw)), 160), nil
}

func buildSimpleDiff(oldStr, newStr string) string {
	var b strings.Builder
	for _, line := range strings.Split(oldStr, "\n") {
		if oldStr == "" {
			break
		}
		b.WriteString("- ")
		b.WriteString(line)
		b.WriteByte('\n')
	}
	for _, line := range strings.Split(newStr, "\n") {
		if newStr == "" {
			break
		}
		b.WriteString("+ ")
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n")
}

// truncateToolText keeps head + tail of oversized tool outputs within 8 KiB
// so a single noisy command never floods the 2C2G Hub or browser.
func truncateToolText(text string) (string, bool, int) {
	rawBytes := len(text)
	if rawBytes <= protocol.MaxChatToolResultBytes {
		return text, false, rawBytes
	}
	lines := strings.Split(text, "\n")
	if len(lines) > 55 {
		head := strings.Join(lines[:30], "\n")
		tail := strings.Join(lines[len(lines)-20:], "\n")
		omitted := len(lines) - 50
		combined := fmt.Sprintf("%s\n... 已省略 %d 行（共 %d 字节），可切换「CLI 操控」查看完整输出 ...\n%s", head, omitted, rawBytes, tail)
		if len(combined) <= protocol.MaxChatToolResultBytes {
			return combined, true, rawBytes
		}
	}
	headLen := protocol.MaxChatToolResultBytes/2 - 80
	tailLen := protocol.MaxChatToolResultBytes/2 - 80
	head := truncateUTF8(text, headLen)
	tailStart := len(text) - tailLen
	if tailStart < len(head) {
		tailStart = len(head)
	}
	for tailStart < len(text) && (text[tailStart]&0xC0) == 0x80 {
		tailStart++
	}
	combined := fmt.Sprintf("%s\n... 已省略部分输出（共 %d 字节），可切换「CLI 操控」查看全文 ...\n%s", head, rawBytes, text[tailStart:])
	return truncateUTF8(combined, protocol.MaxChatToolResultBytes), true, rawBytes
}

// --- Discovery, History RPC & Live Tailer ---

type discoveredChat struct {
	adapter   agentAdapter
	filePath  string
	sessionID string
	cwd       string
}

// queryPaneScreen is a variable so unit tests can stub visible screen inspection.
var queryPaneScreen = func(ctx context.Context, session string) string {
	out, err := runTmux(ctx, "capture-pane", "-p", "-t", paneTarget(session))
	if err != nil {
		return ""
	}
	return out
}

func parsePSEtime(raw string) (time.Duration, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	var days int
	rest := raw
	if dStr, after, hasDays := strings.Cut(raw, "-"); hasDays {
		d, err := strconv.Atoi(dStr)
		if err != nil || d < 0 {
			return 0, false
		}
		days = d
		rest = after
	}
	parts := strings.Split(rest, ":")
	switch len(parts) {
	case 2:
		m, err1 := strconv.Atoi(parts[0])
		s, err2 := strconv.Atoi(parts[1])
		if err1 != nil || err2 != nil || m < 0 || s < 0 || m >= 60 || s >= 60 {
			return 0, false
		}
		return time.Duration(days)*24*time.Hour + time.Duration(m)*time.Minute + time.Duration(s)*time.Second, true
	case 3:
		h, err1 := strconv.Atoi(parts[0])
		m, err2 := strconv.Atoi(parts[1])
		s, err3 := strconv.Atoi(parts[2])
		if err1 != nil || err2 != nil || err3 != nil || h < 0 || m < 0 || s < 0 || m >= 60 || s >= 60 {
			return 0, false
		}
		if days > 0 && h >= 24 {
			return 0, false
		}
		return time.Duration(days)*24*time.Hour + time.Duration(h)*time.Hour + time.Duration(m)*time.Minute + time.Duration(s)*time.Second, true
	default:
		return 0, false
	}
}

func matchAgentProcess(p procInfo) (kind string, resumed bool) {
	name := strings.ToLower(strings.TrimSpace(p.Name))
	lowerArgs := strings.ToLower(p.Args)
	switch {
	case name == "codex" || strings.HasPrefix(name, "codex-") || strings.Contains(lowerArgs, "@openai/codex") || strings.Contains(lowerArgs, "codex.js"):
		kind = "codex"
	case name == "claude" || strings.HasPrefix(name, "claude-") || strings.Contains(lowerArgs, "@anthropic-ai/claude-code"):
		kind = "claude"
	default:
		return "", false
	}
	if strings.Contains(lowerArgs, "--resume") || strings.Contains(lowerArgs, " resume") || strings.Contains(lowerArgs, "--continue") || strings.Contains(lowerArgs, " -c ") || strings.HasSuffix(lowerArgs, " -c") {
		resumed = true
	}
	return kind, resumed
}

func isRuntimeProcess(name string) bool {
	name = strings.ToLower(strings.TrimSuffix(filepath.Base(strings.TrimSpace(name)), ".exe"))
	return name == "node" || name == "bun" || name == "deno"
}

func detectActiveAgent(ctx context.Context, session string, info paneInfo) activeAgent {
	cmd := strings.ToLower(strings.TrimSuffix(filepath.Base(strings.TrimSpace(info.Command)), ".exe"))
	var descendants []procInfo
	if info.PID > 0 {
		descendants = queryPaneDescendants(ctx, info.PID)
	}

	var best activeAgent
	var hasMatch bool
	for _, d := range descendants {
		kind, resumed := matchAgentProcess(d)
		if kind == "" {
			continue
		}
		if !hasMatch || (!d.StartedAt.IsZero() && (best.startedAt.IsZero() || d.StartedAt.After(best.startedAt))) || (d.StartedAt.IsZero() && best.startedAt.IsZero()) {
			best = activeAgent{kind: kind, startedAt: d.StartedAt, resumed: resumed}
			hasMatch = true
		}
	}
	if hasMatch {
		return best
	}

	if strings.Contains(cmd, "codex") {
		return activeAgent{kind: "codex"}
	}
	if strings.Contains(cmd, "claude") {
		return activeAgent{kind: "claude"}
	}

	runtimeActive := isRuntimeProcess(cmd)
	var runtimeStart time.Time
	for _, d := range descendants {
		if !isRuntimeProcess(d.Name) {
			continue
		}
		runtimeActive = true
		if !d.StartedAt.IsZero() && (runtimeStart.IsZero() || d.StartedAt.After(runtimeStart)) {
			runtimeStart = d.StartedAt
		}
	}
	if runtimeActive {
		screen := strings.ToLower(queryPaneScreen(ctx, session))
		hasCodex := strings.Contains(screen, "openai codex") || strings.Contains(screen, "ask codex")
		hasClaude := strings.Contains(screen, "claude code") || strings.Contains(screen, "auto mode") || strings.Contains(screen, "bypass permissions")
		if hasCodex && !hasClaude {
			return activeAgent{kind: "codex", startedAt: runtimeStart}
		}
		if hasClaude && !hasCodex {
			return activeAgent{kind: "claude", startedAt: runtimeStart}
		}
	}
	return activeAgent{}
}

func discoverSessionChat(ctx context.Context, session string) (discoveredChat, error) {
	info, err := queryPaneInfo(ctx, session)
	if err != nil {
		return discoveredChat{}, err
	}
	active := detectActiveAgent(ctx, session, info)
	if active.kind == "" {
		return discoveredChat{cwd: info.CWD}, nil
	}
	var matched agentAdapter
	for _, adapter := range chatAdapters {
		if adapter.kind() == active.kind {
			matched = adapter
			break
		}
	}
	if matched == nil {
		return discoveredChat{cwd: info.CWD}, nil
	}
	var minModTime time.Time
	if !active.startedAt.IsZero() && !active.resumed {
		minModTime = active.startedAt.Add(-5 * time.Second)
	}
	if p, sid, ok := matched.discover(info.CWD, minModTime); ok {
		return discoveredChat{adapter: matched, filePath: p, sessionID: sid, cwd: info.CWD}, nil
	}
	return discoveredChat{adapter: matched, cwd: info.CWD}, nil
}

func readAllChatEvents(adapter agentAdapter, filePath string) ([]protocol.ChatEvent, int64, error) {
	real, ok := allowedChatPath(filePath)
	if !ok {
		return nil, 0, &tmuxError{code: "not_found", message: "chat log path not allowed"}
	}
	file, err := os.Open(real)
	if err != nil {
		return nil, 0, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, 0, err
	}
	if info.Size() > maxChatHistoryFile {
		// Seek to last 32 MiB and skip first partial line.
		if _, err := file.Seek(info.Size()-maxChatHistoryFile, io.SeekStart); err == nil {
			r := bufio.NewReader(file)
			_, _ = r.ReadBytes('\n')
			return scanEventsFromReader(adapter, r), info.Size(), nil
		}
	}
	return scanEventsFromReader(adapter, bufio.NewReader(file)), info.Size(), nil
}

func scanEventsFromReader(adapter agentAdapter, reader *bufio.Reader) []protocol.ChatEvent {
	var seq int64
	events := []protocol.ChatEvent{}
	for {
		line, err := reader.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 && len(trimmed) <= maxChatLineBytes {
			events = append(events, adapter.parseLine(trimmed, &seq)...)
		}
		if err != nil {
			break
		}
	}
	return events
}

func handleAgentChat(ctx context.Context, request protocol.RPCRequest) (*protocol.ChatResult, error) {
	if err := checkNames(request.Name); err != nil {
		return nil, err
	}
	found, err := discoverSessionChat(ctx, request.Name)
	if err != nil {
		return nil, err
	}
	if found.adapter == nil {
		return &protocol.ChatResult{Available: false, CWD: found.cwd}, nil
	}
	if request.Method == "agent.chat.probe" {
		return &protocol.ChatResult{
			Available: true,
			AgentKind: found.adapter.kind(),
			SessionID: found.sessionID,
			CWD:       found.cwd,
		}, nil
	}
	// agent.chat.history
	if found.filePath == "" {
		return &protocol.ChatResult{
			Available: true,
			AgentKind: found.adapter.kind(),
			SessionID: "",
			CWD:       found.cwd,
			Events:    []protocol.ChatEvent{},
			HasMore:   false,
		}, nil
	}
	limit := protocol.DefaultChatHistory
	var before int64
	if request.Chat != nil {
		if request.Chat.Limit > 0 {
			limit = min(request.Chat.Limit, protocol.MaxChatHistory)
		}
		before = request.Chat.Before
	}
	events, _, err := readAllChatEvents(found.adapter, found.filePath)
	if err != nil {
		return nil, &tmuxError{code: "not_found", message: "unable to read chat log"}
	}
	end := len(events)
	if before > 0 {
		for end > 0 && events[end-1].Seq >= before {
			end--
		}
	}
	start := max(0, end-limit)
	page := slices.Clone(events[start:end])
	// Trim from the oldest side if serialized page exceeds frame budget.
	for len(page) > 1 {
		encoded, _ := json.Marshal(page)
		if len(encoded) <= protocol.MaxChatFrameBytes {
			break
		}
		page = page[1:]
		start++
	}
	var nextCursor int64
	if len(page) > 0 {
		nextCursor = page[0].Seq
	}
	return &protocol.ChatResult{
		Available:  true,
		AgentKind:  found.adapter.kind(),
		SessionID:  found.sessionID,
		CWD:        found.cwd,
		Events:     page,
		NextCursor: nextCursor,
		HasMore:    start > 0,
	}, nil
}

// chatStreams manages active live JSONL tailers keyed by StreamID.
type chatStreams struct {
	mu     sync.Mutex
	active map[string]context.CancelFunc
	send   func(protocol.Envelope) error
}

func newChatStreams(send func(protocol.Envelope) error) *chatStreams {
	return &chatStreams{active: make(map[string]context.CancelFunc), send: send}
}

func (c *chatStreams) open(request *protocol.StreamOpen) {
	if request == nil || request.StreamID == "" {
		return
	}
	if !protocol.ValidSessionName(request.Session) {
		c.reportClose(request.StreamID, "invalid chat stream request")
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.mu.Lock()
	if _, exists := c.active[request.StreamID]; exists {
		c.mu.Unlock()
		cancel()
		return
	}
	c.active[request.StreamID] = cancel
	c.mu.Unlock()

	go c.run(ctx, request.StreamID, request.Session)
}

func (c *chatStreams) close(id string) {
	c.mu.Lock()
	cancel, ok := c.active[id]
	if ok {
		delete(c.active, id)
	}
	c.mu.Unlock()
	if ok {
		cancel()
	}
}

func (c *chatStreams) closeAll() {
	c.mu.Lock()
	all := c.active
	c.active = make(map[string]context.CancelFunc)
	c.mu.Unlock()
	for _, cancel := range all {
		cancel()
	}
}

func (c *chatStreams) reportClose(id, reason string) {
	_ = c.send(protocol.Envelope{
		Version:     protocol.Version,
		Type:        protocol.MessageStreamClose,
		StreamClose: &protocol.StreamClose{StreamID: id, Reason: reason},
	})
}

func (c *chatStreams) sendBatch(id, agentKind string, events []protocol.ChatEvent, reset bool) error {
	if len(events) == 0 {
		if !reset {
			return nil
		}
		payload, err := json.Marshal(protocol.ChatEventBatch{AgentKind: agentKind, Reset: true, Events: []protocol.ChatEvent{}})
		if err != nil {
			return err
		}
		return c.send(protocol.Envelope{
			Version:    protocol.Version,
			Type:       protocol.MessageStreamData,
			StreamData: &protocol.StreamData{StreamID: id, Data: payload},
		})
	}
	first := true
	for len(events) > 0 {
		batch := []protocol.ChatEvent{events[0]}
		events = events[1:]
		for len(events) > 0 {
			candidate := append(batch, events[0])
			raw, err := json.Marshal(protocol.ChatEventBatch{AgentKind: agentKind, Reset: reset && first, Events: candidate})
			if err != nil || len(raw) > protocol.MaxChatFrameBytes {
				break
			}
			batch = candidate
			events = events[1:]
		}
		payload, err := json.Marshal(protocol.ChatEventBatch{AgentKind: agentKind, Reset: reset && first, Events: batch})
		if err != nil {
			return err
		}
		first = false
		if err := c.send(protocol.Envelope{
			Version:    protocol.Version,
			Type:       protocol.MessageStreamData,
			StreamData: &protocol.StreamData{StreamID: id, Data: payload},
		}); err != nil {
			return err
		}
	}
	return nil
}

func (c *chatStreams) run(ctx context.Context, id, session string) {
	defer func() {
		c.close(id)
	}()
	found, err := discoverSessionChat(ctx, session)
	if err != nil || found.adapter == nil {
		c.reportClose(id, "no supported agent session found")
		return
	}
	var offset int64
	var seq int64
	if found.filePath != "" {
		events, initialOffset, readErr := readAllChatEvents(found.adapter, found.filePath)
		if readErr != nil {
			c.reportClose(id, "cannot open agent chat log")
			return
		}
		offset = initialOffset
		if len(events) > 0 {
			seq = events[len(events)-1].Seq
		}
	}
	var partial []byte
	ticksSinceDiscover := 0
	ticker := time.NewTicker(chatPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		ticksSinceDiscover++
		if found.filePath == "" {
			if ticksSinceDiscover >= 3 {
				ticksSinceDiscover = 0
				next, discErr := discoverSessionChat(ctx, session)
				if discErr == nil {
					if next.adapter == nil {
						c.reportClose(id, "agent session ended")
						return
					}
					if next.filePath != "" {
						events, nextOffset, readErr := readAllChatEvents(next.adapter, next.filePath)
						if readErr == nil {
							found = next
							offset = nextOffset
							partial = nil
							if len(events) > 0 {
								seq = events[len(events)-1].Seq
							} else {
								seq = 0
							}
							if err := c.sendBatch(id, found.adapter.kind(), events, true); err != nil {
								return
							}
						}
					}
				}
			}
			continue
		}
		if ticksSinceDiscover >= 10 {
			ticksSinceDiscover = 0
			next, discErr := discoverSessionChat(ctx, session)
			if discErr == nil {
				if next.adapter == nil {
					c.reportClose(id, "agent session ended")
					return
				}
				if next.filePath != "" && next.filePath != found.filePath {
					events, nextOffset, readErr := readAllChatEvents(next.adapter, next.filePath)
					if readErr == nil {
						found = next
						offset = nextOffset
						partial = nil
						if len(events) > 0 {
							seq = events[len(events)-1].Seq
						} else {
							seq = 0
						}
						if err := c.sendBatch(id, found.adapter.kind(), events, true); err != nil {
							return
						}
						continue
					}
				}
			}
		}
		real, ok := allowedChatPath(found.filePath)
		if !ok {
			c.reportClose(id, "chat log unavailable")
			return
		}
		info, err := os.Stat(real)
		if err != nil {
			continue
		}
		if info.Size() < offset {
			// File was truncated/rotated; reset from beginning.
			offset = 0
			partial = nil
		}
		if info.Size() == offset {
			continue
		}
		file, err := os.Open(real)
		if err != nil {
			continue
		}
		if _, err := file.Seek(offset, io.SeekStart); err != nil {
			_ = file.Close()
			continue
		}
		chunk, err := io.ReadAll(io.LimitReader(file, 1<<20))
		_ = file.Close()
		if err != nil || len(chunk) == 0 {
			continue
		}
		offset += int64(len(chunk))
		buf := append(partial, chunk...)
		partial = nil
		var batch []protocol.ChatEvent
		for {
			idx := bytes.IndexByte(buf, '\n')
			if idx < 0 {
				if len(buf) <= maxChatLineBytes {
					partial = append([]byte(nil), buf...)
				}
				break
			}
			line := bytes.TrimSpace(buf[:idx])
			buf = buf[idx+1:]
			if len(line) > 0 && len(line) <= maxChatLineBytes {
				batch = append(batch, found.adapter.parseLine(line, &seq)...)
			}
		}
		if len(batch) > 0 {
			if err := c.sendBatch(id, found.adapter.kind(), batch, false); err != nil {
				return
			}
		}
	}
}
