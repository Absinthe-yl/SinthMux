import { CornerDownLeft, Paperclip, X } from "lucide-react";
import { useRef, useState, type ClipboardEvent, type KeyboardEvent } from "react";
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
}: {
  canUpload: boolean;
  readOnly?: boolean;
  busy?: boolean;
  onSend: (text: string, files: File[]) => Promise<void> | void;
}) {
  const [text, setText] = useState("");
  const [files, setFiles] = useState<File[]>([]);
  const fileInput = useRef<HTMLInputElement>(null);
  const textarea = useRef<HTMLTextAreaElement>(null);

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
    setText("");
    setFiles([]);
    await onSend(currentText, currentFiles);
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
    setFiles((prev) => [...prev, ...pasted]);
  };

  return (
    <div className="chat-composer" data-testid="chat-composer">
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
              + {chip.label}
            </button>
          ))}
          {canUpload && (
            <>
              <button
                type="button"
                className="chat-chip attach"
                data-testid="composer-attach"
                onClick={() => fileInput.current?.click()}
              >
                <Paperclip aria-hidden="true" />附加文件/截图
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
      <div className="chat-composer-row">
        <textarea
          ref={textarea}
          rows={2}
          value={text}
          onChange={(event) => setText(event.target.value)}
          onKeyDown={onKeyDown}
          onPaste={onPaste}
          data-testid="composer-input"
          placeholder="像聊天一样输入多行指令或粘贴截图（Enter 发送，Shift+Enter 换行）"
          aria-label="对话指令输入框"
        />
        <button
          type="button"
          className="chat-send-btn"
          data-testid="composer-send"
          disabled={busy || (!text.trim() && files.length === 0)}
          onClick={() => void submit()}
        >
          <CornerDownLeft aria-hidden="true" />发送
        </button>
      </div>
    </div>
  );
}
