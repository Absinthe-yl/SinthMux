import { ChevronUp, FileCode2, RotateCw, Sparkles, Wrench } from "lucide-react";
import { useCallback, useEffect, useRef, useState, type DragEvent } from "react";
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
  canUpload,
  onDropFiles,
  onSwitchToCLI,
}: {
  deviceId: string;
  session: string;
  agentKind?: string;
  canUpload?: boolean;
  onDropFiles?: (files: File[]) => void;
  onSwitchToCLI: () => void;
}) {
  const { request } = useAPI();
  const [events, setEvents] = useState<ChatEvent[]>([]);
  const [nextCursor, setNextCursor] = useState<number>(0);
  const [hasMore, setHasMore] = useState(false);
  const [loading, setLoading] = useState(true);
  const [loadingMore, setLoadingMore] = useState(false);
  const [loadMoreError, setLoadMoreError] = useState("");
  const [error, setError] = useState("");
  const [streamState, setStreamState] = useState<ChatConnectionState>("connecting");
  const listRef = useRef<HTMLDivElement>(null);
  const connRef = useRef<ChatConnection | null>(null);
  const stickBottom = useRef(true);
  const activeRef = useRef(true);

  const loadInitialHistory = useCallback(() => {
    setLoading(true);
    setError("");
    void request<ChatHistoryResult>(
      `/api/v1/devices/${encodeURIComponent(deviceId)}/sessions/${encodeURIComponent(session)}/chat/history?limit=50`,
    )
      .then((res) => {
        if (!activeRef.current) return;
        setEvents(res.events ?? []);
        setNextCursor(res.nextCursor ?? 0);
        setHasMore(Boolean(res.hasMore));
      })
      .catch((err) => {
        if (!activeRef.current) return;
        setError(err instanceof Error ? err.message : "无法读取会话记录");
      })
      .finally(() => {
        if (activeRef.current) setLoading(false);
      });
  }, [deviceId, session, request]);

  useEffect(() => {
    activeRef.current = true;
    setLoadMoreError("");
    loadInitialHistory();

    const conn = new ChatConnection(
      deviceId,
      session,
      {
        onState: (state) => { if (activeRef.current) setStreamState(state); },
        onBatch: (batch) => {
          if (!activeRef.current) return;
          setEvents((prev) => (batch.reset ? batch.events : mergeChatEvents(prev, batch.events)));
        },
      },
      request,
    );
    connRef.current = conn;
    conn.start();
    return () => {
      activeRef.current = false;
      connRef.current = null;
      conn.dispose();
    };
  }, [deviceId, session, request, loadInitialHistory]);

  useEffect(() => {
    if (stickBottom.current && listRef.current) {
      listRef.current.scrollTop = listRef.current.scrollHeight;
    }
  }, [events]);

  const loadOlder = async () => {
    if (!hasMore || loadingMore || nextCursor <= 0) return;
    setLoadingMore(true);
    setLoadMoreError("");
    stickBottom.current = false;
    try {
      const res = await request<ChatHistoryResult>(
        `/api/v1/devices/${encodeURIComponent(deviceId)}/sessions/${encodeURIComponent(session)}/chat/history?before=${nextCursor}&limit=50`,
      );
      setEvents((prev) => mergeChatEvents(res.events ?? [], prev));
      setNextCursor(res.nextCursor ?? 0);
      setHasMore(Boolean(res.hasMore));
    } catch (err) {
      setLoadMoreError(err instanceof Error ? err.message : "加载更早消息失败");
    } finally {
      setLoadingMore(false);
    }
  };

  const onDragOver = (event: DragEvent<HTMLDivElement>) => {
    if (canUpload && onDropFiles && event.dataTransfer?.types.includes("Files")) {
      event.preventDefault();
    }
  };

  const onDrop = (event: DragEvent<HTMLDivElement>) => {
    const files = Array.from(event.dataTransfer?.files ?? []);
    if (canUpload && onDropFiles && files.length > 0) {
      event.preventDefault();
      onDropFiles(files);
    }
  };

  return (
    <div
      className="chat-view"
      data-testid="chat-view"
      ref={listRef}
      onDragOver={onDragOver}
      onDrop={onDrop}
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
          {(streamState === "closed" || streamState === "reconnecting") && (
            <button
              type="button"
              className="chat-reconnect-btn"
              data-testid="chat-reconnect"
              onClick={() => connRef.current?.reconnectNow()}
            >
              <RotateCw aria-hidden="true" />重新连接
            </button>
          )}
        </div>

        {hasMore && (
          <button type="button" className="chat-load-more" data-testid="chat-load-more" disabled={loadingMore} onClick={() => void loadOlder()}>
            <ChevronUp aria-hidden="true" />{loadingMore ? "加载中…" : "加载更早消息"}
          </button>
        )}
        {loadMoreError && (
          <div className="chat-load-error" data-testid="chat-load-more-error" role="alert">
            <span>{loadMoreError}</span>
            <button type="button" className="text-button" onClick={() => void loadOlder()}>重试</button>
          </div>
        )}

        {loading && <div className="chat-empty">正在读取 Agent 对话历史…</div>}
        {!loading && error && (
          <div className="chat-empty error" data-testid="chat-history-error" role="alert">
            <span>{error}</span>{" "}
            <button type="button" className="text-button" data-testid="chat-retry-history" onClick={loadInitialHistory}>重试</button>
          </div>
        )}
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
