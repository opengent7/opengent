import { expect, type Request } from "@playwright/test";

import { test } from "./memberRecoveryFixtures";
import {
  cloudPopoverRow,
  confirmSignOut,
  openAddProject,
  openCloudPopover,
  readPrivateJSON,
  submitSignIn,
  type RecoveryState,
} from "./memberRecoverySupport";

async function privateFetch(url: string, init: RequestInit) {
  try {
    return await fetch(url, { ...init, signal: AbortSignal.timeout(30_000) });
  } catch {
    throw new Error("Private E2E HTTP request failed (request details omitted)");
  }
}

async function privateJSON<T>(response: Response): Promise<T> {
  try {
    return (await response.json()) as T;
  } catch {
    throw new Error("Invalid private E2E JSON response (contents omitted)");
  }
}

function responseCookie(response: Response, name: string) {
  const prefix = `${name}=`;
  const cookie = response.headers
    .get("set-cookie")
    ?.split(/,(?=\s*[^;,]+=)/)
    .find((part) => part.trimStart().startsWith(prefix));
  return cookie?.trimStart().slice(prefix.length).split(";", 1)[0];
}

const upstreamServiceHost = /(^|\.)(posthog\.com|clerk\.accounts\.dev|t3\.codes|t3\.chat)$/i;

const statePath = process.env.E2E_STATE_FILE ?? process.env.OPENGENT_E2E_STATE;
const state = statePath ? (readPrivateJSON(statePath) as RecoveryState) : undefined;
test.skip(!state, "E2E_STATE_FILE is not set");

