import { ChevronUp, FileCode2, Sparkles, Wrench } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { useAPI } from "./QueryScope";
import {
  ChatConnection,
  mergeChatEvents,
  type ChatConnectionState,
  type ChatEvent,
  type ChatHistoryResult,
} from "./chat";

export default function ChatView({
  deviceId,
  session,
  agentKind,
  onSwitchToCLI,
}: {
  deviceId: string;
  session: string;
  agentKind?: string;
  onSwitchToCLI: () => void;
}) {
  const { request } = useAPI();
  const [events, setEvents] = useState<ChatEvent[]>([]);
  const [nextCursor, setNextCursor] = useState<number>(0);
  const [hasMore, setHasMore] = useState(false);
  const [loading, setLoading] = useState(true);
  const [loadingMore, setLoadingMore] = useState(false);
  const [error, setError] = useState("");
  const [streamState, setStreamState] = useState<ChatConnectionState>("connecting");
  const listRef = useRef<HTMLDivElement>(null);
  const stickBottom = useRef(true);

  useEffect(() => {
    let active = true;
    setLoading(true);
    setError("");
    void request<ChatHistoryResult>(
      `/api/v1/devices/${encodeURIComponent(deviceId)}/sessions/${encodeURIComponent(session)}/chat/history?limit=50`,
    )
      .then((res) => {
        if (!active) return;
        setEvents(res.events ?? []);
        setNextCursor(res.nextCursor ?? 0);
        setHasMore(Boolean(res.hasMore));
      })
      .catch((err) => {
        if (!active) return;
        setError(err instanceof Error ? err.message : "无法读取会话记录");
      })
      .finally(() => {
        if (active) setLoading(false);
      });

    const conn = new ChatConnection(
      deviceId,
      session,
      {
        onState: (state) => { if (active) setStreamState(state); },
        onBatch: (batch) => {
          if (!active) return;
          setEvents((prev) => (batch.reset ? batch.events : mergeChatEvents(prev, batch.events)));
        },
      },
      request,
    );
    conn.start();
    return () => {
      active = false;
      conn.dispose();
    };
  }, [deviceId, session, request]);

  useEffect(() => {
    if (stickBottom.current && listRef.current) {
      listRef.current.scrollTop = listRef.current.scrollHeight;
    }
  }, [events]);

  const loadOlder = async () => {
    if (!hasMore || loadingMore || nextCursor <= 0) return;
    setLoadingMore(true);
    stickBottom.current = false;
    try {
      const res = await request<ChatHistoryResult>(
        `/api/v1/devices/${encodeURIComponent(deviceId)}/sessions/${encodeURIComponent(session)}/chat/history?before=${nextCursor}&limit=50`,
      );
      setEvents((prev) => mergeChatEvents(res.events ?? [], prev));
      setNextCursor(res.nextCursor ?? 0);
      setHasMore(Boolean(res.hasMore));
    } catch { /* keep existing */ } finally {
      setLoadingMore(false);
    }
  };

  return (
    <div
      className="chat-view"
      data-testid="chat-view"
      ref={listRef}
      onClick={(event) => {
        const target = event.target as HTMLElement | null;
        if (target && !target.closest("button, summary, a, pre") && document.activeElement instanceof HTMLElement) {
          document.activeElement.blur();
        }
      }}
      onScroll={() => {
        const el = listRef.current;
        if (!el) return;
        stickBottom.current = el.scrollHeight - el.scrollTop - el.clientHeight < 60;
      }}
    >
      <div className="chat-stream">
        <div className="chat-status-pill">
          <span className={`chat-live-dot${streamState === "live" ? " live" : ""}`} aria-hidden="true" />
          <Sparkles aria-hidden="true" />
          <span>{agentKind ? agentKind.toUpperCase() : "AGENT"} · {streamState === "live" ? "实时同步" : streamState === "connecting" ? "连接中…" : streamState === "reconnecting" ? "重连中…" : "已断开"}</span>
        </div>

        {hasMore && (
          <button type="button" className="chat-load-more" data-testid="chat-load-more" disabled={loadingMore} onClick={() => void loadOlder()}>
            <ChevronUp aria-hidden="true" />{loadingMore ? "加载中…" : "加载更早消息"}
          </button>
        )}

        {loading && <div className="chat-empty">正在读取 Agent 对话历史…</div>}
        {!loading && error && <div className="chat-empty error">{error}</div>}
        {!loading && !error && events.length === 0 && (
          <div className="chat-empty">暂无结构化对话记录，在下方输入框发送指令即可开始。</div>
        )}

        {events.map((ev) => {
          if (ev.kind === "user") {
            return (
              <div key={ev.seq} className="chat-msg user" data-testid="chat-msg-user">
                <div className="chat-bubble user">{ev.text}</div>
              </div>
            );
          }
          if (ev.kind === "thinking") {
            return (
              <details key={ev.seq} className="chat-card thinking">
                <summary>思考过程</summary>
                <pre>{ev.text}</pre>
              </details>
            );
          }
          if (ev.kind === "tool_call") {
            return (
              <details key={ev.seq} className="chat-card tool" open={Boolean(ev.diff)}>
                <summary>
                  {ev.diff ? <FileCode2 aria-hidden="true" /> : <Wrench aria-hidden="true" />}
                  <strong>{ev.tool?.name ?? "工具调用"}</strong>
                  {ev.tool?.summary && <span className="chat-tool-summary">{ev.tool.summary}</span>}
                </summary>
                {ev.diff && (
                  <pre className="chat-diff" data-testid="chat-diff">
                    {ev.diff.hunks.split("\n").map((line, i) => (
                      <span key={i} className={line.startsWith("+") ? "diff-add" : line.startsWith("-") ? "diff-del" : ""}>
                        {line}{"\n"}
                      </span>
                    ))}
                  </pre>
                )}
              </details>
            );
          }
          if (ev.kind === "tool_result") {
            return (
              <details key={ev.seq} className="chat-card result">
                <summary>
                  <span>工具输出</span>
                  {ev.tool?.truncated && <span className="chat-truncated-tag">已截断</span>}
                </summary>
                <pre>{ev.text}</pre>
                {ev.tool?.truncated && (
                  <button type="button" className="chat-switch-link" onClick={onSwitchToCLI}>
                    切回 CLI 操控查看完整输出
                  </button>
                )}
              </details>
            );
          }
          return (
            <div key={ev.seq} className="chat-msg assistant" data-testid="chat-msg-assistant">
              <div className="chat-bubble assistant">{ev.text}</div>
            </div>
          );
        })}
      </div>
    </div>
  );
}
