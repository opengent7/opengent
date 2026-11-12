import { createHash } from "node:crypto";

import { expect } from "@playwright/test";
import type { Locator, Page, TestInfo } from "@playwright/test";

// T3 downloads its headless Chrome (about 100 MB) on the first browser tab of an instance and answers the
// preview stream with 503 until the install finishes; on a slow link that takes minutes, not seconds.
const PREVIEW_START_TIMEOUT_MS = Number(process.env.E2E_PREVIEW_START_TIMEOUT_MS ?? 15 * 60_000);

/* eslint-disable no-await-in-loop -- Stream samples must be sent and observed in order. */

type TerminalEvent = {
  at: number;
  direction: "in" | "out";
  socket: number;
  text: string;
};

type TerminalRecorder = {
  cspViolations: number;
  events: TerminalEvent[];
};

type PreviewFrame = {
  at: number;
  fingerprint: string;
  jpeg?: Buffer;
  pixels?: RGB[];
};

type PreviewInputEvent = {
  at: number;
  message: Record<string, unknown>;
};

type RGB = [number, number, number];

const terminalRecorders = new WeakMap<Page, TerminalRecorder>();
const terminalsOpened = new WeakSet<Page>();

function payloadBuffer(payload: string | Buffer): Buffer {
  return typeof payload === "string" ? Buffer.from(payload) : payload;
}

function stringsIn(value: unknown): string[] {
  if (typeof value === "string") return [value];
  if (Array.isArray(value)) return value.flatMap(stringsIn);
  if (value && typeof value === "object") {
    return Object.values(value).flatMap(stringsIn);
  }
  return [];
}

function terminalPayloadText(payload: string | Buffer): string {
  const raw = payloadBuffer(payload).toString("utf8");
  try {
    const parsed = JSON.parse(raw) as unknown;
    if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
      const record = parsed as Record<string, unknown>;
      const data = ["data", "payload", "input", "output", "text", "chunk", "content"]
        .filter((key) => key in record)
        .flatMap((key) => stringsIn(record[key]));
      if (data.length > 0) return data.join("");
    }
    return stringsIn(parsed).join("");
  } catch {
    // The terminal transport may use a small binary envelope around UTF-8 data.
    // Keeping the decoded bytes in memory still lets unique markers span frames.
    return raw;
  }
}

function isInstanceSocket(socketURL: string): boolean {
  try {
    const url = new URL(socketURL);
    return (
      !url.pathname.includes("preview-stream") &&
      (url.hostname.startsWith("ins_") || url.hostname.endsWith("env.localhost"))
    );
  } catch {
    return false;
  }
}

/** Arm terminal frame observation before entering or reopening an instance. */
export function armTerminal(page: Page): void {
  terminalsOpened.delete(page);
  const existing = terminalRecorders.get(page);
  if (existing) return;

  const recorder: TerminalRecorder = { cspViolations: 0, events: [] };
  let nextSocket = 0;
  page.on("console", (message) => {
    if (
      /Content Security Policy|violates.*policy|Refused to.*(?:connect|frame|script|style|worker)/i.test(
        message.text(),
      )
    ) {
      recorder.cspViolations++;
    }
  });
  page.on("websocket", (socket) => {
    if (!isInstanceSocket(socket.url())) return;
    const socketID = nextSocket++;
    socket.on("framesent", ({ payload }) => {
      recorder.events.push({
        at: performance.now(),
        direction: "out",
        socket: socketID,
        text: terminalPayloadText(payload),
      });
    });
    socket.on("framereceived", ({ payload }) => {
      recorder.events.push({
        at: performance.now(),
        direction: "in",
        socket: socketID,
        text: terminalPayloadText(payload),
      });
    });
  });
  terminalRecorders.set(page, recorder);
}

function terminalRecorder(page: Page): TerminalRecorder {
  const recorder = terminalRecorders.get(page);
  if (!recorder) {
    throw new Error("armTerminal(page) must be called before entering or reopening the instance");
  }
  return recorder;
}

async function terminalSurface(
  page: Page,
  allowGenericCanvas = false,
): Promise<Locator | undefined> {
  const selectors = [
    ".xterm-screen",
    "[data-terminal] canvas, .terminal canvas, [class*='terminal'] canvas, [class*='ghostty'] canvas",
    "[data-terminal]",
  ];
  if (allowGenericCanvas) selectors.push("canvas");
  for (const selector of selectors) {
    const candidates = page.locator(selector);
    for (let index = (await candidates.count()) - 1; index >= 0; index--) {
      const candidate = candidates.nth(index);
      if (await candidate.isVisible()) return candidate;
    }
  }
  return undefined;
}

