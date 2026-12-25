import { createReadStream, existsSync, mkdtempSync, rmSync, statSync } from "node:fs";
import { createServer, type Server } from "node:http";
import { createRequire } from "node:module";
import type { AddressInfo } from "node:net";
import { tmpdir } from "node:os";
import { extname, join, resolve, sep } from "node:path";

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
  accountButton,
  cloudPopoverRow,
  confirmSignOut,
  RecoveryAPI,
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
  type ModelProvider,
  type RecoveryState,
} from "./memberRecoverySupport";

const desktopRoot = process.env.E2E_DESKTOP_ROOT;
const statePath = process.env.E2E_STATE_FILE ?? process.env.OPENGENT_E2E_STATE;
test.skip(!statePath, "E2E_STATE_FILE is not set");
test.skip(!desktopRoot, "E2E_DESKTOP_ROOT is not set (t3code checkout with a built desktop app)");
test.skip(
  process.env.GITHUB_ACTIONS === "true",
  "M3 desktop checks run only on development or test hosts",
);
test.describe.configure({ mode: "serial" });
test.setTimeout(420_000);

const MIME: Record<string, string> = {
  ".html": "text/html; charset=utf-8",
  ".js": "text/javascript",
  ".mjs": "text/javascript",
  ".css": "text/css",
  ".json": "application/json",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".ico": "image/x-icon",
  ".wasm": "application/wasm",
  ".woff2": "font/woff2",
  ".map": "application/json",
};

async function serveClient(root: string): Promise<Server> {
  const base = resolve(root);
  const server = createServer((req, res) => {
    const pathname = decodeURIComponent(new URL(req.url ?? "/", "http://localhost").pathname);
    let file = resolve(base, `.${pathname}`);
    if (file !== base && !file.startsWith(base + sep)) {
      res.writeHead(400).end();
      return;
    }
    if (!existsSync(file) || statSync(file).isDirectory()) file = join(base, "index.html");
    res.writeHead(200, { "Content-Type": MIME[extname(file)] ?? "application/octet-stream" });
    createReadStream(file).pipe(res);
  });
  await new Promise<void>((done) => server.listen(0, "127.0.0.1", done));
  return server;
}

type Desktop = { app: ElectronApplication; window: Page };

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
  const closed = await Promise.race([
    desktop.app.close().then(
      () => true,
      () => false,
    ),
    new Promise<boolean>((done) => setTimeout(() => done(false), 15_000)),
  ]);
  if (closed && child.exitCode === null && child.signalCode === null) {
    // external: Electron close() can return while the macOS app keeps running in the background.
    await new Promise<void>((done) => {
      const timer = setTimeout(done, 5_000);
      child.once("exit", () => {
        clearTimeout(timer);
        done();
      });
    });
  }
  if (child.exitCode === null && child.signalCode === null) child.kill("SIGKILL");
}

