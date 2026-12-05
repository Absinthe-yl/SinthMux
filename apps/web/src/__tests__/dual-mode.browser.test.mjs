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
    historyFailure: opts.historyFailure ?? null,
    loadMoreFailure: opts.loadMoreFailure ?? null,
    ticketFailure: null,
    historyDelayMs: 0,
    scrollbackRequests: [],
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
        if (server.loadMoreFailure) {
          return Response.json({ error: server.loadMoreFailure.error }, { status: server.loadMoreFailure.status });
        }
        return Response.json({
          available: true,
          agentKind: "claude",
          events: [{ seq: 1, kind: "user", role: "user", text: "更早的历史提问" }],
          nextCursor: 1,
          hasMore: false,
        });
      }
      if (server.historyFailure) {
        return Response.json({ error: server.historyFailure.error }, { status: server.historyFailure.status });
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
      if (server.ticketFailure) return Response.json({ error: "offline" }, { status: server.ticketFailure });
      return Response.json({ ticket: "term-ticket-1" });
    }
    if (path.includes("/scrollback")) {
      server.scrollbackRequests.push(path);
      const content = "exported line 1\nexported line 2\n";
      return new Response(content, {
        status: 200,
        headers: { "Content-Type": "text/plain", "X-Sinthmux-Export-Size": String(content.length) },
      });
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
  const context = await browser.newContext({ viewport: { width: 1280, height: 800 }, ...(opts.contextOptions ?? {}) });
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
      return route.fulfill({ contentType: "text/html", body: '<!doctype html><html><head><meta name="viewport" content="width=device-width, initial-scale=1.0"><link rel="stylesheet" href="/app.css"></head><body><div id="root"></div><script src="/app.js"></script></body></html>' });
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

  // 2. ChatComposer multiline send uses decoupled bracketed paste + standalone CR frame (Known-1)
  await page.getByTestId("composer-input").fill("第一行\n第二行");
  await page.getByTestId("composer-send").click();
  await page.waitForFunction(() => {
    const frames = window.__dual.terminalSockets.at(-1).frames;
    const idx = frames.indexOf("\x1b[200~第一行\n第二行\x1b[201~");
    return idx >= 0 && frames[idx + 1] === "\r";
  });
  const framesAfterSend = await page.evaluate(() => window.__dual.terminalSockets.at(-1).frames);
  assert.ok(framesAfterSend.includes("\x1b[200~第一行\n第二行\x1b[201~"), `expected decoupled bracketed paste body, got ${JSON.stringify(framesAfterSend)}`);
  assert.ok(!framesAfterSend.some((f) => f.includes("\x1b[201~\r")), "body and trailing CR must not be combined in one frame");

  // 3. Hot-switch to Chat Mode (Phase 2) without dropping terminal socket
  const termSocketCountBefore = await page.evaluate(() => window.__dual.terminalSockets.length);
  await page.getByTestId("mode-chat").click();
  await page.getByTestId("chat-view").waitFor();
  await page.getByTestId("chat-diff").waitFor();
  await page.getByText("已经修复完成").waitFor();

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

test("Known-2, Known-3, Known-6d & R1-8: 1280x800 终端视口不裁切底部行，初始 WS 携带真实尺寸，快捷键栏不横向溢出", async (t) => {
  const page = await openSessionPage(t, { capabilities: ["tmux.sessions.manage", "file.upload.v1", "terminal.export.v1", "agent.chat.v1"], notifications: [] });
  const wsUrl = await page.evaluate(() => window.__dual.terminalSockets.at(-1).url);
  assert.match(wsUrl, /\?cols=\d+&rows=\d+$/, `WS URL should carry initial cols/rows, got ${wsUrl}`);
  assert.doesNotMatch(wsUrl, /\?cols=80&rows=24$/, "1280x800 should not open at hardcoded 80x24");

  const checkNoClip = async (label) => {
    const m = await page.evaluate(() => {
      const host = document.querySelector(".terminal-viewport-host").getBoundingClientRect();
      const screen = document.querySelector(".xterm-screen").getBoundingClientRect();
      return { hostBottom: host.bottom, screenBottom: screen.bottom, hostRight: host.right, screenRight: screen.right };
    });
    assert.ok(m.screenBottom <= m.hostBottom + 1, `${label}: xterm-screen bottom (${m.screenBottom}) clipped by host (${m.hostBottom})`);
    assert.ok(m.screenRight <= m.hostRight + 1, `${label}: xterm-screen right (${m.screenRight}) clipped by host (${m.hostRight})`);
  };

  await checkNoClip("composer ON");
  // Toggle keybar ON and verify both symbols & tmux fit without horizontal overflow
  await page.getByRole("button", { name: "快捷键栏" }).click();
  await page.locator(".terminal-keys").waitFor();
  await checkNoClip("composer ON + keybar ON");

  for (const tabName of ["符号", "tmux"]) {
    await page.getByRole("tab", { name: tabName }).click();
    const overflow = await page.evaluate(() => {
      const row = document.querySelector(".key-row");
      return row.scrollWidth - row.clientWidth;
    });
    assert.ok(overflow <= 1, `key-row (${tabName}) at 1280x800 overflow=${overflow}px`);
  }
});

test("R1-2, R1-7, R1-9, R1-12 & Known-6e: 断线保留输入、菜单 Esc/外点关闭、Chat 报错重试重连、短屏无滚动、快速 probe 启用聊天", async (t) => {
  const page = await openSessionPage(t, {
    capabilities: ["tmux.sessions.manage", "file.upload.v1", "terminal.export.v1", "agent.chat.v1"],
    notifications: [],
    probeAvailable: false,
    historyFailure: { status: 503, error: "history temporarily unavailable" },
    loadMoreFailure: { status: 503, error: "loadMore failed" },
  });

  // Known-6e: Initially disabled, then probe flips true and enables within 2s
  assert.equal(await page.getByTestId("mode-chat").isDisabled(), true);
  await page.evaluate(() => { window.__dual.probeAvailable = true; });
  await page.waitForFunction(() => !document.querySelector('[data-testid="mode-chat"]').disabled, undefined, { timeout: 3000 });

  // R1-7: Export menu closes on Escape and outside click
  await page.getByTestId("terminal-export").click();
  await page.locator(".export-options").waitFor();
  await page.keyboard.press("Escape");
  assert.equal(await page.locator(".export-options").count(), 0);
  await page.getByTestId("terminal-export").click();
  await page.locator(".export-options").waitFor();
  await page.locator(".terminal-heading").click();
  assert.equal(await page.locator(".export-options").count(), 0);

  // R1-2: Disconnected WS keeps composer text instead of wiping it
  await page.getByTestId("composer-input").fill("断线不丢失内容");
  await page.evaluate(() => { window.__dual.terminalSockets.at(-1).readyState = 3; });
  await page.getByTestId("composer-send").click();
  assert.equal(await page.getByTestId("composer-input").inputValue(), "断线不丢失内容");

  // R1-9: ChatView initial history error -> retry -> loadMore error -> WS close reconnect button
  await page.getByTestId("mode-chat").click();
  await page.getByTestId("chat-history-error").waitFor();
  await page.evaluate(() => { window.__dual.historyFailure = null; });
  await page.getByTestId("chat-retry-history").click();
  await page.getByText("已经修复完成").waitFor();

  await page.getByTestId("chat-load-more").click();
  await page.getByTestId("chat-load-more-error").waitFor();
  await page.evaluate(() => { window.__dual.loadMoreFailure = null; });
  await page.getByTestId("chat-load-more-error").getByRole("button", { name: "重试" }).click();
  await page.getByText("更早的历史提问").waitFor();

  await page.waitForFunction(() => window.__dual.chatSockets.length > 0 && window.__dual.chatSockets.at(-1).readyState === 1);
  await page.evaluate(() => { window.__dual.chatSockets.at(-1).onclose?.({ code: 1008, reason: "closed" }); });
  await page.getByTestId("chat-reconnect").waitFor();
  const prevChatSockets = await page.evaluate(() => window.__dual.chatSockets.length);
  await page.getByTestId("chat-reconnect").click();
  await page.waitForFunction((n) => window.__dual.chatSockets.length > n && window.__dual.chatSockets.at(-1).readyState === 1, prevChatSockets);

  // R1-12: Drop file in Chat mode attaches to ChatComposer
  await page.evaluate(() => {
    const dt = new DataTransfer();
    dt.items.add(new File(["hello"], "dropped.txt", { type: "text/plain" }));
    document.querySelector('[data-testid="chat-view"]').dispatchEvent(new DragEvent("drop", { bubbles: true, cancelable: true, dataTransfer: dt }));
  });
  await page.getByTestId("composer-attachments").getByText("dropped.txt").waitFor();

  // R1-12: Short desktop 1280x600 does not overflow document height
  await page.setViewportSize({ width: 1280, height: 600 });
  const scrollH = await page.evaluate(() => document.documentElement.scrollHeight);
  assert.ok(scrollH <= 600, `1280x600 should not produce page vertical scroll, got scrollHeight=${scrollH}`);

  // R1-12: Mobile viewport more-menu has 1000/10000/all export buttons
  await page.setViewportSize({ width: 390, height: 844 });
  await page.getByRole("button", { name: "更多操作" }).click();
  await page.getByTestId("mobile-export-1000").waitFor();
  await page.getByTestId("mobile-export-10000").waitFor();
  await page.getByTestId("mobile-export-all").waitFor();
});

test("M3 patch: sendComposer 在 200ms 提交延迟期间断线时保留输入并提示未能触发提交", async (t) => {
  const page = await openSessionPage(t, { notifications: [] });
  await page.evaluate(() => {
    window.__droppedWs = window.__dual.terminalSockets.at(-1);
  });
  await page.getByTestId("composer-input").fill("重要提示词不能丢失");
  await page.getByTestId("composer-send").click();

  // Drop the terminal WebSocket ~40ms into the 200ms composerSubmitDelayMs pause
  // and prevent instantaneous mock reconnect before the 200ms timer fires.
  await page.waitForTimeout(40);
  await page.evaluate(() => {
    window.__dual.ticketFailure = 503;
    const ws = window.__droppedWs;
    ws.close();
    ws.onclose?.({ code: 1006, reason: "" });
  });

  await page.waitForFunction(() => {
    const el = document.querySelector('[data-testid="terminal-state"]');
    return el?.textContent?.includes("未能触发提交");
  }, undefined, { timeout: 2000 });

  const stateText = await page.getByTestId("terminal-state").innerText();
  assert.match(stateText, /连接已断开，输入可能已发送但未能触发提交/);
  assert.equal(await page.getByTestId("composer-input").inputValue(), "重要提示词不能丢失");

  const frames = await page.evaluate(() => window.__droppedWs.frames);
  assert.ok(frames.includes("重要提示词不能丢失"), `expected body frame, got ${JSON.stringify(frames)}`);
  assert.ok(!frames.includes("\r"), `CR must not be sent after WS drop, got ${JSON.stringify(frames)}`);
});

test("M3 patch2: 移动端 390x844 sendCommand 断线时可见展示 transfer 警告、不横向溢出并恢复命令输入", async (t) => {
  const page = await openSessionPage(t, {
    notifications: [],
    contextOptions: { viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true },
  });

  // Compact normal state hides .state-label on <= 600px
  const initialLabelDisplay = await page.evaluate(() => {
    const label = document.querySelector('[data-testid="terminal-state"] .state-label');
    return getComputedStyle(label).display;
  });
  assert.equal(initialLabelDisplay, "none", "normal connected label should stay compact on mobile");

  await page.evaluate(() => {
    window.__droppedWs = window.__dual.terminalSockets.at(-1);
  });

  const cmdInput = page.locator(".command-line input");
  await cmdInput.waitFor();
  await cmdInput.fill("echo hello");
  await page.locator('.command-line button[type="submit"]').click();

  await page.waitForTimeout(40);
  await page.evaluate(() => {
    window.__dual.ticketFailure = 503;
    const ws = window.__droppedWs;
    ws.close();
    ws.onclose?.({ code: 1006, reason: "" });
  });

  await page.waitForFunction(() => {
    const state = document.querySelector('[data-testid="terminal-state"]');
    const label = state?.querySelector(".state-label");
    return Boolean(state?.classList.contains("has-transfer") && label?.innerText?.includes("未能触发提交"));
  }, undefined, { timeout: 2000 });

  const metrics = await page.evaluate(() => {
    const state = document.querySelector('[data-testid="terminal-state"]');
    const label = state.querySelector(".state-label");
    const rect = state.getBoundingClientRect();
    const labelRect = label.getBoundingClientRect();
    return {
      hasTransferClass: state.classList.contains("has-transfer"),
      display: getComputedStyle(label).display,
      innerText: label.innerText,
      stateRight: rect.right,
      labelWidth: labelRect.width,
      labelHeight: labelRect.height,
      docScrollWidth: document.documentElement.scrollWidth,
    };
  });

  assert.equal(metrics.hasTransferClass, true);
  assert.notEqual(metrics.display, "none", "transfer warning label must be visible on mobile");
  assert.match(metrics.innerText, /连接已断开，输入可能已发送但未能触发提交，请重连后确认或按 Enter 提交/);
  assert.ok(metrics.labelWidth > 0 && metrics.labelHeight > 0, "transfer warning label must have positive bounding box");
  assert.ok(metrics.stateRight <= 390, `terminal-state overflowed 390px: right=${metrics.stateRight}`);
  assert.ok(metrics.docScrollWidth <= 390, `document horizontally overflowed 390px: scrollWidth=${metrics.docScrollWidth}`);
  assert.equal(await cmdInput.inputValue(), "echo hello", "failed command should be restored in .command-line input");

  const frames = await page.evaluate(() => window.__droppedWs.frames);
  assert.ok(frames.includes("echo hello"), `expected command frame, got ${JSON.stringify(frames)}`);
  assert.ok(!frames.includes("\r"), `CR must not be sent after WS drop, got ${JSON.stringify(frames)}`);
});

test("M3 patch3: 桌面 1280x800 与移动端 390x844 工具栏弹出菜单可真实点击，不被 xterm-screen 遮挡", async (t) => {
  // Desktop 1280x800: export-10000 & export-all must receive real clicks above .xterm-screen
  const desktopPage = await openSessionPage(t, {
    capabilities: ["tmux.sessions.manage", "file.upload.v1", "terminal.export.v1", "agent.chat.v1"],
    notifications: [],
    contextOptions: { viewport: { width: 1280, height: 800 } },
  });

  await desktopPage.getByTestId("terminal-export").click();
  await desktopPage.getByTestId("export-10000").click();
  await desktopPage.waitForFunction(() => window.__dual.scrollbackRequests.some((p) => new URL(p, "http://sinthmux.test").searchParams.get("lines") === "10000"));

  await desktopPage.getByTestId("terminal-export").click();
  await desktopPage.getByTestId("export-all").click();
  await desktopPage.waitForFunction(() => window.__dual.scrollbackRequests.some((p) => new URL(p, "http://sinthmux.test").searchParams.get("lines") === "all"));

  const desktopScrollbacks = await desktopPage.evaluate(() => window.__dual.scrollbackRequests.map((p) => new URL(p, "http://sinthmux.test").searchParams.get("lines")));
  assert.deepEqual(desktopScrollbacks, ["10000", "all"]);

  // Mobile 390x844 (hasTouch: true, isMobile: true): .mobile-more-menu items must receive real clicks
  const mobilePage = await openSessionPage(t, {
    capabilities: ["tmux.sessions.manage", "file.upload.v1", "terminal.export.v1", "agent.chat.v1"],
    notifications: [],
    contextOptions: { viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true },
  });

  assert.equal(await mobilePage.getByTestId("chat-composer").count(), 0, "chat-composer should start hidden on touch devices");
  await mobilePage.getByRole("button", { name: "更多操作" }).click();
  await mobilePage.getByRole("menuitem", { name: "显示对话输入栏" }).click();
  await mobilePage.getByTestId("chat-composer").waitFor();

  for (const lines of ["1000", "10000", "all"]) {
    await mobilePage.getByRole("button", { name: "更多操作" }).click();
    await mobilePage.getByTestId(`mobile-export-${lines}`).click();
    await mobilePage.waitForFunction((expected) => window.__dual.scrollbackRequests.some((p) => new URL(p, "http://sinthmux.test").searchParams.get("lines") === expected), lines);
  }

  const mobileScrollbacks = await mobilePage.evaluate(() => window.__dual.scrollbackRequests.map((p) => new URL(p, "http://sinthmux.test").searchParams.get("lines")));
  assert.deepEqual(mobileScrollbacks, ["1000", "10000", "all"]);
});
