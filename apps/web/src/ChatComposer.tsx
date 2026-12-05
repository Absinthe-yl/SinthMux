import { ArrowUp, Paperclip, X } from "lucide-react";
import { useCallback, useEffect, useRef, useState, type ClipboardEvent, type DragEvent, type KeyboardEvent } from "react";
import { pasteFiles } from "./paste";

const quickPrompts = [
  { label: "总结 diff", text: "帮我查看 git diff 并总结本次改动" },
  { label: "修复并重测", text: "把刚才失败的测试用例修完再重新跑一遍" },
  { label: "继续", text: "继续" },
];

export default function ChatComposer({
  canUpload,
  readOnly,
  busy,
  onSend,
  onRegisterAttach,
}: {
  canUpload: boolean;
  readOnly?: boolean;
  busy?: boolean;
  onSend: (text: string, files: File[]) => Promise<boolean | void> | boolean | void;
  onRegisterAttach?: (handler: ((files: File[]) => void) | null) => void;
}) {
  const [text, setText] = useState("");
  const [files, setFiles] = useState<File[]>([]);
  const [dragging, setDragging] = useState(false);
  const fileInput = useRef<HTMLInputElement>(null);
  const textarea = useRef<HTMLTextAreaElement>(null);

  const appendFiles = useCallback((incoming: File[]) => {
    if (!canUpload || readOnly || incoming.length === 0) return;
    setFiles((prev) => [...prev, ...incoming]);
    textarea.current?.focus();
  }, [canUpload, readOnly]);

  useEffect(() => {
    if (!onRegisterAttach) return;
    onRegisterAttach(appendFiles);
    return () => onRegisterAttach(null);
  }, [onRegisterAttach, appendFiles]);

  useEffect(() => {
    const el = textarea.current;
    if (!el) return;
    el.style.height = "auto";
    el.style.height = `${Math.min(el.scrollHeight, 140)}px`;
  }, [text]);

  if (readOnly) {
    return (
      <div className="chat-composer readonly" data-testid="chat-composer-readonly">
        当前角色为只读（viewer），仅可查看会话输出，不能发送指令。
      </div>
    );
  }

  const submit = async () => {
    if (busy) return;
    if (!text.trim() && files.length === 0) return;
    const currentText = text;
    const currentFiles = files;
    const ok = await onSend(currentText, currentFiles);
    if (ok !== false) {
      setText("");
      setFiles([]);
    }
  };

  const onKeyDown = (event: KeyboardEvent<HTMLTextAreaElement>) => {
    if (event.key === "Enter" && !event.shiftKey && !event.nativeEvent.isComposing) {
      event.preventDefault();
      void submit();
    }
  };

  const onPaste = (event: ClipboardEvent<HTMLTextAreaElement>) => {
    if (!canUpload) return;
    const pasted = pasteFiles(event.clipboardData);
    if (pasted.length === 0) return;
    event.preventDefault();
    appendFiles(pasted);
  };

  const onDragOver = (event: DragEvent<HTMLDivElement>) => {
    if (!canUpload || !event.dataTransfer?.types.includes("Files")) return;
    event.preventDefault();
    setDragging(true);
  };

  const onDragLeave = (event: DragEvent<HTMLDivElement>) => {
    if (!event.currentTarget.contains(event.relatedTarget as Node | null)) {
      setDragging(false);
    }
  };

  const onDrop = (event: DragEvent<HTMLDivElement>) => {
    setDragging(false);
    const dropped = Array.from(event.dataTransfer?.files ?? []);
    if (!canUpload || dropped.length === 0) return;
    event.preventDefault();
    appendFiles(dropped);
  };

  const canSend = !busy && (text.trim().length > 0 || files.length > 0);

  return (
    <div
      className={`chat-composer${dragging ? " dragging" : ""}`}
      data-testid="chat-composer"
      onDragOver={onDragOver}
      onDragLeave={onDragLeave}
      onDrop={onDrop}
    >
      <div className="chat-composer-bar">
        <div className="chat-quick-chips">
          {quickPrompts.map((chip) => (
            <button
              key={chip.label}
              type="button"
              className="chat-chip"
              onClick={() => {
                setText(chip.text);
                textarea.current?.focus();
              }}
            >
              {chip.label}
            </button>
          ))}
        </div>
        {files.length > 0 && (
          <div className="chat-attachments" data-testid="composer-attachments">
            {files.map((file, idx) => (
              <span className="chat-attachment-chip" key={`${file.name}-${idx}`}>
                <span>{file.name}</span>
                <button
                  type="button"
                  aria-label={`移除 ${file.name}`}
                  onClick={() => setFiles((prev) => prev.filter((_, i) => i !== idx))}
                >
                  <X aria-hidden="true" />
                </button>
              </span>
            ))}
          </div>
        )}
      </div>

      <div className="chat-dock">
        {canUpload && (
          <>
            <button
              type="button"
              className="chat-dock-icon"
              title="附加文件或截图"
              aria-label="附加文件或截图"
              data-testid="composer-attach"
              onClick={() => fileInput.current?.click()}
            >
              <Paperclip aria-hidden="true" />
            </button>
            <input
              ref={fileInput}
              type="file"
              multiple
              hidden
              data-testid="composer-file-input"
              onChange={(event) => {
                const picked = Array.from(event.target.files ?? []);
                event.target.value = "";
                if (picked.length > 0) setFiles((prev) => [...prev, ...picked]);
              }}
            />
          </>
        )}
        <textarea
          ref={textarea}
          rows={1}
          value={text}
          onChange={(event) => setText(event.target.value)}
          onKeyDown={onKeyDown}
          onPaste={onPaste}
          data-testid="composer-input"
          placeholder="输入指令或粘贴截图（Enter 发送，Shift+Enter 换行）"
          aria-label="对话指令输入框"
        />
        <button
          type="button"
          className="chat-send-btn"
          title="发送（Enter）"
          aria-label="发送"
          data-testid="composer-send"
          disabled={!canSend}
          onClick={() => void submit()}
        >
          <ArrowUp aria-hidden="true" />
        </button>
      </div>
    </div>
  );
}
