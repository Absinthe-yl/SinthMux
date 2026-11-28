import assert from "node:assert/strict";
import { test, before, after } from "node:test";
import { build } from "esbuild";
import { root } from "./modules.mjs";

const { chromium } = await import(process.env.PLAYWRIGHT_MODULE ?? "playwright-core");
let browser;
let bundle;
let styles;

function installDualModeServer(opts = {}) {
  localStorage.clear();
  localStorage.setItem("sinthmux-theme", "dark");
  const capabilities = opts.capabilities ?? ["tmux.sessions.manage", "file.upload.v1", "session.notify.v1", "agent.chat.v1"];
  const server = (window.__dual = {
    capabilities,
    notifications: opts.notifications ?? [{ session: "agent-dev", color: "yellow", message: "请求执行 go test", at: 1000 }],
    terminalSockets: [],
    chatSockets: [],
    clearedNotifications: 0,
    uploadedFiles: [],
    probeAvailable: opts.probeAvailable ?? true,
  });

  window.fetch = async (path, init = {}) => {
    const method = (init.method ?? "GET").toUpperCase();
    if (path === "/api/v1/system/status") {
      return Response.json({ status: "ok", version: "test", authMode: "development", connectedDevices: 1, githubLoginEnabled: false });
    }
    if (path === "/api/v1/devices") {
      return Response.json({
        devices: [
          {
            id: "dev-1",
            name: "macbook-pro",
            platform: "darwin",
            architecture: "arm64",
            status: "online",
            capabilities: server.capabilities,
            notifications: server.notifications,
          },
        ],
      });
    }
    if (path.endsWith("/sessions")) {
      return Response.json({ sessions: [{ name: "agent-dev", windows: 1, attached: false, createdAt: 1 }] });
    }
    if (path.endsWith("/notification") && method === "DELETE") {
      server.clearedNotifications++;
      server.notifications = [];
      return new Response(null, { status: 204 });
    }
    if (path.endsWith("/chat/probe")) {
      return Response.json({ available: server.probeAvailable, agentKind: "claude", sessionId: "s-1", cwd: "/work/demo" });
    }
    if (path.includes("/chat/history")) {
      const url = new URL(path, "http://sinthmux.test");
      const before = Number(url.searchParams.get("before") ?? "0");
      if (before === 2) {
        return Response.json({
          available: true,
          agentKind: "claude",
          events: [{ seq: 1, kind: "user", role: "user", text: "更早的历史提问" }],
          nextCursor: 1,
          hasMore: false,
        });
      }
      return Response.json({
        available: true,
        agentKind: "claude",
        events: [
          { seq: 2, kind: "user", role: "user", text: "帮我修一下测试" },
          {
            seq: 3,
            kind: "tool_call",
            role: "assistant",
            tool: { id: "t1", name: "Edit", summary: "terminal.go" },
            diff: { path: "terminal.go", hunks: "- old()\n+ new()" },
          },
          {
            seq: 4,
            kind: "tool_result",
            role: "system",
            text: "truncated output...",
            tool: { id: "t1", name: "result", truncated: true, rawBytes: 20000 },
          },
          { seq: 5, kind: "assistant", role: "assistant", text: "已经修复完成" },
        ],
        nextCursor: 2,
        hasMore: true,
      });
    }
    if (path.endsWith("/chat/ticket") && method === "POST") {
      return Response.json({ ticket: "chat-ticket-1" });
    }
    if (path.endsWith("/ticket") && method === "POST") {
      return Response.json({ ticket: "term-ticket-1" });
    }
    return Response.json({ error: `unexpected ${method} ${path}` }, { status: 404 });
  };

  class MockWS {
    static OPEN = 1;
    readyState = 0;
    frames = [];
    constructor(url) {
      this.url = String(url);
      const isChat = this.url.includes("/ws/v1/chat");
      if (isChat) server.chatSockets.push(this);
      else server.terminalSockets.push(this);
      setTimeout(() => {
        if (this.readyState !== 0) return;
        this.readyState = 1;
        this.onopen?.();
        if (!isChat) {
          this.onmessage?.({ data: new TextEncoder().encode("\x1b[?2004h$ claude\r\n").buffer });
        }
      }, 0);
    }
    send(data) {
      if (this.readyState !== 1) throw new Error("socket not open");
      this.frames.push(typeof data === "string" ? data : new TextDecoder().decode(new Uint8Array(data)));
    }
    emitText(obj) {
      this.onmessage?.({ data: JSON.stringify(obj) });
    }
    close() {
      this.readyState = 3;
    }
  }
  window.WebSocket = MockWS;
}