const terminalFocused = (page: Page) =>
  page.evaluate(
    () =>
      document.activeElement?.closest(
        "[data-terminal], .xterm, [class*='terminal'], [class*='ghostty']",
      ) != null,
  );

async function focusSurface(page: Page, surface: Locator) {
  await surface.evaluate((element) => element.setAttribute("data-e2e-terminal-surface", ""));
  // A new thread draft focuses its composer shortly after it renders, which can take the focus
  // back after the click. Require the terminal to keep focus for a moment, re-clicking if needed.
  for (let attempt = 0; attempt < 5; attempt++) {
    await surface.click();
    await page.waitForTimeout(750);
    if (await terminalFocused(page)) return true;
  }
  return false;
}

async function ensureTerminalOpen(page: Page): Promise<Locator> {
  let surface = await terminalSurface(page, terminalsOpened.has(page));
  // A matching element can be visible before the drawer is open; only a focused terminal counts.
  // Otherwise keystrokes fall through to the chat composer and send the command as a message.
  if (surface && (await focusSurface(page, surface))) return surface;
  const toggle = page.getByRole("button", { name: "Toggle terminal drawer" });
  await toggle.click();
  terminalsOpened.add(page);
  // Over a slow link the terminal renders after other canvases: prefer its own surface.
  // T3 ignores the toggle until the environment session (terminal scopes) has loaded. A thread
  // shown from cache, for example right after a rebuild, can render before that, so press the
  // toggle again while it still reports the drawer as closed.
  await expect
    .poll(
      async () => {
        if (await terminalSurface(page)) return true;
        if ((await toggle.getAttribute("aria-pressed")) === "false") {
          await toggle.click({ timeout: 2_000 }).catch(() => undefined);
        }
        return false;
      },
      { timeout: 30_000 },
    )
    .toBe(true)
    .catch(() => undefined);
  surface = (await terminalSurface(page)) ?? (await terminalSurface(page, true));
  expect(surface, "The terminal drawer must show a terminal").toBeTruthy();
  expect(await focusSurface(page, surface!), "Keyboard focus must be in the terminal").toBe(true);
  return surface!;
}

function shellQuote(value: string): string {
  return `'${value.replaceAll("'", `'"'"'`)}'`;
}

function markerCompletion(
  events: TerminalEvent[],
  marker: string,
  direction: TerminalEvent["direction"],
  startIndex: number,
  socket?: number,
): TerminalEvent | undefined {
  const streams = new Map<number, string>();
  for (const event of events.slice(startIndex)) {
    if (event.direction !== direction || (socket !== undefined && event.socket !== socket))
      continue;
    const combined = `${streams.get(event.socket) ?? ""}${event.text}`.slice(-16_384);
    streams.set(event.socket, combined);
    if (combined.includes(marker)) return event;
  }
  return undefined;
}

async function waitForMarker(
  recorder: TerminalRecorder,
  marker: string,
  direction: TerminalEvent["direction"],
  startIndex: number,
  socket?: number,
  timeout = 30_000,
): Promise<TerminalEvent> {
  await expect
    .poll(() => Boolean(markerCompletion(recorder.events, marker, direction, startIndex, socket)), {
      timeout,
    })
    .toBe(true);
  const event = markerCompletion(recorder.events, marker, direction, startIndex, socket);
  expect(event).toBeTruthy();
  return event!;
}

function splitMarker(marker: string): [string, string] {
  const splitAt = Math.max(1, Math.floor(marker.length / 2));
  return [marker.slice(0, splitAt), marker.slice(splitAt)];
}

function metric(samples: number[]): string {
  const sorted = [...samples].sort((left, right) => left - right);
  const percentile = (value: number) =>
    sorted[Math.min(sorted.length - 1, Math.max(0, Math.ceil(value * sorted.length) - 1))]!;
  return `n=${sorted.length} p50=${percentile(0.5).toFixed(1)}ms p95=${percentile(0.95).toFixed(1)}ms`;
}

function annotateLatency(testInfo: TestInfo, type: string, samples: number[]): void {
  const description = metric(samples);
  testInfo.annotations.push({ type, description });
  // The line reporter does not render annotations; print only aggregate timings.
  console.info(`${type}: ${description}`);
}

