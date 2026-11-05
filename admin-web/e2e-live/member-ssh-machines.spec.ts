import { mkdtempSync, rmSync } from "node:fs";
import { createRequire } from "node:module";
import type { Server } from "node:http";
import type { AddressInfo } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";

import {
  _electron,
  chromium,
  expect,
  test,
  type Browser,
  type ElectronApplication,
  type Page,
} from "@playwright/test";

import { readPrivateJSON, type RecoveryState } from "./memberRecoverySupport";
import { closeDesktop, freePort, serveClient } from "./desktopSupport";

// Members' own SSH machines (plan-member-ssh-targets.md P5, D-093) on a real Runtime: in the desktop
// app the member adds a machine and installs the node agent over this computer's ssh; the instance is
// placed on it; the tenant switch freezes new machines and placements but not the running instance;
// removing the machine and uninstalling over ssh cleans up the host.
// Selected by E2E_MEMBER_SSH_HOST (an ssh destination with root or passwordless sudo that can reach
// the platform at the same URL, for example through ssh -R forwards) and E2E_DESKTOP_ROOT (a t3code
// checkout with OPENGENT_REMOTE=1 builds of apps/server and apps/desktop).
const desktopRoot = process.env.E2E_DESKTOP_ROOT;
const sshHost = process.env.E2E_MEMBER_SSH_HOST;
const statePath = process.env.E2E_STATE_FILE ?? process.env.OPENGENT_E2E_STATE;
test.skip(
  !statePath || !desktopRoot || !sshHost,
  "E2E_MEMBER_SSH_HOST and E2E_DESKTOP_ROOT not set",
);
test.describe.configure({ mode: "serial" });
test.setTimeout(900_000);

type Role = "admin" | "member";
type Target = { id: string; name: string; owner_id?: string | null; nodes_ready: number };
type ErrorBody = { error?: { code?: string; details?: { reason?: string } } };
type InstanceClass = {
  id: string;
  key: string;
  name: string;
  cpu_millis: number;
  memory_bytes: number;
  disk_bytes: number;
  sandbox_level: string;
  allowed_target_types: string[];
  allow_member_ssh_targets?: boolean;
  default: boolean;
};
type Instance = { id: string; state: string; node_id?: string | null; target_id?: string | null };

/** Platform calls that keep the status for negative checks; bodies are only read for error details. */
class API {
  private readonly tokens = new Map<Role, string>();
  constructor(
    private readonly origin: string,
    private readonly state: RecoveryState,
  ) {}

  private async token(role: Role) {
    const cached = this.tokens.get(role);
    if (cached) return cached;
    const response = await fetch(`${this.origin}/api/v1/auth/login`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        email: role === "member" ? this.state.member_email : this.state.admin_email,
        password: role === "member" ? this.state.member_password : this.state.admin_password,
        refresh_token_delivery: "body",
      }),
    });
    expect(response.status, `${role} sign-in`).toBe(200);
    const token = ((await response.json()) as { access_token: string }).access_token;
    this.tokens.set(role, token);
    return token;
  }

  async raw(role: Role, method: string, path: string, body?: unknown) {
    const response = await fetch(`${this.origin}/api/v1${path}`, {
      method,
      headers: {
        "Content-Type": "application/json",
        "X-OpenGent-Tenant": this.state.tenant,
        Authorization: `Bearer ${await this.token(role)}`,
      },
      ...(body === undefined ? {} : { body: JSON.stringify(body) }),
    });
    const text = await response.text();
    return { status: response.status, body: (text ? JSON.parse(text) : {}) as ErrorBody };
  }

  async call<T>(role: Role, method: string, path: string, body?: unknown): Promise<T> {
    const { status, body: result } = await this.raw(role, method, path, body);
    expect(status, `${method} ${path.split("?")[0]}: ${result.error?.code ?? ""}`).toBeLessThan(
      300,
    );
    return result as unknown as T;
  }

  async waitInstance(id: string, state: string) {
    await expect
      .poll(async () => (await this.call<Instance>("member", "GET", `/instances/${id}`)).state, {
        timeout: 600_000,
        intervals: [2000, 5000],
      })
      .toBe(state);
    return this.call<Instance>("member", "GET", `/instances/${id}`);
  }

  async setSwitch(allow: boolean) {
    const tenant = `/tenants/${this.state.tenant}`;
    const { security_policy: policy } = await this.call<{
      security_policy: Record<string, unknown>;
    }>("admin", "GET", tenant);
    await this.call("admin", "PUT", `${tenant}/security-policy`, {
      ...policy,
      allow_member_ssh_targets: allow,
    });
  }
}

