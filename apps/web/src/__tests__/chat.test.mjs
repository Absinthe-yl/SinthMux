import assert from "node:assert/strict";
import { test } from "node:test";
import { loadModule } from "./modules.mjs";

const { formatComposerPayload, formatComposerSubmission, mergeChatEvents } = await loadModule("chat.ts");
const { createTerminalInputQueue } = await loadModule("terminalKeys.ts");

test("formatComposerSubmission decouples text/bracketed-paste body from standalone CR submit", () => {
  assert.deepEqual(formatComposerSubmission("hello\nworld", [], true), {
    body: "\x1b[200~hello\nworld\x1b[201~",
    submit: "\r",
  });
  assert.deepEqual(formatComposerSubmission("single line", [], true), {
    body: "single line",
    submit: "\r",
  });
  assert.deepEqual(formatComposerSubmission("check this", ["/tmp/a b.png"], true), {
    body: "\x1b[200~'/tmp/a b.png' check this\x1b[201~",
    submit: "\r",
  });
  assert.equal(formatComposerSubmission("   ", [], true), null);
});

test("formatComposerPayload wraps multiline prompts with bracketed paste when enabled", () => {
  assert.equal(formatComposerPayload("hello\nworld", [], true), "\x1b[200~hello\nworld\x1b[201~\r");
  assert.equal(formatComposerPayload("single line", [], true), "single line\r");
  assert.equal(formatComposerPayload("check this", ["/tmp/a b.png"], true), "\x1b[200~'/tmp/a b.png' check this\x1b[201~\r");
  assert.equal(formatComposerPayload("   ", [], true), "");
});

test("createTerminalInputQueue delays standalone CR after text while preserving keystroke order", async (t) => {
  const sent = [];
  const queue = createTerminalInputQueue((data) => sent.push({ data, at: Date.now() }), 80);
  t.after(() => queue.dispose());

  queue.enqueue("h");
  queue.enqueue("i");
  queue.enqueue("\r");
  queue.enqueue("x");

  assert.deepEqual(sent.map((e) => e.data), ["h", "i"]);
  await new Promise((r) => setTimeout(r, 120));
  assert.deepEqual(sent.map((e) => e.data), ["h", "i", "\r", "x"]);
  assert.ok(sent[2].at - sent[1].at >= 65, `expected CR delay >= 65ms, got ${sent[2].at - sent[1].at}ms`);

  // Wait past delayMs, then two consecutive CRs send immediately without waiting for each other.
  await new Promise((r) => setTimeout(r, 100));
  const before = sent.length;
  queue.enqueue("\r");
  queue.enqueue("\r");
  assert.equal(sent.length, before + 2);
  assert.equal(sent.at(-1).data, "\r");
});

test("mergeChatEvents deduplicates by seq and sorts ascending", () => {
  const merged = mergeChatEvents(
    [{ seq: 2, kind: "assistant", text: "second" }],
    [
      { seq: 1, kind: "user", text: "first" },
      { seq: 2, kind: "assistant", text: "second-updated" },
      { seq: 3, kind: "assistant", text: "third" },
    ],
  );
  assert.deepEqual(
    merged.map((e) => [e.seq, e.text]),
    [
      [1, "first"],
      [2, "second-updated"],
      [3, "third"],
    ],
  );
});
