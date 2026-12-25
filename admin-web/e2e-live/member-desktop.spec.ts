import { mkdtempSync, rmSync } from "node:fs";
import type { Server } from "node:http";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { chromium, expect, test, type Browser } from "@playwright/test";

import {
  closeDesktop,
  completeBrowserSignIn,
  launchDevDesktop,
  openPlatformSignInMenu,
  serveClient,
  type Desktop,
} from "./desktopSupport";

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
    desktop = await launchDevDesktop({ desktopRoot: desktopRoot!, t3Home: home, renderer });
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
    await openPlatformSignInMenu(window);
    await window.getByLabel("平台地址").fill(platformURL);
    await window.getByRole("button", { name: "在浏览器中登录", exact: true }).click();
    await completeBrowserSignIn(app, browser, state);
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
    desktop = await launchDevDesktop({ desktopRoot: desktopRoot!, t3Home: home, renderer });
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
