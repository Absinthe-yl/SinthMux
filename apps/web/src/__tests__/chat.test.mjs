import assert from "node:assert/strict";
import { test } from "node:test";
import { loadModule } from "./modules.mjs";

const { formatComposerPayload, mergeChatEvents } = await loadModule("chat.ts");

test("formatComposerPayload wraps multiline prompts with bracketed paste when enabled", () => {
  assert.equal(formatComposerPayload("hello\nworld", [], true), "\x1b[200~hello\nworld\x1b[201~\r");
  assert.equal(formatComposerPayload("single line", [], true), "single line\r");
  assert.equal(formatComposerPayload("check this", ["/tmp/a b.png"], true), "\x1b[200~'/tmp/a b.png' check this\x1b[201~\r");
  assert.equal(formatComposerPayload("   ", [], true), "");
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
