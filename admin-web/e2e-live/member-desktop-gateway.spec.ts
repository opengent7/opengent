import { execFile } from "node:child_process";
import { existsSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { createServer } from "node:http";
import type { AddressInfo } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { promisify } from "node:util";

import {
  _electron,
  chromium,
  expect,
  test,
  type Browser,
  type ElectronApplication,
  type Page,
} from "@playwright/test";

import {
  RecoveryAPI,
  composer,
  enter,
  instanceRow,
  marker,
  newWorkspace,
  pickModel,
  readPrivateJSON,
  readProviders,
  replyPrompt,
  send,
  threadURL,
  waitReply,
  type AgentInstance,
  type ModelProvider,
  type RecoveryState,
} from "./memberRecoverySupport";
import {
  createConnection,
  publishRouteGroup,
  removeRouteGroup,
  setInstanceModelGateway,
  sweepLeftovers,
} from "./modelGatewaySupport";

/* eslint-disable no-await-in-loop -- Polling steps depend on the preceding UI state. */

// Packaged OpenGent desktop app (OPENGENT_REMOTE=1 electron-builder output, for example the Linux
// AppImage — with APPIMAGE_EXTRACT_AND_RUN=1 where FUSE is unavailable — or linux-unpacked/opengent) in platform mode against a live platform with the model gateway
// enabled (model_gateway.enabled). Selected by E2E_DESKTOP_APP (path to the packaged executable);
// needs E2E_STATE_FILE and E2E_MODEL_PROVIDERS (a real provider: its OpenAI one, or the first, becomes a
// gateway connection and route groups). Checks: first run in platform mode and sign-in through the
// system browser, with the opengent:// callback delivered the way the OS does it (Linux: gio open hands
// it to the URL handler the app registered, which starts a second instance that forwards it); the
// instance list; entering a running instance whose descriptor reports organization-managed models
// (`capabilities.opengent`); a real turn through the model gateway with a published route group; a new
// route group appearing in the connected app's model picker without a restart or reload, then used for a
// turn; hibernate and wake back to the same thread.
//
// The app runs with temporary XDG_CONFIG_HOME / XDG_DATA_HOME / XDG_CACHE_HOME and T3CODE_HOME, so its
// Electron profile, URL handler entry and local backend state never touch the user's own. On Linux the
// refresh token is kept by safeStorage through the Secret Service; without one (no keyring daemon) it stays
// in memory, which this spec does not depend on. Run it on a Linux host or a disposable container under
// xvfb-run with a D-Bus session; never on a developer's desktop session (the app registers URL handlers).
const appPath = process.env.E2E_DESKTOP_APP;
const statePath = process.env.E2E_STATE_FILE ?? process.env.OPENGENT_E2E_STATE;
test.skip(!statePath, "E2E_STATE_FILE is not set");
test.skip(!appPath, "E2E_DESKTOP_APP is not set (packaged OpenGent desktop executable)");
test.skip(
  process.env.GITHUB_ACTIONS === "true",
  "Desktop checks run only on development or test hosts",
);
test.describe.configure({ mode: "serial" });
test.setTimeout(600_000);

const run = promisify(execFile);
// Everything this spec creates in the model gateway is named with this prefix (leftover sweep).
const prefix = "e2e-dgw-";
const routeProtocol: Record<AgentInstance, "anthropic" | "responses"> = {
  claudeAgent: "anthropic",
  codex: "responses",
};

type Desktop = { app: ElectronApplication; window: Page };
type Descriptor = {
  capabilities?: {
    opengentPlatform?: boolean;
    opengent?: { modelGateway?: boolean; modelsManaged?: boolean; modelGatewayStatus?: string };
  };
};

async function freePort(): Promise<number> {
  const server = createServer();
  await new Promise<void>((done) => server.listen(0, "127.0.0.1", done));
  const { port } = server.address() as AddressInfo;
  await new Promise<void>((done) => server.close(() => done()));
  return port;
}

async function closeDesktop(desktop: Desktop | undefined) {
  if (!desktop) return;
  const child = desktop.app.process();
  if (child.exitCode !== null || child.signalCode !== null) return;
  await Promise.race([
    desktop.app.close().catch(() => undefined),
    new Promise<void>((done) => setTimeout(done, 15_000)),
  ]);
  if (child.exitCode === null && child.signalCode === null) child.kill("SIGKILL");
}

/** Whether the model picker lists slug under the given provider instance (picker left closed). */
async function pickerLists(page: Page, instance: AgentInstance, slug: string): Promise<boolean> {
  const trigger = page.locator('[data-chat-provider-model-picker="true"]').first();
  const picker = page.locator('[data-model-picker-content="true"]');
  await trigger.click();
  await expect(picker).toBeVisible();
  try {
    const entry = picker.locator(
      `[data-model-picker-sidebar="true"] [data-model-picker-provider="${instance}"] button`,
    );
    if (!(await entry.isVisible())) return false;
    await entry.click();
    // Slugs carry a unique timestamp, so a plain substring cannot match another route group.
    return (await picker.getByRole("option").filter({ hasText: slug }).count()) > 0;
  } finally {
    await picker.getByPlaceholder("Search models...").press("Escape");
    await expect(picker).toBeHidden();
  }
}

const threadID = (url: string) => new URL(url).pathname.split("/").at(-1);

test.describe("packaged desktop in platform mode with the model gateway", () => {
  let state: RecoveryState;
  let api: RecoveryAPI;
  let provider: ModelProvider;
  let agent: AgentInstance;
  let protocol: "anthropic" | "responses";
  let backend: string;
  let browser: Browser;
  let desktop: Desktop;
  let profile: string;
  let env: Record<string, string>;
  let instanceID: string;
  let connection: string | undefined;
  const groups: string[] = [];
  let slugA: string;
  let lastThread: string;
  let lastReply: string;

  async function launch(): Promise<Desktop> {
    const app = await _electron.launch({
      executablePath: appPath!,
      args: ["--lang=zh-CN"],
      env,
      timeout: 120_000,
    });
    // The member signs in through Chromium below; the app must not start the host's browser.
    await app.evaluate(({ shell }) => {
      const opened: string[] = [];
      (globalThis as { opengentOpenedUrls?: string[] }).opengentOpenedUrls = opened;
      shell.openExternal = async (url: string) => {
        opened.push(url);
      };
    });
    const isAppWindow = (page: Page) => page.url().startsWith("t3code://app");
    const window =
      app.windows().find(isAppWindow) ??
      (await app.waitForEvent("window", { predicate: isAppWindow, timeout: 120_000 }));
    window.setDefaultTimeout(30_000);
    return { app, window };
  }

  /**
   * Hands the opengent:// callback to the app like the OS does. Linux: the URL handler entry the
   * app registered is the scheme's default and gio open runs it, which starts a second instance
   * with the URL; that instance forwards it to the running app and exits. Elsewhere: open-url.
   */
  async function deliver(app: ElectronApplication, callback: string) {
    if (process.platform !== "linux") {
      await app.evaluate(
        ({ app: electronApp }, url) => electronApp.emit("open-url", { preventDefault() {} }, url),
        callback,
      );
      return "open-url";
    }
    const { stdout } = await run("xdg-mime", ["query", "default", "x-scheme-handler/opengent"], {
      env,
    });
    const entry = stdout.trim();
    expect(entry, "the app must register itself as the opengent:// handler").not.toBe("");
    const file = join(env.XDG_DATA_HOME!, "applications", entry);
    const content = existsSync(file) ? readFileSync(file, "utf8") : "";
    expect(content, `${entry} must handle x-scheme-handler/opengent`).toMatch(
      /^MimeType=.*x-scheme-handler\/opengent;/m,
    );
    // GIO (gio open) is what GNOME and most desktops use to launch scheme handlers; xdg-open without
    // a detected desktop falls back to its own Exec parsing, which cannot run a quoted Exec path.
    const opener = (await run("sh", ["-c", "command -v gio"], { env }).catch(() => undefined))
      ? ["gio", "open"]
      : ["xdg-open"];
    try {
      await run(opener[0]!, [...opener.slice(1), callback], { env, timeout: 60_000 });
    } catch (error) {
      // The message would quote the one-time code; report only the exit status.
      const code = (error as { code?: unknown }).code;
      throw new Error(`${opener.join(" ")} failed (exit ${String(code)}; URL omitted)`, {
        cause: error,
      });
    }
    return `${opener.join(" ")} → ${entry}`;
  }

  test.beforeAll(async () => {
    state = readPrivateJSON(statePath!) as RecoveryState;
    const base = (process.env.E2E_BASE_URL ?? "http://localhost:8080").replace(/\/$/, "");
    api = new RecoveryAPI(new URL(base).origin, state);
    const providers = readProviders();
    if (!providers.length) throw new Error("E2E_MODEL_PROVIDERS is required (a real provider)");
    provider = providers.find((p) => p.type === "openai") ?? providers[0]!;
    agent = provider.type === "anthropic" ? "claudeAgent" : "codex";
    protocol = routeProtocol[agent];
    backend = provider.models[0]!;

    const sweepErrors: string[] = [];
    await sweepLeftovers(api, prefix, sweepErrors);
    expect(sweepErrors, "leftovers of an earlier run could not be removed").toEqual([]);
    connection = await createConnection(api, {
      name: `${prefix}${provider.type}`,
      upstreamProvider: provider.type,
      baseURL: provider.base_url,
      apiKey: provider.api_key,
      projectID: state.project,
      backendModel: backend,
      protocol,
    });
    slugA = `${prefix}a-${Date.now()}`;
    await publishRouteGroup(api, {
      slug: slugA,
      projectID: state.project,
      connectionID: connection,
      backendModel: backend,
      protocol,
      onCreated: (id) => groups.push(id),
    });
    await setInstanceModelGateway(api, state.tenant, true);

    await api.makeRoom();
    const created = await api.call<{ instance: { id: string } }>("/instances", "POST", {
      name: `e2e-m3-${Date.now()}`,
      project_id: state.project,
    });
    instanceID = created.instance.id;
    api.registerInstance(instanceID);
    await api.waitState(instanceID, "running");
    await api.call(`/instances/${instanceID}:keep-awake`, "POST", { hours: 1 });

    profile = mkdtempSync(join(tmpdir(), "og-desktop-gw-"));
    env = {};
    for (const [key, value] of Object.entries(process.env))
      if (value !== undefined) env[key] = value;
    for (const key of ["ELECTRON_RUN_AS_NODE", "VITE_DEV_SERVER_URL", "T3CODE_DESKTOP_WS_URL"])
      delete env[key];
    Object.assign(env, {
      XDG_CONFIG_HOME: join(profile, "config"),
      XDG_DATA_HOME: join(profile, "data"),
      XDG_CACHE_HOME: join(profile, "cache"),
      T3CODE_HOME: join(profile, "t3"),
      T3CODE_PORT: String(await freePort()),
    });
    browser = await chromium.launch();
    desktop = await launch();
  });

  test.afterAll(async () => {
    const errors: string[] = [];
    const attempt = async (what: string, step: () => Promise<unknown>) => {
      try {
        await step();
      } catch (error) {
        errors.push(`${what}: ${error instanceof Error ? error.message : String(error)}`);
      }
    };
    await closeDesktop(desktop);
    await browser?.close().catch(() => undefined);
    if (instanceID) await attempt("purge instance", () => api.purge(instanceID));
    if (api) await attempt("gateway off", () => setInstanceModelGateway(api, state.tenant, false));
    for (const id of groups) await attempt(`remove ${id}`, () => removeRouteGroup(api, { id }));
    const conn = connection;
    if (conn)
      await attempt("delete connection", () =>
        api.call(`/model-gateway/providers/${conn}`, "DELETE", undefined, "admin"),
      );
    if (profile) rmSync(profile, { recursive: true, force: true });
    expect(errors, "cleanup").toEqual([]);
  });

  test("first run: platform mode, system-browser sign-in, callback through the OS", async () => {
    const { app, window } = desktop;
    await expect(window.getByText("选择使用方式", { exact: true })).toBeVisible({
      timeout: 120_000,
    });
    await window.getByRole("button", { name: /OpenGent 平台/ }).click();
    await window
      .getByLabel("平台地址")
      .fill((process.env.E2E_BASE_URL ?? "http://localhost:8080").replace(/\/$/, ""));
    await window.getByRole("button", { name: "在浏览器中登录", exact: true }).click();
    let opened: string | undefined;
    await expect
      .poll(
        async () => {
          opened = await app.evaluate(() =>
            (globalThis as { opengentOpenedUrls?: string[] }).opengentOpenedUrls?.findLast((url) =>
              url.includes("/native-login"),
            ),
          );
          return Boolean(opened);
        },
        { timeout: 30_000, message: "The app must open the platform's native sign-in page" },
      )
      .toBe(true);
    const page = await browser.newPage({ locale: "zh-CN" });
    let callback: string | undefined;
    const capture = (url: string) => {
      if (url.startsWith("opengent://")) callback = url;
    };
    page.on("request", (request) => capture(request.url()));
    page.on("framenavigated", (frame) => capture(frame.url()));
    try {
      await page.goto(opened!);
      await page.getByLabel(/邮箱|Email/).fill(state.member_email);
      await page.locator("input[type=password]").fill(state.member_password);
      await page.locator("button[type=submit]").first().click();
      const confirm = page.getByRole("button", { name: /Continue as|以.*继续|继续/ });
      await expect
        .poll(
          async () => {
            if (!callback && (await confirm.isVisible())) await confirm.click();
            return Boolean(callback);
          },
          { timeout: 30_000, message: "Native sign-in must redirect to opengent://" },
        )
        .toBe(true);
    } finally {
      await page.close();
    }
    // The link carries a one-time code and state, never a token.
    expect(callback).toMatch(/^opengent:\/\/auth\/callback\?/);
    expect(callback).not.toMatch(/token/i);
    const pid = app.process().pid;
    const via = await deliver(app, callback!);
    test.info().annotations.push({ type: "callback delivery", description: via });
    await expect(instanceRow(window, instanceID)).toBeVisible({ timeout: 60_000 });
    await expect(instanceRow(window, instanceID)).toContainText("运行中");
    // The second instance handed the link over and exited; the signed-in app is the first one.
    expect(app.process().pid).toBe(pid);
    expect(app.process().exitCode).toBeNull();
  });

  test("enter: organization-managed models and a real turn through the gateway", async () => {
    const { window } = desktop;
    const descriptors: Descriptor[] = [];
    window.on("response", (response) => {
      if (!response.url().includes("/.well-known/t3/environment") || !response.ok()) return;
      response.json().then(
        (body: Descriptor) => descriptors.push(body),
        () => undefined,
      );
    });
    await enter(window, instanceID);
    await newWorkspace(window);
    await expect.poll(() => descriptors.length, { timeout: 30_000 }).toBeGreaterThan(0);
    const descriptor = descriptors.at(-1)!;
    expect(descriptor.capabilities?.opengentPlatform).toBe(true);
    expect(descriptor.capabilities?.opengent).toEqual({
      modelGateway: true,
      modelsManaged: true,
      modelGatewayStatus: "ready",
    });
    // The route group is offered to both agents (D-078 translation for the other one).
    for (const instance of ["codex", "claudeAgent"] as const)
      await expect.poll(() => pickerLists(window, instance, slugA), { timeout: 30_000 }).toBe(true);
    const reply = marker("DGWA");
    await pickModel(window, { ...provider, models: [slugA] }, agent);
    await send(window, replyPrompt(reply));
    await expect(window).toHaveURL(threadURL, { timeout: 60_000 });
    await waitReply(window, reply, 300_000);
    lastThread = window.url();
  });

  test("a route group published while connected appears without restart or reload", async () => {
    const { app, window } = desktop;
    const pid = app.process().pid;
    const origin = await window.evaluate(() => performance.timeOrigin);
    const slugB = `${prefix}b-${Date.now()}`;
    const started = Date.now();
    await publishRouteGroup(api, {
      slug: slugB,
      projectID: state.project,
      connectionID: connection!,
      backendModel: backend,
      protocol,
      onCreated: (id) => groups.push(id),
    });
    await expect
      .poll(() => pickerLists(window, agent, slugB), { timeout: 90_000, intervals: [1000] })
      .toBe(true);
    test.info().annotations.push({
      type: "model list hot reload",
      description: `${Math.round((Date.now() - started) / 1000)} s after publish`,
    });
    expect(await pickerLists(window, agent, slugA)).toBe(true);
    expect(app.process().pid).toBe(pid);
    expect(await window.evaluate(() => performance.timeOrigin)).toBe(origin);
    expect(window.url()).toBe(lastThread);
    // The new model works in the same thread.
    const reply = marker("DGWB");
    await pickModel(window, { ...provider, models: [slugB] }, agent);
    await send(window, replyPrompt(reply));
    await waitReply(window, reply, 300_000);
    expect(threadID(window.url())).toBe(threadID(lastThread));
    lastReply = reply;
  });

  test("hibernate and wake back to the same thread", async () => {
    const { window } = desktop;
    const row = instanceRow(window, instanceID);
    await api.action(instanceID, "hibernate");
    // The connected app may wake the instance again on its own when it reconnects; record what the
    // row showed instead of requiring the transient labels.
    const phases = new Set<string>();
    await expect
      .poll(
        async () => {
          const text = (await row.textContent().catch(() => "")) ?? "";
          for (const phase of ["已休眠", "唤醒中", "正在唤醒", "正在连接", "运行中"])
            if (text.includes(phase)) phases.add(phase);
          return phases.has("已休眠") || phases.has("唤醒中") || phases.has("正在唤醒");
        },
        { timeout: 60_000, intervals: [250, 500] },
      )
      .toBe(true);
    await row.click();
    await api.waitState(instanceID, "running");
    await expect(row).toContainText("运行中", { timeout: 120_000 });
    test.info().annotations.push({ type: "wake phases", description: [...phases].join(" → ") });
    await expect
      .poll(() => threadID(window.url()), { timeout: 120_000 })
      .toBe(threadID(lastThread));
    await expect(composer(window)).toBeVisible({ timeout: 120_000 });
    // The thread's history came back with it.
    await expect(window.locator("main")).toContainText(lastReply, { timeout: 120_000 });
  });
});