test.describe("member SSH machines from the desktop app", () => {
  let state: RecoveryState;
  let api: API;
  let platformURL: string;
  let home: string;
  let renderer: Server;
  let browser: Browser;
  let app: ElectronApplication;
  let window: Page;
  let classID: string;
  let classBefore: InstanceClass | undefined;
  const machineName = `e2e-mssh-${Date.now()}`;
  let machineID: string;
  let instanceID: string | undefined;

  async function launch() {
    const appDir = join(desktopRoot!, "apps/desktop");
    const electron = createRequire(join(appDir, "package.json"))("electron") as string;
    const env: Record<string, string> = {};
    for (const [key, value] of Object.entries(process.env))
      if (value !== undefined) env[key] = value;
    for (const key of ["ELECTRON_RUN_AS_NODE", "VITE_HTTP_URL", "VITE_WS_URL"]) delete env[key];
    Object.assign(env, {
      T3CODE_HOME: home,
      OPENGENT_REMOTE: "1",
      VITE_DEV_SERVER_URL: `http://127.0.0.1:${(renderer.address() as AddressInfo).port}`,
      T3CODE_PORT: String(await freePort()),
    });
    app = await _electron.launch({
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
    window =
      app.windows().find(isAppWindow) ??
      (await app.waitForEvent("window", { predicate: isAppWindow, timeout: 90_000 }));
    window.setDefaultTimeout(30_000);
  }

  async function signIn() {
    await expect(window.getByText("选择使用方式", { exact: true })).toBeVisible({
      timeout: 90_000,
    });
    await window.getByRole("button", { name: /OpenGent 平台/ }).click();
    await window.getByLabel("平台地址").fill(platformURL);
    await window.getByRole("button", { name: "在浏览器中登录", exact: true }).click();
    let opened: string | undefined;
    await expect
      .poll(async () => {
        opened = await app.evaluate(() =>
          (globalThis as { opengentOpenedUrls?: string[] }).opengentOpenedUrls?.findLast((url) =>
            url.includes("/native-login"),
          ),
        );
        return Boolean(opened);
      })
      .toBe(true);
    const page = await browser.newPage({ locale: "zh-CN" });
    let callback: string | undefined;
    const capture = (url: string) => {
      if (url.startsWith("opengent://")) callback = url;
    };
    page.on("request", (request) => capture(request.url()));
    page.on("framenavigated", (frame) => capture(frame.url()));
    await page.goto(opened!);
    await page.getByLabel(/邮箱|Email/).fill(state.member_email);
    await page.locator("input[type=password]").fill(state.member_password);
    await page.locator("button[type=submit]").first().click();
    const confirm = page.getByRole("button", { name: /Continue as|以.*继续|继续/ });
    await expect
      .poll(async () => {
        if (!callback && (await confirm.isVisible())) await confirm.click();
        return Boolean(callback);
      })
      .toBe(true);
    await page.close();
    await app.evaluate(
      ({ app: electronApp }, url) => electronApp.emit("open-url", { preventDefault() {} }, url),
      callback!,
    );
    await expect(window.getByRole("button", { name: state.member_email })).toBeVisible({
      timeout: 60_000,
    });
  }

  const machines = () => window.getByRole("region", { name: "我的机器" });
  const machineRow = () => machines().locator("div.grid", { hasText: machineName }).first();

  async function openMachines() {
    if (await machines().isVisible()) return;
    await window.getByRole("button", { name: state.member_email }).click();
    await window.getByRole("menuitem", { name: "个人设置" }).click();
    await expect(machines()).toBeVisible();
  }

  test.beforeAll(async () => {
    test.setTimeout(300_000);
    state = readPrivateJSON(statePath!) as RecoveryState;
    platformURL = (process.env.E2E_BASE_URL ?? "http://localhost:8080").replace(/\/$/, "");
    api = new API(new URL(platformURL).origin, state);
    // The instance class must allow members' own SSH machines (decision 7, off by default).
    const classes = await api.call<{ items: InstanceClass[] }>("admin", "GET", "/instance-classes");
    // New instances without a class use the default one; it must be a standard class.
    const cls = classes.items.find((item) => item.default && item.sandbox_level === "standard")!;
    classID = cls.id;
    classBefore = cls;
    await api.call("admin", "PUT", `/instance-classes/${cls.id}`, {
      key: cls.key,
      name: cls.name,
      cpu_millis: cls.cpu_millis,
      memory_bytes: cls.memory_bytes,
      disk_bytes: cls.disk_bytes,
      sandbox_level: cls.sandbox_level,
      allowed_target_types: cls.allowed_target_types,
      allow_member_ssh_targets: true,
    });
    await api.setSwitch(true);
    home = mkdtempSync(join(tmpdir(), "og-mssh-e2e-"));
    renderer = await serveClient(join(desktopRoot!, "apps/server/dist/client"));
    browser = await chromium.launch();
    await launch();
    await signIn();
  });

  // Opt-in failure screenshot for local debugging (off by default: it can show account details).
  // eslint-disable-next-line no-empty-pattern -- Playwright fixture callbacks require object destructuring.
  test.afterEach(async ({}, testInfo) => {
    const path = process.env.E2E_DESKTOP_DEBUG_SCREENSHOT;
    if (path && window && testInfo.status !== testInfo.expectedStatus)
      await window.screenshot({ path }).catch(() => undefined);
  });

  test.afterAll(async () => {
    test.setTimeout(120_000);
    if (instanceID) await api.raw("admin", "DELETE", `/instances/${instanceID}?force=true`);
    if (classBefore) {
      await api.raw("admin", "PUT", `/instance-classes/${classID}`, {
        key: classBefore.key,
        name: classBefore.name,
        cpu_millis: classBefore.cpu_millis,
        memory_bytes: classBefore.memory_bytes,
        disk_bytes: classBefore.disk_bytes,
        sandbox_level: classBefore.sandbox_level,
        allowed_target_types: classBefore.allowed_target_types,
        allow_member_ssh_targets: classBefore.allow_member_ssh_targets ?? false,
      });
    }
    await api.setSwitch(true).catch(() => undefined);
    if (app) await closeDesktop({ app, window });
    await browser?.close().catch(() => undefined);
    await new Promise<void>((done) => (renderer ? renderer.close(() => done()) : done()));
    if (home) rmSync(home, { recursive: true, force: true });
  });

  test("add a machine and install the node agent over this computer's ssh", async () => {
    await openMachines();
    await machines().getByLabel("机器名称").fill(machineName);
    await machines().getByRole("button", { name: "添加机器" }).click();
    await expect(machineRow()).toContainText("尚未安装");
    const targets = await api.call<{ items: Target[] }>("member", "GET", "/targets");
    machineID = targets.items.find((target) => target.name === machineName)!.id;
    await machineRow()
      .getByLabel(/SSH 主机/)
      .fill(sshHost!);
    await machineRow().getByRole("button", { name: "经 SSH 安装" }).click();
    await expect(machineRow().getByText("正在用本机的 SSH 连接主机并安装")).toBeVisible();
    const outcome = machineRow().getByText(/^(已完成。|失败：)/);
    await expect(outcome).toBeVisible({ timeout: 900_000 });
    await expect(outcome).toHaveText("已完成。");
    await expect(machineRow().locator("pre")).toContainText("== install");
    await expect
      .poll(
        async () => (await api.call<Target>("member", "GET", `/targets/${machineID}`)).nodes_ready,
        {
          timeout: 180_000,
          intervals: [2000],
        },
      )
      .toBe(1);
    // Tenant admins see the machine read-only and were notified about the new node.
    const asAdmin = await api.call<Target>("admin", "GET", `/targets/${machineID}`);
    expect(asAdmin.owner_id).toBeTruthy();
    expect(
      (await api.raw("admin", "POST", `/targets/${machineID}/registration-tokens`)).status,
    ).toBe(403);
  });

  test("the member's instance runs on the machine; freezing keeps it running", async () => {
    const created = await api.call<{ instance: Instance }>("member", "POST", "/instances", {
      name: `e2e-mssh-${Date.now()}`,
      project_id: state.project,
      target_id: machineID,
    });
    instanceID = created.instance.id;
    const running = await api.waitInstance(instanceID, "running");
    expect(running.target_id).toBe(machineID);
    const nodeID = running.node_id;

    await api.setSwitch(false);
    const frozen = await api.raw("member", "POST", "/targets", { name: "frozen", type: "ssh" });
    expect(frozen.status).toBe(403);
    expect(frozen.body.error?.details?.reason).toBe("member_ssh_targets_disabled");
    const placed = await api.raw("member", "POST", "/instances", {
      name: `e2e-mssh-frozen-${Date.now()}`,
      project_id: state.project,
      target_id: machineID,
    });
    expect(placed.status).toBe(409);
    const restart = await api.call<{ operation: { id: string } }>(
      "member",
      "POST",
      `/instances/${instanceID}:restart`,
    );
    expect(restart.operation.id).toBeTruthy();
    const restarted = await api.waitInstance(instanceID, "running");
    expect(restarted.node_id).toBe(nodeID);
    await expect(async () => {
      await machineRow().getByRole("button", { name: "安装命令" }).click();
      await expect(machineRow().getByText(/没有允许成员自行接入 SSH 机器/)).toBeVisible();
    }).toPass();

    await api.setSwitch(true);
    expect(
      (await api.raw("member", "POST", `/targets/${machineID}/registration-tokens`)).status,
    ).toBe(201);
  });

  test("remove the machine and uninstall the node agent over ssh", async () => {
    const confirm = () => window.getByRole("button", { name: "Confirm", exact: true }).click();
    // A deleted instance stays in its grace period and keeps the node; removal says why.
    await api.call("member", "DELETE", `/instances/${instanceID}`);
    await machineRow().getByRole("button", { name: "移除机器" }).click();
    await confirm();
    await expect(machineRow().getByText(/暂时不能移除/)).toBeVisible();
    // The member's delete is still stopping the instance; the purge is accepted once it finishes.
    await expect
      .poll(
        async () =>
          (await api.raw("admin", "DELETE", `/instances/${instanceID}?force=true`)).status,
        { timeout: 120_000, intervals: [2000] },
      )
      .toBe(202);
    await expect
      .poll(async () => (await api.raw("member", "GET", `/instances/${instanceID}`)).status, {
        timeout: 300_000,
        intervals: [2000, 5000],
      })
      .toBe(404);
    instanceID = undefined;
    await machineRow().getByRole("button", { name: "移除机器" }).click();
    await confirm();
    await expect(
      machines().getByText(new RegExp(`机器“${machineName}”已从平台移除`)),
    ).toBeVisible();
    expect((await api.raw("member", "GET", `/targets/${machineID}`)).status).toBe(404);
    await machines()
      .getByRole("button", { name: /经 SSH 在 .* 上卸载/ })
      .click();
    const uninstalled = machines().getByText(/^(已完成。|失败：)/);
    await expect(uninstalled).toBeVisible({ timeout: 300_000 });
    await expect(uninstalled).toHaveText("已完成。");
  });
});
