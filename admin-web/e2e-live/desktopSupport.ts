import { createReadStream, existsSync, statSync } from "node:fs";
import { createServer, type Server } from "node:http";
import { createRequire } from "node:module";
import type { AddressInfo } from "node:net";
import { extname, join, resolve, sep } from "node:path";

import {
  _electron,
  expect,
  type Browser,
  type ElectronApplication,
  type Page,
} from "@playwright/test";

export type Desktop = { app: ElectronApplication; window: Page };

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

export async function serveClient(root: string): Promise<Server> {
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

export async function freePort(): Promise<number> {
  const server = createServer();
  await new Promise<void>((done) => server.listen(0, "127.0.0.1", done));
  const { port } = server.address() as AddressInfo;
  await new Promise<void>((done) => server.close(() => done()));
  return port;
}

export async function closeDesktop(desktop: Desktop | undefined): Promise<void> {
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

export async function stubOpenExternal(app: ElectronApplication): Promise<void> {
  await app.evaluate(({ shell }) => {
    const opened: string[] = [];
    (globalThis as { opengentOpenedUrls?: string[] }).opengentOpenedUrls = opened;
    shell.openExternal = async (url: string) => {
      opened.push(url);
    };
  });
}

export async function waitForAppWindow(
  app: ElectronApplication,
  urlPrefix: string,
  timeout: number,
): Promise<Page> {
  const isAppWindow = (page: Page) => page.url().startsWith(urlPrefix);
  const window =
    app.windows().find(isAppWindow) ??
    (await app.waitForEvent("window", { predicate: isAppWindow, timeout }));
  window.setDefaultTimeout(30_000);
  return window;
}

export async function launchDevDesktop(opts: {
  desktopRoot: string;
  t3Home: string;
  renderer: Server;
  extraEnv?: Record<string, string>;
}): Promise<Desktop> {
  const appDir = join(opts.desktopRoot, "apps/desktop");
  const electron = createRequire(join(appDir, "package.json"))("electron") as string;
  const env: Record<string, string> = {};
  for (const [key, value] of Object.entries(process.env)) if (value !== undefined) env[key] = value;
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
    T3CODE_HOME: opts.t3Home,
    OPENGENT_REMOTE: "1",
    VITE_DEV_SERVER_URL: `http://127.0.0.1:${(opts.renderer.address() as AddressInfo).port}`,
    T3CODE_PORT: String(await freePort()),
    ...opts.extraEnv,
  });
  const app = await _electron.launch({
    executablePath: electron,
    args: [join(appDir, "dist-electron/main.cjs"), "--lang=zh-CN"],
    cwd: appDir,
    env,
    timeout: 90_000,
  });
  await stubOpenExternal(app);
  if (process.env.E2E_DESKTOP_DEBUG_SCREENSHOT) {
    app.process().stderr?.on("data", (chunk: Buffer) => {
      const line = chunk.toString().trim();
      if (/error|fail|refused|cors/i.test(line))
        console.log(`desktop stderr: ${line.slice(0, 300)}`);
    });
  }
  const window = await waitForAppWindow(app, "t3code-dev://", 90_000);
  await app.evaluate(({ BrowserWindow }) => {
    for (const browserWindow of BrowserWindow.getAllWindows())
      browserWindow.webContents.closeDevTools();
  });
  return { app, window };
}

export async function openPlatformSignInMenu(window: Page, initialTimeout = 90_000): Promise<void> {
  const signInTrigger = window.getByRole("button", { name: "登录 OpenGent", exact: true });
  const welcomeStart = window.getByRole("button", { name: /^(开始|Start|跳过|Skip)$/ }).first();
  await expect(signInTrigger.or(welcomeStart).first()).toBeVisible({ timeout: initialTimeout });
  if (
    !(await signInTrigger.isVisible().catch(() => false)) &&
    (await welcomeStart.isVisible().catch(() => false))
  ) {
    await welcomeStart.click();
  }
  await expect(signInTrigger).toBeVisible({ timeout: 90_000 });
  await signInTrigger.click();
  await window.getByRole("menuitem", { name: "登录 OpenGent", exact: true }).click();
}

export async function captureNativeSignInCallback(
  app: ElectronApplication,
  browser: Browser,
  credentials: { member_email: string; member_password: string },
): Promise<string> {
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
    await page.getByLabel(/邮箱|Email/).fill(credentials.member_email);
    await page.locator("input[type=password]").fill(credentials.member_password);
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
  return callback!;
}

export async function completeBrowserSignIn(
  app: ElectronApplication,
  browser: Browser,
  credentials: { member_email: string; member_password: string },
): Promise<void> {
  const callback = await captureNativeSignInCallback(app, browser, credentials);
  await app.evaluate(
    ({ app: electronApp }, url) => electronApp.emit("open-url", { preventDefault() {} }, url),
    callback,
  );
}