before(async () => {
  const result = await build({
    absWorkingDir: root,
    bundle: true,
    write: false,
    format: "iife",
    jsx: "automatic",
    outdir: "test-memory",
    define: { "process.env.NODE_ENV": '"development"' },
    stdin: {
      resolveDir: root,
      loader: "tsx",
      contents: `
        import { StrictMode } from "react";
        import { createRoot } from "react-dom/client";
        import App from "./src/App";
        import "./src/styles.css";
        createRoot(document.getElementById("root")).render(<StrictMode><App /></StrictMode>);
      `,
    },
  });
  bundle = result.outputFiles.find((f) => f.path.endsWith(".js")).text;
  styles = result.outputFiles.find((f) => f.path.endsWith(".css"))?.text ?? "";
  browser = await chromium.launch({ headless: true, ...(process.env.CHROME_BIN ? { executablePath: process.env.CHROME_BIN } : { channel: "chrome" }) });
});

after(async () => {
  await browser?.close();
});

async function openSessionPage(t, opts = {}) {
  const context = await browser.newContext({ viewport: { width: 1280, height: 800 } });
  t.after(() => context.close());
  const page = await context.newPage();
  page.setDefaultTimeout(6000);
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  t.after(() => assert.deepEqual(errors, [], "unexpected browser pageerror"));

  await page.addInitScript(installDualModeServer, opts);
  await page.route("**/*", async (route) => {
    const { pathname, hostname } = new URL(route.request().url());
    if (hostname !== "sinthmux.test") throw new Error("external network blocked");
    if (pathname === "/") {
      return route.fulfill({ contentType: "text/html", body: '<!doctype html><html><head><link rel="stylesheet" href="/app.css"></head><body><div id="root"></div><script src="/app.js"></script></body></html>' });
    }
    if (pathname === "/app.js") return route.fulfill({ contentType: "text/javascript", body: bundle });
    if (pathname === "/app.css") return route.fulfill({ contentType: "text/css", body: styles });
    return route.fulfill({ status: 204 });
  });

  await page.goto("http://sinthmux.test");
  // Expand device & open session
  await page.getByTestId("toggle-macbook-pro").click();
  await page.getByTestId("session-agent-dev").locator(".session-open").click();
  await page.waitForFunction(() => document.querySelector('[data-testid="terminal-state"]')?.dataset.state === "live");
  return page;
}

test("E2E: Phase 1 CLI composer + notify approve & Phase 2 dual-mode hot-switch with live chat stream", async (t) => {
  const page = await openSessionPage(t);

  // 1. NotifyBanner is visible and approve injects "y\r" + clears notification
  await page.getByTestId("terminal-notify-banner").waitFor();
  await page.getByTestId("notify-approve").click();
  await page.waitForFunction(() => window.__dual.clearedNotifications === 1);
  const framesAfterApprove = await page.evaluate(() => window.__dual.terminalSockets.at(-1).frames);
  assert.ok(framesAfterApprove.includes("y\r"), `expected y\\r in terminal frames, got ${JSON.stringify(framesAfterApprove)}`);

  // 2. ChatComposer multiline send uses bracketed paste
  await page.getByTestId("composer-input").fill("第一行\n第二行");
  await page.getByTestId("composer-send").click();
  const framesAfterSend = await page.evaluate(() => window.__dual.terminalSockets.at(-1).frames);
  assert.ok(framesAfterSend.some((f) => f.includes("\x1b[200~第一行\n第二行\x1b[201~\r")), `expected bracketed paste payload, got ${JSON.stringify(framesAfterSend)}`);

  // 3. Hot-switch to Chat Mode (Phase 2) without dropping terminal socket
  const termSocketCountBefore = await page.evaluate(() => window.__dual.terminalSockets.length);
  await page.getByTestId("mode-chat").click();
  await page.getByTestId("chat-view").waitFor();
  assert.ok(await page.getByTestId("chat-diff").isVisible(), "diff card should be visible");
  assert.ok(await page.getByText("已经修复完成").isVisible());

  // 4. Load older history via pagination
  await page.getByTestId("chat-load-more").click();
  await page.getByText("更早的历史提问").waitFor();

  // 5. Push live incremental event over /ws/v1/chat
  await page.waitForFunction(() => window.__dual.chatSockets.length > 0 && window.__dual.chatSockets.at(-1).readyState === 1);
  await page.evaluate(() => {
    window.__dual.chatSockets.at(-1).emitText({
      agentKind: "claude",
      events: [{ seq: 6, kind: "assistant", role: "assistant", text: "实时推送：全部测试通过！" }],
    });
  });
  await page.getByText("实时推送：全部测试通过！").waitFor();

  // 6. Switch back to CLI mode — terminal socket count did not increase (no reconnect!)
  await page.getByTestId("mode-cli").click();
  const termSocketCountAfter = await page.evaluate(() => window.__dual.terminalSockets.length);
  assert.equal(termSocketCountAfter, termSocketCountBefore, "switching modes must keep terminal WebSocket alive");
});

test("E2E: Old connector without agent.chat.v1 hides mode switch but keeps CLI composer", async (t) => {
  const page = await openSessionPage(t, { capabilities: ["tmux.sessions.manage", "file.upload.v1"], notifications: [] });
  assert.equal(await page.getByTestId("mode-chat").count(), 0, "mode switch should be hidden without agent.chat.v1");
  assert.ok(await page.getByTestId("chat-composer").isVisible(), "CLI composer should still work on old connectors");
});
