import { APIError } from "./api";
import { insertPaths } from "./paste";

export type ChatTool = {
  id?: string;
  name: string;
  summary?: string;
  truncated?: boolean;
  rawBytes?: number;
};

export type ChatDiff = {
  path: string;
  hunks: string;
};

export type ChatEvent = {
  seq: number;
  ts?: number;
  kind: "user" | "assistant" | "thinking" | "tool_call" | "tool_result" | "diff" | "approval" | "status" | string;
  role?: string;
  text?: string;
  tool?: ChatTool;
  diff?: ChatDiff;
};

export type ChatProbeResult = {
  available: boolean;
  agentKind?: string;
  sessionId?: string;
  cwd?: string;
};

export type ChatHistoryResult = ChatProbeResult & {
  events?: ChatEvent[];
  nextCursor?: number;
  hasMore?: boolean;
};

export type ChatEventBatch = {
  agentKind?: string;
  reset?: boolean;
  events: ChatEvent[];
};

export type ViewMode = "cli" | "chat";

export function mergeChatEvents(existing: ChatEvent[], incoming: ChatEvent[]): ChatEvent[] {
  if (incoming.length === 0) return existing;
  const bySeq = new Map<number, ChatEvent>();
  for (const ev of existing) bySeq.set(ev.seq, ev);
  for (const ev of incoming) bySeq.set(ev.seq, ev);
  return Array.from(bySeq.values()).sort((a, b) => a.seq - b.seq);
}

export const composerSubmitDelayMs = 200;

/**
 * Formats multi-line prompt text and optional uploaded file paths for injection
 * into a tmux terminal as two decoupled parts: the body (wrapped in bracketed
 * paste when enabled) and a standalone "\r" submit byte sent after a pause so
 * Claude/Codex TUI paste-burst detection treats "\r" as submit, not newline.
 */
export function formatComposerSubmission(
  text: string,
  uploadedPaths: string[],
  bracketedPaste: boolean,
): { body: string; submit: string } | null {
  const trimmed = text.trim();
  const parts: string[] = [];
  if (uploadedPaths.length > 0) {
    parts.push(insertPaths(uploadedPaths, false).trimEnd());
  }
  if (trimmed) {
    parts.push(trimmed);
  }
  if (parts.length === 0) return null;
  const combined = parts.join(" ");
  const body =
    bracketedPaste && (combined.includes("\n") || uploadedPaths.length > 0)
      ? `\x1b[200~${combined}\x1b[201~`
      : combined;
  return { body, submit: "\r" };
}

export function formatComposerPayload(text: string, uploadedPaths: string[], bracketedPaste: boolean): string {
  const submission = formatComposerSubmission(text, uploadedPaths, bracketedPaste);
  return submission ? `${submission.body}${submission.submit}` : "";
}

export type ChatConnectionState = "connecting" | "live" | "reconnecting" | "closed";

type RequestFn = <T>(path: string, init?: RequestInit) => Promise<T>;

export class ChatConnection {
  private socket: WebSocket | null = null;
  private disposed = false;
  private retryTimer: ReturnType<typeof setTimeout> | null = null;
  private pingTimer: ReturnType<typeof setInterval> | null = null;
  private backoffMs = 1000;

  constructor(
    private readonly deviceId: string,
    private readonly session: string,
    private readonly handlers: {
      onState: (state: ChatConnectionState) => void;
      onBatch: (batch: ChatEventBatch) => void;
    },
    private readonly request: RequestFn,
  ) {}

  start() {
    if (this.disposed) return;
    void this.connect();
  }

  reconnectNow() {
    if (this.disposed) return;
    this.backoffMs = 1000;
    this.clearTimers();
    if (this.socket) {
      this.socket.onclose = null;
      this.socket.onmessage = null;
      this.socket.onerror = null;
      try { this.socket.close(1000, "client reconnect"); } catch { /* ignore */ }
      this.socket = null;
    }
    void this.connect();
  }

  dispose() {
    this.disposed = true;
    this.clearTimers();
    if (this.socket) {
      this.socket.onclose = null;
      this.socket.onmessage = null;
      this.socket.onerror = null;
      try { this.socket.close(1000, "client closed"); } catch { /* ignore */ }
      this.socket = null;
    }
  }

  private clearTimers() {
    if (this.retryTimer) { clearTimeout(this.retryTimer); this.retryTimer = null; }
    if (this.pingTimer) { clearInterval(this.pingTimer); this.pingTimer = null; }
  }

  private scheduleReconnect() {
    if (this.disposed) return;
    this.handlers.onState("reconnecting");
    const delay = this.backoffMs;
    this.backoffMs = Math.min(this.backoffMs * 2, 10000);
    this.retryTimer = setTimeout(() => { void this.connect(); }, delay);
  }

  private async connect() {
    if (this.disposed) return;
    this.clearTimers();
    this.handlers.onState("connecting");
    let ticket: string;
    try {
      const res = await this.request<{ ticket: string }>(
        `/api/v1/devices/${encodeURIComponent(this.deviceId)}/sessions/${encodeURIComponent(this.session)}/chat/ticket`,
        { method: "POST" },
      );
      ticket = res.ticket;
    } catch (error) {
      if (this.disposed) return;
      if (error instanceof APIError && [400, 401, 403, 404, 501].includes(error.status)) {
        this.handlers.onState("closed");
        return;
      }
      this.scheduleReconnect();
      return;
    }
    if (this.disposed) return;
    const proto = location.protocol === "https:" ? "wss:" : "ws:";
    const ws = new WebSocket(`${proto}//${location.host}/ws/v1/chat`, ["sinthmux.v1", `sinthmux.ticket.${ticket}`]);
    this.socket = ws;
    ws.onopen = () => {
      if (this.disposed || this.socket !== ws) return;
      this.backoffMs = 1000;
      this.handlers.onState("live");
      this.pingTimer = setInterval(() => {
        if (ws.readyState === WebSocket.OPEN) {
          ws.send(JSON.stringify({ type: "ping", id: String(Date.now()) }));
        }
      }, 15000);
    };
    ws.onmessage = (event) => {
      if (this.disposed || typeof event.data !== "string") return;
      try {
        const parsed = JSON.parse(event.data) as { type?: string } & Partial<ChatEventBatch>;
        if (parsed.type === "pong") return;
        if (Array.isArray(parsed.events)) {
          this.handlers.onBatch({ agentKind: parsed.agentKind, reset: parsed.reset, events: parsed.events });
        }
      } catch { /* ignore malformed frame */ }
    };
    ws.onclose = (event) => {
      if (this.disposed || this.socket !== ws) return;
      this.clearTimers();
      this.socket = null;
      if (event.code === 1008 || event.code === 1000) {
        this.handlers.onState("closed");
        return;
      }
      this.scheduleReconnect();
    };
    ws.onerror = () => { /* onclose handles reconnect */ };
  }
}