/** Run a terminal command and wait for a marker emitted only after the command succeeds. */
export async function runTerminalCommand(
  page: Page,
  command: string,
  marker: string,
): Promise<void> {
  expect(command.trim()).not.toBe("");
  expect(marker).toMatch(/^[A-Za-z0-9_-]{8,128}$/);
  const recorder = terminalRecorder(page);
  await ensureTerminalOpen(page);

  const [first, second] = splitMarker(marker);
  const line = `{ ${command}; } && printf '%s%s\\n' ${shellQuote(first)} ${shellQuote(second)}`;
  // Confirm the terminal received the text before pressing Enter: focus can sit on a non-input
  // element of the drawer (or move to the composer), and typing would then go nowhere or become a
  // chat message. Re-focus and retype until the line is seen in a terminal.write frame.
  let startIndex = recorder.events.length;
  for (let attempt = 0; ; attempt++) {
    startIndex = recorder.events.length;
    await page.keyboard.insertText(line);
    const typed = await waitForMarker(recorder, first, "out", startIndex, undefined, 5_000).then(
      () => true,
      () => false,
    );
    if (typed) break;
    if (attempt === 2) throw new Error("The terminal did not receive the typed command");
    const surface = await ensureTerminalOpen(page);
    await surface.click();
  }
  await page.keyboard.press("Enter");
  await waitForMarker(recorder, marker, "in", startIndex, undefined, 60_000);
}

/** Check terminal CSP behavior, command output, and terminal input-to-echo latency. */
export async function checkTerminal(page: Page, testInfo: TestInfo): Promise<void> {
  const recorder = terminalRecorder(page);
  const commandMarker = `OGTERM${Date.now().toString(36)}OK`;
  await runTerminalCommand(page, ":", commandMarker);

  const readyMarker = `OGREADY${Date.now().toString(36)}`;
  const doneMarker = `OGDONE${Date.now().toString(36)}`;
  const [readyFirst, readySecond] = splitMarker(readyMarker);
  const loopCommand = [
    "stty -echo",
    `printf '%s%s\\n' ${shellQuote(readyFirst)} ${shellQuote(readySecond)}`,
    `while IFS= read -r line; do [ "$line" = ${shellQuote(doneMarker)} ] && break; printf '%s\\n' "$line"; done`,
    "stty echo",
  ].join("; ");
  const readyStart = recorder.events.length;
  await page.keyboard.insertText(loopCommand);
  await page.keyboard.press("Enter");
  await waitForMarker(recorder, readyMarker, "in", readyStart);

  const samples: number[] = [];
  try {
    for (let index = 0; index < 8; index++) {
      const token = `OGE${index}${Math.random().toString(36).slice(2, 10)}`;
      const startIndex = recorder.events.length;
      await page.keyboard.insertText(token);
      await page.keyboard.press("Enter");
      const sent = await waitForMarker(recorder, token, "out", startIndex, undefined, 5_000);
      const echoed = await waitForMarker(recorder, token, "in", startIndex, sent.socket, 5_000);
      samples.push(echoed.at - sent.at);
    }
  } finally {
    await page.keyboard.insertText(doneMarker);
    await page.keyboard.press("Enter");
  }

  expect(samples).toHaveLength(8);
  annotateLatency(testInfo, "terminal-echo-latency", samples);
  expect(recorder.cspViolations).toBe(0);
}

function fingerprint(payload: string | Buffer): string {
  return createHash("sha256").update(payloadBuffer(payload)).digest("hex");
}

async function browserPreviewSurface(page: Page): Promise<Locator> {
  const candidates = page.locator("[data-server-browser-surface] canvas");
  await expect
    .poll(
      async () => {
        for (let index = 0; index < (await candidates.count()); index++) {
          const candidate = candidates.nth(index);
          if (!(await candidate.isVisible())) continue;
          const box = await candidate.boundingBox();
          if (box && box.width >= 200 && box.height >= 120) return true;
        }
        return false;
      },
      { timeout: 60_000 },
    )
    .toBe(true);

  let selected: Locator | undefined;
  let selectedArea = 0;
  for (let index = 0; index < (await candidates.count()); index++) {
    const candidate = candidates.nth(index);
    if (!(await candidate.isVisible())) continue;
    const box = await candidate.boundingBox();
    if (!box || box.width < 200 || box.height < 120) continue;
    const area = box.width * box.height;
    if (area > selectedArea) {
      selected = candidate;
      selectedArea = area;
    }
  }
  expect(selected).toBeTruthy();
  return selected!;
}