test("member Web on a real Runtime, including P5, CSP and no upstream T3 services", async ({
  page,
  baseURL,
  platform,
}) => {
  test.setTimeout(360_000);
  const startedAt = Date.now();
  const platformOrigin = new URL(baseURL!).origin;
  const cleanupAPI = platform.api;
  await cleanupAPI.purgeOwnedInstances();
  let instanceID: string | undefined;
  let platformAuthorization: string | undefined;
  let cspViolations = 0;
  const instanceRequests: {
    request: Request;
    origin: string;
    method: string;
    path: string;
    authorized: boolean;
    at: number;
    status?: number;
  }[] = [];
  const sockets: { origin: string; ticket: boolean }[] = [];
  const connectResponses: { instanceId: string; status: number }[] = [];
  const upstreamRequests = new Set<string>();
  const externalHosts = new Set<string>();
  const recordHost = (raw: string) => {
    const url = new URL(raw);
    if (!url.protocol.startsWith("http") && !url.protocol.startsWith("ws")) return;
    if (upstreamServiceHost.test(url.hostname)) upstreamRequests.add(url.hostname);
    if (url.origin !== platformOrigin && !url.hostname.startsWith("ins_")) {
      externalHosts.add(url.hostname);
    }
  };
  page.on("console", (message) => {
    if (/Content Security Policy|Refused/i.test(message.text())) cspViolations++;
  });
  page.on("request", (request) => {
    recordHost(request.url());
    const url = new URL(request.url());
    if (url.origin === platformOrigin && url.pathname.startsWith("/api/v1/")) {
      const authorization = request.headers().authorization;
      if (authorization) platformAuthorization = authorization;
    }
    if (
      url.hostname.startsWith("ins_") &&
      request.method() !== "OPTIONS" &&
      url.pathname !== "/_og/session"
    ) {
      instanceRequests.push({
        request,
        origin: url.origin,
        method: request.method(),
        path: url.pathname + url.search,
        authorized: Boolean(request.headers()["x-opengent-authorization"]),
        at: Date.now() - startedAt,
      });
    }
  });
  page.on("websocket", (socket) => {
    recordHost(socket.url());
    const url = new URL(socket.url());
    if (url.hostname.startsWith("ins_")) {
      sockets.push({ origin: url.origin, ticket: Boolean(url.searchParams.get("og_ticket")) });
    }
  });
  page.on("response", (response) => {
    const url = new URL(response.url());
    if (
      url.origin === platformOrigin &&
      response.request().method() === "POST" &&
      /^\/api\/v1\/instances\/([^/]+):connect$/.test(url.pathname)
    ) {
      const match = /^\/api\/v1\/instances\/([^/]+):connect$/.exec(url.pathname);
      if (match?.[1]) {
        connectResponses.push({ instanceId: match[1], status: response.status() });
      }
    }
    if (url.hostname.startsWith("ins_") && url.pathname === "/.well-known/t3/environment") {
      const request = instanceRequests.find((entry) => entry.request === response.request());
      if (request) request.status = response.status();
    }
  });

  try {
    await page.goto("/");
    await submitSignIn(page, state!);

    const instanceName = `e2e-m3-${Date.now()}`;
    const dialog = page.locator("[data-slot=dialog-popup]");
    await page
      .getByRole("button", { name: /^(新建云端环境|创建实例)$/ })
      .first()
      .click();
    await dialog.getByLabel("名称", { exact: true }).fill(instanceName);
    const created = page.waitForResponse(
      (r) => new URL(r.url()).pathname === "/api/v1/instances" && r.request().method() === "POST",
    );
    await dialog.getByRole("button", { name: "创建", exact: true }).click();
    const creation = await created;
    expect(creation.ok()).toBe(true);
    const createdInstance = (await creation.json()).instance as { id: string; project_id: string };
    instanceID = createdInstance.id;
    cleanupAPI.registerInstance(instanceID);
    expect(createdInstance.project_id).toBe(state!.project);
    expect(instanceID).toBeTruthy();

    const popover = await openCloudPopover(page, state!.member_email);
    const row = cloudPopoverRow(popover, instanceName);
    await expect(row).toContainText("运行中", { timeout: 180_000 });
    await row.getByText(instanceName, { exact: true }).click();
    await dialog.getByRole("button", { name: /能力与 Agent|Capabilities/ }).click();
    await expect(dialog.getByText("实例能力", { exact: true })).toBeVisible();
    await page.keyboard.press("Escape");

    const openPopover = await openCloudPopover(page, state!.member_email);
    await cloudPopoverRow(openPopover, instanceName)
      .getByRole("button", { name: /^(打开|Open)$/ })
      .click();
    const targetHostPrefix = `${instanceID}.`;
    await expect
      .poll(() =>
        connectResponses.some(
          (entry) => entry.instanceId === instanceID && entry.status >= 200 && entry.status < 300,
        ),
      )
      .toBe(true);
    await expect
      .poll(() =>
        instanceRequests.some(
          (r) => r.authorized && new URL(r.origin).hostname.startsWith(targetHostPrefix),
        ),
      )
      .toBe(true);
    await expect
      .poll(() =>
        sockets.some((s) => s.ticket && new URL(s.origin).hostname.startsWith(targetHostPrefix)),
      )
      .toBe(true);

    await page.goto("/settings/providers");
    const settingsDialog = page.getByRole("dialog", { name: /^(Settings|设置)$/ });
    await expect(settingsDialog).toBeVisible({ timeout: 30_000 });
    await expect(
      settingsDialog.getByText(/由 OpenGent 管理|Managed by OpenGent|智能体由平台管理/).first(),
    ).toBeVisible({ timeout: 30_000 });
    const runtimeFold = settingsDialog
      .getByRole("button", { name: /^(Runtime|运行环境)$/ })
      .first();
    if (
      (await runtimeFold.isVisible().catch(() => false)) &&
      (await runtimeFold.getAttribute("aria-expanded")) === "false"
    ) {
      await runtimeFold.click();
    }
    const binaryPathInputs = settingsDialog.locator(
      'input[id$="-binaryPath"], input[aria-label*="binary path" i], input[aria-label*="可执行文件路径"]',
    );
    await expect(binaryPathInputs.first()).toBeVisible({ timeout: 30_000 });
    const binaryPathCount = await binaryPathInputs.count();
    expect(binaryPathCount).toBeGreaterThan(0);
    for (let i = 0; i < binaryPathCount; i++) {
      const lockedOrDisabled = await binaryPathInputs
        .nth(i)
        .evaluate(
          (el) =>
            (el as HTMLInputElement).disabled ||
            Boolean(el.closest('[inert], [aria-disabled="true"]')),
        );
      expect(lockedOrDisabled).toBe(true);
    }
    const accessibleBinaryPaths = settingsDialog.getByRole("textbox", {
      name: /binary path|可执行文件路径/i,
    });
    const accessibleBinaryPathCount = await accessibleBinaryPaths.count();
    for (let i = 0; i < accessibleBinaryPathCount; i++) {
      await expect(accessibleBinaryPaths.nth(i)).toBeDisabled();
    }
    await expect(
      settingsDialog.getByRole("button", { name: /^(Add variable|添加变量)$/ }),
    ).toBeDisabled();
    await expect(
      settingsDialog.getByRole("button", { name: /^(Install|Update|安装|更新)(\s|$)/i }),
    ).toHaveCount(0);
    await settingsDialog.getByRole("button", { name: /^(Close|关闭)$/ }).click();
    await expect(settingsDialog).toHaveCount(0, { timeout: 30_000 });

    await openAddProject(page);
    await page.getByText(/^(Local folder|本地文件夹)$/).click();
    const browser = page.getByRole("dialog");
    await expect(browser.getByText("/workspace", { exact: true }).first()).toBeVisible();
    await expect(browser.getByText("$HOME", { exact: true }).first()).toBeVisible();
    await expect(browser.getByRole("button", { name: "上传文件", exact: true })).toBeVisible();
    await expect(browser.getByRole("button", { name: "上传文件夹", exact: true })).toBeVisible();
    const file = browser.locator('input[type="file"]:not([webkitdirectory])');
    const fixture = {
      name: "e2e-upload.txt",
      mimeType: "text/plain",
      buffer: Buffer.from("M3 upload fixture\n"),
    };
    await file.setInputFiles(fixture);
    await expect(browser.getByText("上传完成", { exact: true })).toBeVisible();
    await file.setInputFiles(fixture);
    await expect(browser.getByText(/上传失败；已存在的文件不会被覆盖/)).toBeVisible();
    await browser.locator('input:not([type="file"])').first().fill("/etc/");
    await expect(
      browser.getByRole("button", { name: /^(Create & Add|Add|添加)(\s|$)/ }),
    ).toBeDisabled();
    for (let attempt = 0; attempt < 3; attempt++) {
      if ((await page.getByRole("dialog").count()) === 0) break;
      await page.keyboard.press("Escape");
      await page.waitForTimeout(200);
    }
    await expect(page.getByRole("dialog")).toHaveCount(0, { timeout: 15_000 });
    await openAddProject(page);
    await page.getByText("新建工作区", { exact: true }).click();
    const workspaceDialog = page.getByRole("dialog", { name: /^(Command palette|命令面板)$/ });
    await workspaceDialog.getByPlaceholder(/^(Project name|项目名称)$/).fill("e2e-ws");
    const createWorkspace = workspaceDialog.getByRole("button", {
      name: /^(Create \(Enter\)|创建(?:\s*\(Enter\))?)$/,
    });
    await expect(createWorkspace).toBeEnabled({ timeout: 30_000 });
    await createWorkspace.click();
    await expect(workspaceDialog).toBeHidden({ timeout: 60_000 });
    await expect(page.getByText("e2e-ws", { exact: true }).first()).toBeVisible();

    await page.getByRole("button", { name: state!.member_email, exact: true }).click();
    await page.getByRole("menuitem", { name: "个人设置" }).click();
    await Promise.all(
      ["个人资料", "个人模型密钥与 Git 凭据", "登录设备"].map((name) =>
        expect(dialog.getByRole("heading", { name, exact: true })).toBeVisible(),
      ),
    );
    const secretName = `m3-secret-${Date.now()}`;
    const secret = "e2e-secret-value-Q7z9";
    const secretForm = dialog.locator("form", {
      has: page.getByRole("button", { name: "创建密钥", exact: true }),
    });
    await secretForm.locator('input[name="name"]').fill(secretName);
    await secretForm.getByLabel("环境变量名", { exact: true }).fill("E2E_M3_SECRET");
    await secretForm.getByLabel("密钥值（只写）", { exact: true }).fill(secret);
    await secretForm.getByRole("button", { name: "创建密钥", exact: true }).click();
    const secretRow = dialog
      .locator("div", { has: page.getByText(secretName, { exact: false }) })
      .filter({ has: page.getByRole("button", { name: "删除", exact: true }) })
      .last();
    await expect(secretRow).toContainText("Q7z9");
    expect((await dialog.innerText()).includes(secret)).toBe(false);
    await expect(dialog.getByLabel("密钥值（只写）", { exact: true })).toHaveValue("");
    await secretRow.getByRole("button", { name: "删除", exact: true }).click();
    await page.getByRole("button", { name: /^(Confirm|确认)$/ }).click();
    await expect(dialog.getByText(secretName, { exact: false })).toHaveCount(0);
    await page.keyboard.press("Escape");

    const authorization = platformAuthorization;
    if (!authorization)
      throw new Error("Browser platform authorization was not observed (value omitted)");
    const ticketResponse = await privateFetch(
      `${platformOrigin}/api/v1/instances/${instanceID}/gateway-tickets`,
      {
        method: "POST",
        headers: { Authorization: authorization, "X-OpenGent-Tenant": state!.tenant },
      },
    );
    expect(ticketResponse.status).toBe(201);
    const { ticket } = await privateJSON<{ ticket: string }>(ticketResponse);
    const origin = instanceRequests.find(
      (r) => r.authorized && new URL(r.origin).hostname.startsWith(targetHostPrefix),
    )!.origin;
    const session = await privateFetch(
      `${origin}/_og/session?og_ticket=${encodeURIComponent(ticket)}`,
      { method: "GET", redirect: "manual" },
    );
    expect(session.status).toBeLessThan(400);
    const cookie = responseCookie(session, "og_gw");
    expect(Boolean(cookie)).toBe(true);
    const rejected = await privateFetch(`${origin}/api/ping`, {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        Cookie: `og_gw=${cookie!}`,
        Origin: origin,
      },
      body: "{}",
      redirect: "manual",
    });
    expect(rejected.status).toBe(403);

    const logoutStartedAt = Date.now() - startedAt;
    await confirmSignOut(page, state!.member_email);
    await expect(page.getByRole("heading", { name: "登录 OpenGent" })).toBeVisible();
    await page.waitForTimeout(500);
    const unauthorised = instanceRequests.filter((request) => !request.authorized);
    for (const request of unauthorised) {
      expect(request).toEqual(
        expect.objectContaining({
          method: "GET",
          path: "/.well-known/t3/environment",
          status: 401,
        }),
      );
    }
    expect(
      instanceRequests.some(
        (request) =>
          request.authorized &&
          request.path === "/.well-known/t3/environment" &&
          request.status === 200,
      ),
    ).toBe(true);
    expect(instanceRequests.filter((request) => request.at >= logoutStartedAt)).toEqual([]);
    expect(sockets.every((socket) => socket.ticket)).toBe(true);
    expect(cspViolations).toBe(0);
    test.info().annotations.push({
      type: "external hosts",
      description: [...externalHosts].sort().join(", ") || "none",
    });
    expect([...upstreamRequests]).toEqual([]);
  } finally {
    if (instanceID) await cleanupAPI.purge(instanceID);
  }
});
