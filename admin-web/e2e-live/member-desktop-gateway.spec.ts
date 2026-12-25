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
  accountButton,
  cloudPopoverRow,
  composer,
  enter,
  marker,
  newWorkspace,
  openCloudPopover,
  pickModel,
  readPrivateJSON,
  readProviders,
  replyPrompt,
  send,
  threadURL,
  waitReply,
  waitVisible,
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
  let instanceName: string;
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
    // external: xdg-open without a desktop session fails on quoted Exec paths; prefer gio open.
    const opener = (await run("sh", ["-c", "command -v gio"], { env }).catch(() => undefined))
      ? ["gio", "open"]
      : ["xdg-open"];
    try {
      await run(opener[0]!, [...opener.slice(1), callback], { env, timeout: 60_000 });
    } catch (error) {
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
    instanceName = `e2e-m3-${Date.now()}`;
    const created = await api.call<{ instance: { id: string } }>("/instances", "POST", {
      name: instanceName,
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
    await expect(window.getByText("选择使用方式", { exact: true })).toHaveCount(0);
    const signInTrigger = window.getByRole("button", { name: "登录 OpenGent", exact: true });
    const welcomeStart = window.getByRole("button", { name: /^(开始|Start|跳过|Skip)$/ }).first();
    await expect(signInTrigger.or(welcomeStart).first()).toBeVisible({ timeout: 120_000 });
    if (
      !(await signInTrigger.isVisible().catch(() => false)) &&
      (await welcomeStart.isVisible().catch(() => false))
    ) {
      await welcomeStart.click();
    }
    await expect(signInTrigger).toBeVisible({ timeout: 90_000 });
    await signInTrigger.click();
    await window.getByRole("menuitem", { name: "登录 OpenGent", exact: true }).click();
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
    expect(callback).toMatch(/^opengent:\/\/auth\/callback\?/);
    expect(callback).not.toMatch(/token/i);
    const pid = app.process().pid;
    const via = await deliver(app, callback!);
    test.info().annotations.push({ type: "callback delivery", description: via });
    await expect(accountButton(window, state.member_email)).toBeVisible({ timeout: 60_000 });
    const popover = await openCloudPopover(window, state.member_email);
    const row = cloudPopoverRow(popover, instanceName);
    await expect(row).toBeVisible({ timeout: 60_000 });
    await expect(row).toContainText("运行中", { timeout: 60_000 });
    await window.keyboard.press("Escape");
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
    await enter(window, instanceID, { name: instanceName, email: state.member_email });
    await newWorkspace(window, instanceName);
    await expect.poll(() => descriptors.length, { timeout: 30_000 }).toBeGreaterThan(0);
    const descriptor = descriptors.at(-1)!;
    expect(descriptor.capabilities?.opengentPlatform).toBe(true);
    expect(descriptor.capabilities?.opengent).toEqual({
      modelGateway: true,
      modelsManaged: true,
      modelGatewayStatus: "ready",
    });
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
    const reply = marker("DGWB");
    await pickModel(window, { ...provider, models: [slugB] }, agent);
    await send(window, replyPrompt(reply));
    await waitReply(window, reply, 300_000);
    expect(threadID(window.url())).toBe(threadID(lastThread));
    lastReply = reply;
  });

  test("hibernate and wake back to the same thread", async () => {
    const { window } = desktop;
    await api.action(instanceID, "hibernate");
    await api.waitState(instanceID, "hibernated");
    const popover = await openCloudPopover(window, state.member_email);
    const row = cloudPopoverRow(popover, instanceName);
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
    const wakeBtn = row.getByRole("button", { name: /^(唤醒|打开|启动|Wake|Open|Start)$/ });
    if (await waitVisible(wakeBtn, 5_000)) {
      await wakeBtn.click();
    } else {
      await row.click();
    }
    await api.waitState(instanceID, "running");
    const runningPopover = await openCloudPopover(window, state.member_email);
    await expect(cloudPopoverRow(runningPopover, instanceName)).toContainText("运行中", {
      timeout: 120_000,
    });
    await window.keyboard.press("Escape");
    test.info().annotations.push({ type: "wake phases", description: [...phases].join(" → ") });
    await expect
      .poll(() => threadID(window.url()), { timeout: 120_000 })
      .toBe(threadID(lastThread));
    await expect(composer(window)).toBeVisible({ timeout: 120_000 });
    await expect(window.locator("main")).toContainText(lastReply, { timeout: 120_000 });
  });
});