async function surfacePixels(surface: Locator): Promise<RGB[]> {
  return surface.evaluate(async (element) => {
    await new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));
    if (
      !(element instanceof HTMLCanvasElement) &&
      !(element instanceof HTMLImageElement) &&
      !(element instanceof HTMLVideoElement)
    ) {
      throw new Error("preview surface is not a canvas, image, or video");
    }
    const probe = document.createElement("canvas");
    probe.width = 100;
    probe.height = 100;
    const context = probe.getContext("2d", { willReadFrequently: true });
    if (!context) throw new Error("2D canvas context is unavailable");
    context.drawImage(element, 0, 0, probe.width, probe.height);

    const pixels: [number, number, number][] = [];
    for (const y of [10, 25, 75, 90]) {
      for (const x of [10, 25, 75, 90]) {
        const sample = context.getImageData(x, y, 1, 1).data;
        pixels.push([sample[0]!, sample[1]!, sample[2]!]);
      }
    }
    return pixels;
  });
}

async function jpegPixels(page: Page, jpeg: Buffer): Promise<RGB[]> {
  return page.evaluate(async (encoded) => {
    const image = new Image();
    image.src = `data:image/jpeg;base64,${encoded}`;
    await image.decode();
    const probe = document.createElement("canvas");
    probe.width = 100;
    probe.height = 100;
    const context = probe.getContext("2d", { willReadFrequently: true });
    if (!context) throw new Error("2D canvas context is unavailable");
    context.drawImage(image, 0, 0, probe.width, probe.height);

    const pixels: [number, number, number][] = [];
    for (const y of [10, 25, 75, 90]) {
      for (const x of [10, 25, 75, 90]) {
        const sample = context.getImageData(x, y, 1, 1).data;
        pixels.push([sample[0]!, sample[1]!, sample[2]!]);
      }
    }
    return pixels;
  }, jpeg.toString("base64"));
}

function hslToRGB(hue: number, saturation: number, lightness: number): RGB {
  const chroma = (1 - Math.abs(2 * lightness - 1)) * saturation;
  const segment = (((hue % 360) + 360) % 360) / 60;
  const secondary = chroma * (1 - Math.abs((segment % 2) - 1));
  const [red, green, blue]: RGB =
    segment < 1
      ? [chroma, secondary, 0]
      : segment < 2
        ? [secondary, chroma, 0]
        : segment < 3
          ? [0, chroma, secondary]
          : segment < 4
            ? [0, secondary, chroma]
            : segment < 5
              ? [secondary, 0, chroma]
              : [chroma, 0, secondary];
  const match = lightness - chroma / 2;
  return [red, green, blue].map((value) => Math.round((value + match) * 255)) as RGB;
}

function hasExpectedColor(pixels: RGB[], expected: RGB): boolean {
  const tolerance = 24;
  return (
    pixels.filter((pixel) =>
      pixel.every((channel, index) => Math.abs(channel - expected[index]!) <= tolerance),
    ).length >= 8
  );
}

function previewMessage(payload: string | Buffer): Record<string, unknown> | undefined {
  try {
    const parsed = JSON.parse(payloadBuffer(payload).toString("utf8")) as unknown;
    return parsed && typeof parsed === "object" && !Array.isArray(parsed)
      ? (parsed as Record<string, unknown>)
      : undefined;
  } catch {
    return undefined;
  }
}

function isBrowserPreviewSocket(socketURL: string): boolean {
  try {
    const url = new URL(socketURL);
    return (
      url.pathname === "/api/preview-stream/ws" &&
      url.searchParams.has("threadId") &&
      url.searchParams.has("tabId")
    );
  } catch {
    return false;
  }
}

function isKeyDown(event: PreviewInputEvent, code: string): boolean {
  return (
    event.message.type === "key" && event.message.action === "down" && event.message.code === code
  );
}

async function waitForExpectedFrame(
  page: Page,
  received: PreviewFrame[],
  inputAt: number,
  expected: RGB,
): Promise<PreviewFrame> {
  let nextFrame = 0;
  let matched: PreviewFrame | undefined;
  await expect
    .poll(
      async () => {
        while (nextFrame < received.length) {
          const frame = received[nextFrame++]!;
          if (frame.at < inputAt) continue;
          if (!frame.pixels) {
            expect(frame.jpeg).toBeDefined();
            frame.pixels = await jpegPixels(page, frame.jpeg!);
            frame.jpeg = undefined;
          }
          if (hasExpectedColor(frame.pixels, expected)) {
            matched = frame;
            return true;
          }
        }
        return false;
      },
      { timeout: 5_000 },
    )
    .toBe(true);
  expect(matched).toBeTruthy();
  return matched!;
}

