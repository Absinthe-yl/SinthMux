import { Bell, Check, X } from "lucide-react";

export type SessionNotice = {
  session: string;
  color: string;
  message: string;
  at: number;
};

export default function NotifyBanner({
  notification,
  readOnly,
  onInject,
  onDismiss,
}: {
  notification: SessionNotice;
  readOnly?: boolean;
  onInject: (data: string) => void;
  onDismiss: () => void;
}) {
  const color = ["blue", "green", "yellow", "red"].includes(notification.color) ? notification.color : "blue";
  const respond = (seq: string) => {
    onInject(seq);
    onDismiss();
  };
  return (
    <div className={`notify-banner notify-${color}`} data-testid="terminal-notify-banner" role="status">
      <div className="notify-banner-main">
        <span className={`notify-badge ${color}`}><Bell aria-hidden="true" />待确认</span>
        <span className="notify-banner-text">{notification.message || "会话有新提醒"}</span>
      </div>
      <div className="notify-banner-actions">
        {!readOnly && (
          <>
            <button type="button" className="notify-approve" data-testid="notify-approve" onClick={() => respond("y\r")}>
              <Check aria-hidden="true" />允许 (y)
            </button>
            <button type="button" className="notify-reject" data-testid="notify-reject" onClick={() => respond("n\r")}>
              拒绝 (n)
            </button>
            <button type="button" className="notify-reject" data-testid="notify-interrupt" onClick={() => respond("\x03")}>
              中断 (^C)
            </button>
          </>
        )}
        <button type="button" className="icon-only" title="忽略提醒" aria-label="忽略提醒" data-testid="notify-dismiss" onClick={onDismiss}>
          <X aria-hidden="true" />
        </button>
      </div>
    </div>
  );
}
