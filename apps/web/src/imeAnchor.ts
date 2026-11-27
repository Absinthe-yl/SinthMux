// Full-screen TUIs such as Claude Code hide the cursor, and once it is hidden
// xterm.js keeps drawing IME preedit at that stale spot — often the last row,
// where tmux paints its status bar. Chinese input then appears far from the
// app's input box, and on Windows the inline preedit duplicates the IME's own
// composition window. While the cursor is hidden, anchor composition on the
// blank row under the app's last line of output, which is next to its prompt.
import type { Terminal } from "@xterm/xterm";

const HIDE = [0x1b, 0x5b, 0x3f, 0x32, 0x35, 0x6c];
const SHOW = [0x1b, 0x5b, 0x3f, 0x32, 0x35, 0x68];
const SEQ_LEN = HIDE.length;
// Windows IMEs draw their own composition and candidate windows, so the
// terminal's inline preedit would be a second copy at a different spot.
const imeDrawsItself = typeof navigator !== "undefined" && /Windows/i.test(navigator.userAgent);

function lastIndexBytes(haystack: Uint8Array, needle: number[]): number {
  outer: for (let i = haystack.length - needle.length; i >= 0; i--) {
    for (let j = 0; j < needle.length; j++) {
      if (haystack[i + j] !== needle[j]) continue outer;
    }
    return i;
  }
  return -1;
}

export function keepCompositionVisible(term: Terminal, host: HTMLElement): { trackOutput: (data: string | Uint8Array) => void; reset: () => void; dispose: () => void } {
  let hidden = false;
  let frame = 0;
  let tailBytes = new Uint8Array(0);
  let tailText = "";

  const trackOutput = (data: string | Uint8Array) => {
    if (typeof data === "string") {
      const combined = tailText + data;
      const lastHide = combined.lastIndexOf("\x1b[?25l");
      const lastShow = combined.lastIndexOf("\x1b[?25h");
      if (lastHide > lastShow) hidden = true;
      else if (lastShow > lastHide) hidden = false;
      tailText = combined.slice(-(SEQ_LEN - 1));
      tailBytes = new Uint8Array(0);
      return;
    }
    const combined = tailBytes.length > 0 ? new Uint8Array(tailBytes.length + data.length) : data;
    if (tailBytes.length > 0) {
      combined.set(tailBytes, 0);
      combined.set(data, tailBytes.length);
    }
    const lastHide = lastIndexBytes(combined, HIDE);
    const lastShow = lastIndexBytes(combined, SHOW);
    if (lastHide > lastShow) hidden = true;
    else if (lastShow > lastHide) hidden = false;
    tailBytes = combined.slice(-Math.min(combined.length, SEQ_LEN - 1));
    tailText = "";
  };

  const reset = () => {
    hidden = false;
    tailBytes = new Uint8Array(0);
    tailText = "";
  };

  const anchor = () => {
    const rows = term.rows;
    const screen = host.querySelector<HTMLElement>(".xterm-screen");
    const view = host.querySelector<HTMLElement>(".composition-view");
    const area = host.querySelector<HTMLTextAreaElement>(".xterm-helper-textarea");
    if (!screen || !view || rows < 2) return;
    const buffer = term.buffer.active;
    let target = rows - 2;
    // The final row is the tmux status line, never the app's prompt.
    for (let y = rows - 2; y >= 0; y--) {
      const line = buffer.getLine(buffer.baseY + y);
      if (line && line.translateToString(true).trim() !== "") { target = Math.min(y + 1, rows - 2); break; }
    }
    const box = screen.getBoundingClientRect();
    const top = `${Math.round(target * (box.height / rows))}px`;
    const left = "0px";
    if (view.style.display !== (imeDrawsItself ? "none" : "")) view.style.display = imeDrawsItself ? "none" : "";
    if (view.style.top !== top || view.style.left !== left) { view.style.top = top; view.style.left = left; }
    if (area && (area.style.top !== top || area.style.left !== left)) { area.style.top = top; area.style.left = left; }
  };

  // xterm repositions the preedit on every render, so hold our spot each frame
  // until the composition ends.
  const hold = () => { anchor(); frame = requestAnimationFrame(hold); };
  const onStart = (event: CompositionEvent) => {
    const target = event.target as HTMLElement | null;
    if (!hidden || !target?.classList.contains("xterm-helper-textarea")) return;
    cancelAnimationFrame(frame);
    hold();
  };
  const onEnd = () => {
    cancelAnimationFrame(frame);
    frame = 0;
    const view = host.querySelector<HTMLElement>(".composition-view");
    if (view) { view.style.display = ""; view.textContent = ""; }
  };

  host.addEventListener("compositionstart", onStart, true);
  host.addEventListener("compositionend", onEnd, true);
  return {
    trackOutput,
    reset,
    dispose: () => {
      cancelAnimationFrame(frame);
      frame = 0;
      host.removeEventListener("compositionstart", onStart, true);
      host.removeEventListener("compositionend", onEnd, true);
    }
  };
}