/** Check the in-instance browser stream and annotate remote key-to-frame latency. */
export async function checkBrowserPreview(page: Page, testInfo: TestInfo): Promise<void> {
  terminalRecorder(page);
  const unique = `${Date.now().toString(36)}${Math.random().toString(36).slice(2, 8)}`;
  const pageMarker = `OGPREVIEW${unique}`;
  const fileName = `preview-${unique}.html`;
  const html = `<!doctype html><meta charset="utf-8"><title>${pageMarker}</title><style>html,body{margin:0;height:100%;overflow:hidden}body{display:grid;place-items:center;background:#d000ff;color:#fff;font:700 72px sans-serif}main{padding:40px}</style><main>${pageMarker}</main><script>let n=0;addEventListener("keydown",event=>{event.preventDefault();n++;document.body.style.background="hsl("+(n*47%360)+" 90% 42%)";document.querySelector("main").textContent="${pageMarker}:"+event.code+":"+n});document.body.tabIndex=0;document.body.focus()</script>`;
  const encoded = Buffer.from(html).toString("base64");
  const serverMarker = `OGSERVER${unique}`;
  const readinessProbe = `import urllib.request; urllib.request.urlopen('http://localhost:8001/${fileName}', timeout=1).read(1)`;
  await runTerminalCommand(
    page,
    `mkdir -p /tmp/opengent-e2e-preview && printf %s ${shellQuote(encoded)} | base64 -d > /tmp/opengent-e2e-preview/${fileName} && (python3 -m http.server 8001 --directory /tmp/opengent-e2e-preview >/tmp/opengent-e2e-preview.log 2>&1 &) && i=0; until python3 -c ${shellQuote(readinessProbe)} >/dev/null 2>&1; do i=$((i+1)); [ "$i" -lt 50 ] || break; sleep 0.1; done; [ "$i" -lt 50 ]`,
    serverMarker,
  );

  const received: PreviewFrame[] = [];
  const sent: PreviewInputEvent[] = [];
  let previewSocketCount = 0;
  let controlMessages = 0;
  let canOperate: boolean | undefined;
  let hasControl: boolean | undefined;
  let socketClosed = false;
  let socketError = false;
  const socketFailures = new Set<string>();
  let ticketedSocketCount = 0;
  let handshakeStatus: number | undefined;
  const network = await page.context().newCDPSession(page);
  const previewRequests = new Set<string>();
  network.on("Network.webSocketCreated", ({ requestId, url }) => {
    if (isBrowserPreviewSocket(url)) previewRequests.add(requestId);
  });
  network.on("Network.webSocketHandshakeResponseReceived", ({ requestId, response }) => {
    if (previewRequests.has(requestId)) handshakeStatus = response.status;
  });
  await network.send("Network.enable");
  page.on("websocket", (socket) => {
    if (!isBrowserPreviewSocket(socket.url())) return;
    previewSocketCount++;
    if (new URL(socket.url()).searchParams.has("og_ticket")) ticketedSocketCount++;
    socket.on("close", () => {
      socketClosed = true;
    });
    socket.on("socketerror", (error) => {
      socketError = true;
      const status = /Unexpected response code:\s*(\d{3})/i.exec(error)?.[1];
      const code = /\bERR_[A-Z_]+\b/.exec(error)?.[0];
      socketFailures.add(status ? `HTTP_${status}` : (code ?? "unclassified"));
    });
    socket.on("framesent", ({ payload }) => {
      const message = previewMessage(payload);
      if (message) sent.push({ at: performance.now(), message });
    });
    socket.on("framereceived", ({ payload }) => {
      if (typeof payload === "string") {
        const message = previewMessage(payload);
        if (message?.type === "control") {
          controlMessages++;
          canOperate = message.canOperate === true;
          hasControl = message.controller === "you";
        }
        return;
      }
      const at = performance.now();
      const jpeg = Buffer.from(payload);
      received.push({ at, fingerprint: fingerprint(jpeg), jpeg });
    });
  });

  try {
    const launcher = page.locator('[aria-label="Open a surface"]');
    if (!(await launcher.isVisible())) {
      await page.getByRole("button", { name: "Toggle right panel" }).click();
    }
    await expect(launcher).toBeVisible({ timeout: 30_000 });
    await launcher.getByRole("button", { name: /^Browser\s+B$/ }).click();
    const framesBeforeNavigation = new Set(received.map((frame) => frame.fingerprint));
    const url = page.locator("[data-preview-url-input]");
    await expect(url).toBeVisible({ timeout: 30_000 });
    const takeControl = page.getByRole("button", { name: "Take control", exact: true });
    // The address bar is enabled only once the browser client can send navigation.
    let requestedControl = false;
    try {
      await expect
        .poll(
          async () => {
            // The client gives up after a few 503s while T3 installs its browser and offers Reconnect, as a user
            // would click it.
            const reconnect = page.getByRole("button", { name: "Reconnect", exact: true });
            if (!(await url.isEnabled()) && (await reconnect.isVisible().catch(() => false))) {
              await reconnect.click().catch(() => {});
            }
            if (
              !requestedControl &&
              (await takeControl.isVisible()) &&
              (await takeControl.isEnabled())
            ) {
              await takeControl.click();
              requestedControl = true;
            }
            return (await url.isEnabled()) && hasControl === true;
          },
          { timeout: PREVIEW_START_TIMEOUT_MS, intervals: [1000, 2000, 15_000] },
        )
        .toBe(true);
    } catch {
      // Only bounded diagnostics: never report stream URLs, tickets, or payloads.
      throw new Error(
        `Preview control unavailable after ${PREVIEW_START_TIMEOUT_MS / 1000}s: sockets=${previewSocketCount}, ticketedSockets=${ticketedSocketCount}, handshake=${handshakeStatus ?? "pending"}, controlMessages=${controlMessages}, canOperate=${canOperate ?? "unknown"}, hasControl=${hasControl ?? "unknown"}, closed=${socketClosed}, socketError=${socketError}, failures=${[...socketFailures].join(",") || "none"}, frames=${received.length}`,
      );
    }
    await expect.poll(() => previewSocketCount, { timeout: 30_000 }).toBeGreaterThan(0);
    const servedURL = `http://localhost:8001/${fileName}`;
    await url.fill(servedURL);
    await url.press("Enter");
    await expect(url).toHaveValue(servedURL);
    await expect.poll(() => received.length, { timeout: 60_000 }).toBeGreaterThan(0);
    // The blank tab keeps its stream connected underneath an empty-state overlay.
    // Its canvas is deliberately invisible until the first URL is navigated.
    const surface = await browserPreviewSurface(page);
    await expect
      .poll(() => received.some((frame) => !framesBeforeNavigation.has(frame.fingerprint)), {
        timeout: 60_000,
      })
      .toBe(true);
    await expect
      .poll(async () => hasExpectedColor(await surfacePixels(surface), [208, 0, 255]), {
        timeout: 60_000,
      })
      .toBe(true);

    const box = await surface.boundingBox();
    expect(box).toBeTruthy();
    await page.mouse.click(box!.x + box!.width / 2, box!.y + box!.height / 2);
    await page.waitForTimeout(500);

    const samples: number[] = [];
    for (const [index, key] of ["F2", "F3", "F4", "F5", "F9", "F10"].entries()) {
      // Each sample retains only frames that could have resulted from this key.
      received.length = 0;
      const sentStart = sent.length;
      await page.keyboard.press(key);
      await expect
        .poll(() => sent.slice(sentStart).some((event) => isKeyDown(event, key)), {
          timeout: 5_000,
        })
        .toBe(true);
      const input = sent.slice(sentStart).find((event) => isKeyDown(event, key));
      expect(input).toBeTruthy();
      const expected = hslToRGB(((index + 1) * 47) % 360, 0.9, 0.42);
      const changed = await waitForExpectedFrame(page, received, input!.at, expected);
      // The exact JPEG establishes frame arrival; the live canvas separately proves paint.
      await expect
        .poll(async () => hasExpectedColor(await surfacePixels(surface), expected), {
          timeout: 5_000,
        })
        .toBe(true);
      samples.push(changed.at - input!.at);
    }

    expect(samples).toHaveLength(6);
    annotateLatency(testInfo, "browser-key-frame-latency", samples);
  } finally {
    await network.detach();
  }
}
