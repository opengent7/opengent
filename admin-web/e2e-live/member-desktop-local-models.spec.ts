import { execFile } from "node:child_process";
import { createReadStream, existsSync, mkdirSync, mkdtempSync, rmSync, statSync } from "node:fs";
import { createServer, type Server } from "node:http";
import { createRequire } from "node:module";
import type { AddressInfo } from "node:net";
import { tmpdir } from "node:os";
import { extname, join, resolve, sep } from "node:path";
import { promisify } from "node:util";

import {
  _electron,
  chromium,
  expect,
  test,
  type Browser,
  type ElectronApplication,
  type Locator,
  type Page,
} from "@playwright/test";

import {
  RecoveryAPI,
  busy,
  composer,
  marker,
  readPrivateJSON,
  readProviders,
  replyPrompt,
  send,
  type ModelProvider,
  type RecoveryState,
} from "./memberRecoverySupport";
import {
  createConnection,
  publishRouteGroup,
  removeRouteGroup,
  sweepLeftovers,
} from "./modelGatewaySupport";

/* eslint-disable no-await-in-loop -- Wizard steps and polling depend on the preceding UI state. */

// Opt-in live spec (E2E_DESKTOP_LOCAL_MODELS=1 + E2E_DESKTOP_ROOT + E2E_STATE_FILE + E2E_MODEL_PROVIDERS; never on CI).
// Move ~/Library/Application Support/opengent-dev aside first; never override HOME (macOS safeStorage needs login keychain).
const statePath = process.env.E2E_STATE_FILE ?? process.env.OPENGENT_E2E_STATE;
const desktopRoot = process.env.E2E_DESKTOP_ROOT;
test.skip(!statePath, "E2E_STATE_FILE is not set");
test.skip(!desktopRoot, "E2E_DESKTOP_ROOT is not set (t3code checkout with a built dev desktop)");
test.skip(
  process.env.GITHUB_ACTIONS === "true",
  "Desktop checks run only on development or test hosts",
);
test.describe.configure({ mode: "serial" });
test.setTimeout(900_000);

const run = promisify(execFile);
const prefix = "e2e-dlm-";
const platformAgentIds = { claude: "opengent-claude", codex: "opengent-codex" } as const;
type PlatformAgent = keyof typeof platformAgentIds;
const clientProtocol: Record<PlatformAgent, "anthropic" | "responses"> = {
  claude: "anthropic",
  codex: "responses",
};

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

type Desktop = { app: ElectronApplication; window: Page };
type ModelKey = { id: string; name: string; status: string; project_id: string };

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
  if (closed && child.exitCode === null && child.signalCode === null)
    await new Promise<void>((done) => {
      const timer = setTimeout(done, 5_000);
      child.once("exit", () => {
        clearTimeout(timer);
        done();
      });
    });
  if (child.exitCode === null && child.signalCode === null) child.kill("SIGKILL");
}

const modeSwitch = (page: Page, mode: "platform" | "local") =>
  page.getByRole("button", { name: mode === "platform" ? "切换到平台模式" : "切换到本地模式" });

async function finishLocalFirstRun(page: Page) {
  const next = page.getByRole("button", {
    name: /^(Continue|Do not import projects|Skip|Done|Finish)\b/,
  });
  for (let step = 0; step < 10; step++) {
    if (await modeSwitch(page, "platform").isVisible()) {
      const blocked = (await page.locator('[role="dialog"]:visible').count()) > 0;
      if (!blocked) return;
    }
    if (await next.first().isVisible()) await next.first().click();
    else await page.waitForTimeout(1_000);
  }
  await expect(page.locator('[role="dialog"]:visible')).toHaveCount(0);
}

async function openProviders(page: Page) {
  await page.getByRole("button", { name: "Settings", exact: true }).first().click();
  const providers = page.getByRole("treeitem", { name: "Providers", exact: true });
  await expect(providers).toBeVisible({ timeout: 30_000 });
  await providers.click();
  await expect(platformModelsButton(page)).toBeVisible({ timeout: 60_000 });
}

const platformModelsButton = (page: Page) =>
  page.getByRole("button", { name: "使用 OpenGent 模型", exact: true }).first();

const providersDialog = (page: Page) =>
  page.getByRole("dialog").filter({ has: page.getByText("使用 OpenGent 模型", { exact: true }) });