test.describe("member desktop on a real Runtime (§11.4.4, C20)", () => {
  let state: RecoveryState;
  let api: RecoveryAPI;
  let providers: ModelProvider[];
  let home: string;
  let renderer: Server;
  let browser: Browser;
  let desktop: Desktop;
  let instanceID: string;
  let instanceName: string;
  let platformURL: string;
  let lastThread: string | undefined;

  async function launch(): Promise<Desktop> {
    const appDir = join(desktopRoot!, "apps/desktop");
    const electron = createRequire(join(appDir, "package.json"))("electron") as string;
    const env: Record<string, string> = {};
    for (const [key, value] of Object.entries(process.env))
      if (value !== undefined) env[key] = value;
    for (const key of [
      "ELECTRON_RUN_AS_NODE",
      "VITE_HTTP_URL",
      "VITE_WS_URL",
      "T3CODE_DESKTOP_WS_URL",
      "T3_SERVICE_LAUNCHER_CONTEXT",
      "T3_BOOT_SERVICE_UNIT",
    ])
      delete env[key];
    Object.assign(env, {
      T3CODE_HOME: home,
      OPENGENT_REMOTE: "1",
      VITE_DEV_SERVER_URL: `http://127.0.0.1:${(renderer.address() as AddressInfo).port}`,
      T3CODE_PORT: String(await freePort()),
    });
    const app = await _electron.launch({
      executablePath: electron,
      args: [join(appDir, "dist-electron/main.cjs"), "--lang=zh-CN"],
      cwd: appDir,
      env,
      timeout: 90_000,
    });
    await app.evaluate(({ shell }) => {
      const opened: string[] = [];
      (globalThis as { opengentOpenedUrls?: string[] }).opengentOpenedUrls = opened;
      shell.openExternal = async (url: string) => {
        opened.push(url);
      };
    });
    if (process.env.E2E_DESKTOP_DEBUG_SCREENSHOT) {
      app.process().stderr?.on("data", (chunk: Buffer) => {
        const line = chunk.toString().trim();
        if (/error|fail|refused|cors/i.test(line))
          console.log(`desktop stderr: ${line.slice(0, 300)}`);
      });
    }
    const isAppWindow = (page: Page) => page.url().startsWith("t3code-dev://");
    const window =
      app.windows().find(isAppWindow) ??
      (await app.waitForEvent("window", { predicate: isAppWindow, timeout: 90_000 }));
    window.setDefaultTimeout(30_000);
    await app.evaluate(({ BrowserWindow }) => {
      for (const browserWindow of BrowserWindow.getAllWindows())
        browserWindow.webContents.closeDevTools();
    });
    return { app, window };
  }

  async function completeBrowserSignIn(app: ElectronApplication) {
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
    await app.evaluate(
      ({ app: electronApp }, url) => electronApp.emit("open-url", { preventDefault() {} }, url),
      callback!,
    );
  }

  test.beforeAll(async () => {
    state = readPrivateJSON(statePath!) as RecoveryState;
    const base = (process.env.E2E_BASE_URL ?? "http://localhost:8080").replace(/\/$/, "");
    platformURL = base;
    api = new RecoveryAPI(new URL(base).origin, state);
    providers = readProviders();
    await api.configureProviders(providers);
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
    home = mkdtempSync(join(tmpdir(), "og-desktop-e2e-"));
    renderer = await serveClient(join(desktopRoot!, "apps/server/dist/client"));
    browser = await chromium.launch();
    desktop = await launch();
  });

  // eslint-disable-next-line no-empty-pattern -- Playwright fixture callbacks require object destructuring.
  test.afterEach(async ({}, testInfo) => {
    const path = process.env.E2E_DESKTOP_DEBUG_SCREENSHOT;
    if (path && testInfo.status !== testInfo.expectedStatus) {
      const windows = desktop?.app.windows() ?? [];
      console.log(`desktop windows: ${windows.map((w) => w.url()).join(" | ") || "none"}`);
      await desktop?.window.screenshot({ path }).catch((error: unknown) => {
        console.log(`desktop screenshot failed: ${String(error).slice(0, 200)}`);
      });
    }
  });

  test.afterAll(async () => {
    await closeDesktop(desktop);
    await browser?.close().catch(() => undefined);
    await new Promise<void>((done) => (renderer ? renderer.close(() => done()) : done()));
    if (instanceID) await api.purge(instanceID);
    if (home) rmSync(home, { recursive: true, force: true });
  });

  test("first run: sign in to OpenGent platform through the system browser (D-147)", async () => {
    const { app, window } = desktop;
    await expect(window.getByText("选择使用方式", { exact: true })).toHaveCount(0);
    const signInTrigger = window.getByRole("button", { name: "登录 OpenGent", exact: true });
    const welcomeStart = window.getByRole("button", { name: /^(开始|Start|跳过|Skip)$/ }).first();
    await expect(signInTrigger.or(welcomeStart).first()).toBeVisible({ timeout: 90_000 });
    if (
      !(await signInTrigger.isVisible().catch(() => false)) &&
      (await welcomeStart.isVisible().catch(() => false))
    ) {
      await welcomeStart.click();
    }
    await expect(signInTrigger).toBeVisible({ timeout: 90_000 });
    await signInTrigger.click();
    await window.getByRole("menuitem", { name: "登录 OpenGent", exact: true }).click();
    await window.getByLabel("平台地址").fill(platformURL);
    await window.getByRole("button", { name: "在浏览器中登录", exact: true }).click();
    await completeBrowserSignIn(app);
    await expect(accountButton(window, state.member_email)).toBeVisible({ timeout: 60_000 });
    const popover = await openCloudPopover(window, state.member_email);
    const row = cloudPopoverRow(popover, instanceName);
    await expect(row).toBeVisible({ timeout: 60_000 });
    await expect(row).toContainText("运行中", { timeout: 60_000 });
  });

  test("enter the instance and run a turn on the platform model", async () => {
    const { window } = desktop;
    await enter(window, instanceID, { name: instanceName, email: state.member_email });
    await newWorkspace(window, instanceName);
    if (!providers[0]) {
      test
        .info()
        .annotations.push({ type: "skip", description: "Agent turn: no E2E_MODEL_PROVIDERS" });
      return;
    }
    const reply = marker("DESKTOP");
    await pickModel(window, providers[0]);
    await send(window, replyPrompt(reply));
    await expect(window).toHaveURL(threadURL, { timeout: 60_000 });
    await waitReply(window, reply);
    lastThread = window.url();
  });

  test("local and cloud environments coexist without restarting or signing out (D-147 / C20)", async () => {
    const { app, window } = desktop;
    const pid = app.process().pid;
    const origin = await window.evaluate(() => performance.timeOrigin);
    await window.getByRole("button", { name: /^(Settings|设置)$/ }).click();
    const settingsDialog = window.getByRole("dialog", { name: /^(Settings|设置)$/ });
    await expect(settingsDialog).toBeVisible({ timeout: 30_000 });
    await settingsDialog
      .getByRole("button", { name: /^(Connections|Environments|连接|环境)$/ })
      .first()
      .click();
    await expect(settingsDialog.getByText(instanceName, { exact: true }).first()).toBeVisible({
      timeout: 30_000,
    });
    await settingsDialog.getByRole("button", { name: /^(Close|关闭)$/ }).click();
    await expect(settingsDialog).toHaveCount(0, { timeout: 15_000 });
    const popover = await openCloudPopover(window, state.member_email);
    await expect(cloudPopoverRow(popover, instanceName)).toBeVisible({ timeout: 30_000 });
    await window.keyboard.press("Escape");
    expect(app.process().pid).toBe(pid);
    expect(await window.evaluate(() => performance.timeOrigin)).toBe(origin);
  });

  test("close and reopen: still signed in and cloud environment remains available", async () => {
    await closeDesktop(desktop);
    desktop = await launch();
    const { window } = desktop;
    await expect(accountButton(window, state.member_email)).toBeVisible({ timeout: 90_000 });
    await expect(window.getByText("选择使用方式", { exact: true })).toHaveCount(0);
    await enter(window, instanceID, { name: instanceName, email: state.member_email });
    if (lastThread) {
      const threadID = new URL(lastThread).pathname.split("/").at(-1);
      await expect
        .poll(() => new URL(window.url()).pathname.split("/").at(-1), { timeout: 120_000 })
        .toBe(threadID);
    }
    await expect(
      composer(window)
        .or(window.getByRole("button", { name: /^(Start without a project|不关联项目开始)$/ }))
        .first(),
    ).toBeVisible({ timeout: 120_000 });
  });

  test("sign out clears cloud environments and keeps local mode available", async () => {
    const { window } = desktop;
    await confirmSignOut(window, state.member_email);
    const signInButton = window.getByRole("button", { name: "登录 OpenGent", exact: true });
    await expect(signInButton).toBeVisible({ timeout: 60_000 });
    await window.getByRole("button", { name: /^(Settings|设置)$/ }).click();
    const settingsDialog = window.getByRole("dialog", { name: /^(Settings|设置)$/ });
    await expect(settingsDialog).toBeVisible({ timeout: 30_000 });
    await settingsDialog
      .getByRole("button", { name: /^(Connections|Environments|连接|环境)$/ })
      .first()
      .click();
    await expect(
      settingsDialog.getByRole("switch", { name: /^(Local environment|本地环境)$/ }),
    ).toBeChecked({ timeout: 30_000 });
    await expect(settingsDialog.getByText(instanceName, { exact: true })).toHaveCount(0, {
      timeout: 30_000,
    });
    await settingsDialog.getByRole("button", { name: /^(Close|关闭)$/ }).click();
    await expect(settingsDialog).toHaveCount(0, { timeout: 15_000 });
    await expect(signInButton).toBeVisible({ timeout: 30_000 });
    await expect(
      window
        .getByRole("button", {
          name: /^(Add project|添加项目|Start without a project|不关联项目开始)$/,
        })
        .first(),
    ).toBeVisible({ timeout: 30_000 });
  });
});