async function leaveSettings(page: Page) {
  const settings = page.getByRole("dialog", { name: "Settings", exact: true });
  if ((await settings.count()) === 0) return;
  await settings.getByRole("button", { name: "Close", exact: true }).click();
  await expect(settings).toHaveCount(0, { timeout: 30_000 });
}

async function visible(locator: Locator, timeout: number): Promise<boolean> {
  return locator.waitFor({ state: "visible", timeout }).then(
    () => true,
    () => false,
  );
}

async function pickLocalModel(page: Page, instanceId: string, slug: string) {
  const slugLabel = new RegExp(slug.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"), "i");
  const trigger = page.locator('[data-chat-provider-model-picker="true"]').first();
  const picker = page.locator('[data-model-picker-content="true"]');
  await expect(trigger).toBeVisible({ timeout: 60_000 });
  await trigger.click();
  await expect(picker).toBeVisible();
  try {
    const entry = picker.locator(
      `[data-model-picker-sidebar="true"] [data-model-picker-provider="${instanceId}"] button`,
    );
    await expect(entry, `provider instance ${instanceId} must be offered`).toBeEnabled();
    await entry.click();
    const option = picker.getByRole("option").filter({ hasText: slugLabel }).first();
    await expect(option, `model ${slug} must be listed under ${instanceId}`).toBeVisible();
    if ((await option.getAttribute("data-selected")) === null) await option.click();
    if (await picker.isVisible()) await page.keyboard.press("Escape");
  } finally {
    if (await picker.isVisible()) await picker.getByPlaceholder("Search models...").press("Escape");
  }
  await expect(picker).toBeHidden();
  await expect(trigger).toContainText(slugLabel);
}

async function localTurn(page: Page, project: string, agent: PlatformAgent, slug: string) {
  await leaveSettings(page);
  const draft = page.getByRole("button", { name: `New thread in ${project}`, exact: true }).first();
  if (await visible(draft, 30_000)) await draft.click();
  await expect(composer(page)).toBeVisible({ timeout: 60_000 });
  await pickLocalModel(page, platformAgentIds[agent], slug);
  for (let attempt = 0; ; attempt++) {
    const reply = marker(agent === "claude" ? "DLMC" : "DLMX");
    await send(page, replyPrompt(reply));
    const text = await localReply(page, reply);
    if (text.includes(reply)) return reply;
    // Retry once on upstream character-drop typos while still recording the deviation.
    test.info().annotations.push({
      type: `${agent} reply deviation`,
      description: `the reply did not contain the ${reply.length}-character marker`,
    });
    if (attempt >= 1)
      throw new Error(`The ${agent} reply never matched the requested marker (two attempts)`);
  }
}

async function localReply(page: Page, marker: string, timeout = 300_000): Promise<string> {
  const prefix = marker.slice(0, 12).toLowerCase();
  const reply = page.locator('[data-message-role="assistant"]').last();
  await expect
    .poll(
      async () => {
        const text = (await reply.count()) > 0 ? (await reply.innerText()).replace(/\s+/g, "") : "";
        return {
          replied: text.toLowerCase().includes(prefix),
          finished: !(await busy(page).isVisible()),
        };
      },
      { timeout, message: "The real model must finish and return the requested token" },
    )
    .toEqual({ replied: true, finished: true });
  return (await reply.innerText()).replace(/\s+/g, "");
}

async function ledgerQuery(sql: string): Promise<string> {
  const project = process.env.E2E_COMPOSE_PROJECT ?? "opengent-e2e";
  const postgres = (
    await run("docker", [
      "ps",
      "-q",
      "--filter",
      `label=com.docker.compose.project=${project}`,
      "--filter",
      "label=com.docker.compose.service=postgres",
    ])
  ).stdout.trim();
  const container = postgres.split("\n")[0];
  if (!container) throw new Error(`no postgres container in compose project ${project}`);
  const { stdout } = await run("docker", [
    "exec",
    container,
    "psql",
    "-U",
    process.env.E2E_DB_USER ?? "opengent",
    "-d",
    process.env.E2E_DB_NAME ?? "opengent",
    "-At",
    "-c",
    sql,
  ]);
  return stdout.trim();
}

test.describe("member desktop local mode on the platform's models (D-098)", () => {
  let state: RecoveryState;
  let api: RecoveryAPI;
  let browser: Browser;
  let desktop: Desktop;
  let profile: string;
  let workspace: string;
  let projectTitle: string;
  let renderer: Server;
  let t3Home: string;
  let platformURL: string;
  const slugs: Record<PlatformAgent, string> = { claude: "", codex: "" };
  const connections: string[] = [];
  const groups: string[] = [];
  let originalPolicy: Record<string, unknown> | undefined;

  const keys = async (): Promise<ModelKey[]> => {
    const page = await api.call<{ items: ModelKey[] }>("/me/model-keys?page_size=100");
    return page.items;
  };

  const activeKeys = async (): Promise<ModelKey[]> =>
    (await keys()).filter((k) => k.status === "active");

  const issuedByThisFeature = (key: ModelKey) => key.name.startsWith("T3 · ");

  const setPolicy = async (patch: Record<string, unknown>) => {
    const current = await api.call<{ security_policy: Record<string, unknown> }>(
      `/tenants/${state.tenant}`,
      "GET",
      undefined,
      "admin",
    );
    originalPolicy ??= current.security_policy;
    await api.call(
      `/tenants/${state.tenant}/security-policy`,
      "PUT",
      { ...current.security_policy, ...patch },
      "admin",
    );
  };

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
      T3CODE_HOME: t3Home,
      OPENGENT_REMOTE: "1",
      VITE_DEV_SERVER_URL: `http://127.0.0.1:${(renderer.address() as AddressInfo).port}`,
      T3CODE_PORT: String(await freePort()),
      CLAUDE_CONFIG_DIR: join(profile, "claude"),
      CODEX_HOME: join(profile, "codex"),
      NO_PROXY: "localhost,127.0.0.1,::1",
      no_proxy: "localhost,127.0.0.1,::1",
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

  test.beforeAll(async () => {
    state = readPrivateJSON(statePath!) as RecoveryState;
    platformURL = (process.env.E2E_BASE_URL ?? "http://localhost:8080").replace(/\/$/, "");
    api = new RecoveryAPI(new URL(platformURL).origin, state);

    await setPolicy({ allow_model_virtual_keys: true });
    const providers = readProviders();
    if (!providers.length) throw new Error("E2E_MODEL_PROVIDERS is required (a real provider)");
    const sweepErrors: string[] = [];
    await sweepLeftovers(api, prefix, sweepErrors);
    expect(sweepErrors, "leftovers of an earlier run could not be removed").toEqual([]);
    for (const agent of ["claude", "codex"] as const) {
      const type = agent === "claude" ? "anthropic" : "openai";
      const provider = providers.find((p: ModelProvider) => p.type === type);
      if (!provider) throw new Error(`E2E_MODEL_PROVIDERS needs an ${type} provider`);
      const slug = `${prefix}${agent}-${Date.now()}`;
      const connection = await createConnection(api, {
        name: `${prefix}${agent}`,
        upstreamProvider: provider.type,
        baseURL: provider.base_url,
        apiKey: provider.api_key,
        projectID: state.project,
        backendModel: provider.models[0]!,
        protocol: clientProtocol[agent],
      });
      connections.push(connection);
      slugs[agent] = slug;
      await publishRouteGroup(api, {
        slug,
        projectID: state.project,
        connectionID: connection,
        backendModel: provider.models[0]!,
        protocol: clientProtocol[agent],
        onCreated: (id) => groups.push(id),
      });
    }
    const models = await api.call<{ items: { protocol: string; slug: string }[] }>(
      `/me/model-keys/models?project_id=${state.project}`,
    );
    for (const agent of ["claude", "codex"] as const)
      expect(
        models.items.some(
          (model) => model.protocol === clientProtocol[agent] && model.slug === slugs[agent],
        ),
        `${slugs[agent]} must be offered to ${agent}`,
      ).toBe(true);

    profile = mkdtempSync(join(tmpdir(), "og-desktop-lm-"));
    workspace = join(profile, "workspace");
    mkdirSync(workspace, { recursive: true });
    // Missing CODEX_HOME makes Codex report "Unavailable"; pre-create isolated CLI dirs.
    mkdirSync(join(profile, "claude"), { recursive: true });
    mkdirSync(join(profile, "codex"), { recursive: true });
    t3Home = join(profile, "t3");
    mkdirSync(t3Home, { recursive: true });
    projectTitle = `lm-${Date.now()}`;
    await run(
      process.execPath,
      [
        join(desktopRoot!, "apps/server/dist/bin.mjs"),
        "project",
        "add",
        workspace,
        "--title",
        projectTitle,
        "--base-dir",
        t3Home,
      ],
      { cwd: desktopRoot!, env: { ...process.env, NO_PROXY: "localhost,127.0.0.1,::1" } },
    );

    renderer = await serveClient(join(desktopRoot!, "apps/server/dist/client"));
    browser = await chromium.launch();
    desktop = await launch();
    const window = desktop.window;
    const modeChoice = window.getByText("选择使用方式", { exact: true });
    const sidebarSettings = window.getByRole("button", { name: "Settings", exact: true }).first();
    await expect(modeChoice.or(sidebarSettings).first()).toBeVisible({ timeout: 120_000 });
    if (await modeChoice.isVisible()) {
      await window.getByRole("button", { name: /OpenGent 平台/ }).click();
      await window.getByLabel("平台地址").fill(platformURL);
      await window.getByRole("button", { name: "在浏览器中登录", exact: true }).click();
      await completeBrowserSignIn(desktop.app);
    }
    const toLocal = modeSwitch(window, "local");
    await expect(toLocal.or(modeSwitch(window, "platform")).first()).toBeVisible({
      timeout: 120_000,
    });
    if (await toLocal.isVisible()) await toLocal.click();
    await finishLocalFirstRun(window);
    await openProviders(window);
  });

  // Opt-in local debug screenshot (off by default to avoid leaking account details); path must be outside the repo.
  // eslint-disable-next-line no-empty-pattern -- Playwright fixture callbacks require object destructuring.
  test.afterEach(async ({}, testInfo) => {
    const path = process.env.E2E_DESKTOP_DEBUG_SCREENSHOT;
    if (!path || testInfo.status === testInfo.expectedStatus) return;
    const text = await desktop?.window
      .locator("body")
      .innerText()
      .then((value) => value.replace(/\s+/g, " ").slice(0, 1_500))
      .catch(() => "unreadable");
    console.log(`desktop window: ${desktop?.window.url() ?? "none"}\n${text ?? ""}`);
    await desktop?.window.screenshot({ path }).catch((error: unknown) => {
      console.log(`desktop screenshot failed: ${String(error).slice(0, 200)}`);
    });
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
    await new Promise<void>((done) => (renderer ? renderer.close(() => done()) : done()));
    if (originalPolicy)
      await attempt("restore the tenant policy", () =>
        api.call(`/tenants/${state.tenant}/security-policy`, "PUT", originalPolicy, "admin"),
      );
    for (const id of groups) await attempt(`remove ${id}`, () => removeRouteGroup(api, { id }));
    for (const id of connections)
      await attempt("delete connection", () =>
        api.call(`/model-gateway/providers/${id}`, "DELETE", undefined, "admin"),
      );
    let remaining: ModelKey[] = [];
    await attempt("list keys", async () => {
      remaining = await keys();
    });
    for (const key of remaining.filter(
      (key) => issuedByThisFeature(key) && key.status === "active",
    ))
      await attempt(`revoke ${key.id}`, () => api.call(`/me/model-keys/${key.id}:revoke`, "POST"));
    if (profile) rmSync(profile, { recursive: true, force: true });
    expect(errors, "cleanup").toEqual([]);
  });

  test("apply writes both agents and one model API key", async () => {
    const { window } = desktop;
    await platformModelsButton(window).click();
    const dialog = providersDialog(window);
    await expect(dialog).toBeVisible();
    await expect(dialog.getByText("Claude Code", { exact: true })).toBeVisible({ timeout: 30_000 });
    const apply = dialog.getByRole("button", { name: "应用", exact: true });
    await expect(apply).toBeEnabled({ timeout: 30_000 });
    await apply.click();
    await expect(dialog).toBeHidden({ timeout: 60_000 });
    await expect(window.getByText(/已在 .* 中配置 OpenGent 模型/)).toBeVisible({ timeout: 30_000 });
    await expect(window.getByText("OpenGent Claude Code", { exact: true })).toBeVisible({
      timeout: 30_000,
    });
    await expect(window.getByText("OpenGent Codex", { exact: true })).toBeVisible();

    const active = await activeKeys();
    expect(active).toHaveLength(1);
    expect(active[0]!.name).toMatch(/^T3 · .+/);
    expect(active[0]!.project_id).toBe(state.project);
  });

  test("a real turn with each agent goes through the model gateway", async () => {
    const { window } = desktop;
    const claudeReply = await localTurn(window, projectTitle, "claude", slugs.claude);
    const codexReply = await localTurn(window, projectTitle, "codex", slugs.codex);
    test.info().annotations.push({
      type: "replies",
      description: `claude ${claudeReply.length} chars, codex ${codexReply.length} chars, both matched`,
    });

    const tenantID = (
      await api.call<{ id: string }>(`/tenants/${state.tenant}`, "GET", undefined, "admin")
    ).id;
    const where = `tenant_id='${tenantID}' AND project_id='${state.project}'`;
    const virtualSQL = `SELECT count(*) FROM llm_usage_events WHERE ${where} AND caller_kind='virtual_key' AND protocol_path='model_gateway' AND status='succeeded'`;
    const me = await api.call<{ user: { id: string } }>("/me");
    const mineSQL = `SELECT count(*) FROM llm_usage_events WHERE ${where} AND caller_kind='virtual_key' AND user_id='${me.user.id}' AND instance_id=''`;
    const counts = async () =>
      [Number(await ledgerQuery(virtualSQL)), Number(await ledgerQuery(mineSQL))] as const;
    await expect
      .poll(async () => (await counts()).every((count) => count >= 2), {
        timeout: 60_000,
        message: "both turns must land in the ledger as this member's virtual key calls",
      })
      .toBe(true);
    const rows = await ledgerQuery(
      `SELECT protocol_path, caller_kind, status, count(*) FROM llm_usage_events WHERE ${where} GROUP BY 1,2,3 ORDER BY 1,2,3`,
    );
    const [virtual, mine] = await counts();
    expect(virtual, `ledger rows (${rows})`).toBeGreaterThanOrEqual(2);
    expect(mine, `virtual key rows belong to the member (${rows})`).toBeGreaterThanOrEqual(2);
    const models = await ledgerQuery(
      `SELECT DISTINCT requested_model FROM llm_usage_events WHERE ${where} AND caller_kind='virtual_key' ORDER BY 1`,
    );
    for (const agent of ["claude", "codex"] as const)
      expect(models, `ledger models (${rows})`).toContain(slugs[agent]);
  });

  test("apply again replaces the key; remove deletes the agents and revokes it", async () => {
    const { window } = desktop;
    const before = (await activeKeys())[0]!;
    await openProviders(window);
    await platformModelsButton(window).click();
    const dialog = providersDialog(window);
    await expect(dialog).toBeVisible();
    await expect(dialog.getByRole("button", { name: "移除" })).toBeVisible();
    await dialog.getByRole("button", { name: "应用", exact: true }).click();
    await expect(dialog).toBeHidden({ timeout: 60_000 });
    await expect(window.getByText(/已在 .* 中配置 OpenGent 模型/)).toBeVisible({
      timeout: 30_000,
    });

    const active = await activeKeys();
    expect(active).toHaveLength(1);
    expect(active[0]!.id).not.toBe(before.id);
    const revoked = (await keys()).find((key) => key.id === before.id);
    expect(revoked?.status, "the previous key is revoked").toBe("revoked");

    await platformModelsButton(window).click();
    await expect(dialog).toBeVisible();
    await dialog.getByRole("button", { name: "移除" }).click();
    const confirm = window.getByRole("alertdialog");
    await expect(confirm).toBeVisible();
    await confirm.getByRole("button", { name: "Confirm", exact: true }).click();
    await expect(window.getByText(/已从 .* 移除 OpenGent 模型/)).toBeVisible({ timeout: 60_000 });
    await expect(window.getByText("OpenGent Claude Code", { exact: true })).toHaveCount(0);
    await expect(window.getByText("OpenGent Codex", { exact: true })).toHaveCount(0);
    expect((await activeKeys()).filter((key) => key.project_id === state.project)).toHaveLength(0);
  });

  test("the policy switch is explained and Apply stays disabled", async () => {
    const { window } = desktop;
    await setPolicy({ allow_model_virtual_keys: false });
    await platformModelsButton(window).click();
    const dialog = providersDialog(window);
    await expect(dialog).toBeVisible();
    await expect(dialog.getByText("你的组织未开启模型 API Key", { exact: false })).toBeVisible({
      timeout: 30_000,
    });
    await expect(dialog.getByRole("button", { name: "应用", exact: true })).toBeDisabled();
  });
});
