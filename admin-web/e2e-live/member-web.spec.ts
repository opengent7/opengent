import { readFileSync } from "node:fs";

import { expect, test } from "@playwright/test";

type MemberState = {
  member_email: string;
  member_password: string;
  tenant: string;
  project: string;
};

// Credentials stay in the 0600 ogctl state file; never attach it to test reports.
const statePath = process.env.E2E_STATE_FILE ?? process.env.OPENGENT_E2E_STATE;
const state = statePath ? (JSON.parse(readFileSync(statePath, "utf8")) as MemberState) : undefined;
test.skip(!state, "E2E_STATE_FILE is not set");

// Reports and traces would otherwise retain platform tokens and the secret form value.
test.use({ trace: "off", screenshot: "off", video: "off" });

test("member Web on a real Runtime, including P5 and CSP", async ({ page, playwright }) => {
  test.setTimeout(360_000);
  const csp: string[] = [];
  const instanceRequests: { origin: string; authorized: boolean }[] = [];
  const sockets: { origin: string; ticket: boolean }[] = [];
  page.on("console", (message) => {
    if (/Content Security Policy|Refused/i.test(message.text())) csp.push(message.text());
  });
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (
      url.hostname.startsWith("ins_") &&
      request.method() !== "OPTIONS" &&
      url.pathname !== "/_og/session"
    ) {
      instanceRequests.push({
        origin: url.origin,
        authorized: Boolean(request.headers()["x-opengent-authorization"]),
      });
    }
  });
  page.on("websocket", (socket) => {
    const url = new URL(socket.url());
    if (url.hostname.startsWith("ins_")) {
      sockets.push({ origin: url.origin, ticket: Boolean(url.searchParams.get("og_ticket")) });
    }
  });

  await page.goto("/");
  await expect(page.getByRole("heading", { name: "登录 OpenGent" })).toBeVisible();
  await page.getByLabel("邮箱").fill(state!.member_email);
  await page.getByLabel("密码").fill(state!.member_password);
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await expect(page.getByText("我的实例", { exact: true })).toBeVisible();

  const instanceName = `e2e-m3-${Date.now()}`;
  const dialog = page.locator("[data-slot=dialog-popup]");
  await page.getByRole("button", { name: "创建实例", exact: true }).first().click();
  await dialog.getByLabel("名称", { exact: true }).fill(instanceName);
  // prepare gives this member one project, which the create dialog selects automatically.
  const created = page.waitForResponse(
    (r) => new URL(r.url()).pathname === "/api/v1/instances" && r.request().method() === "POST",
  );
  await dialog.getByRole("button", { name: "创建", exact: true }).click();
  const creation = await created;
  expect(creation.ok()).toBe(true);
  expect((await creation.json()).instance.project_id).toBe(state!.project);
  const row = page.locator("[data-instance-id]", { hasText: instanceName });
  await expect(row).toContainText("运行中", { timeout: 180_000 });
  const instanceID = await row.getAttribute("data-instance-id");
  expect(instanceID).toBeTruthy();

  await page.locator("li", { has: row }).getByRole("button", { name: "实例操作" }).click();
  await page.getByRole("menuitem", { name: /详情|设置/ }).click();
  await expect(dialog.getByText("实例能力", { exact: true })).toBeVisible();
  await page.keyboard.press("Escape");
  await row.click();
  await expect.poll(() => instanceRequests.some((r) => r.authorized)).toBe(true);
  await expect.poll(() => sockets.some((s) => s.ticket)).toBe(true);

  await page.goto("/settings/providers");
  await expect(page.getByText("智能体由平台管理", { exact: true })).toBeVisible();
  await expect(page.getByText("Binary path", { exact: true })).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: /^(Install|Update|安装|更新)(\s|$)/i }),
  ).toHaveCount(0);
  // Leave settings through the app: a reload would restore the last route.
  await page.getByRole("link", { name: "Go to threads" }).click();

  await page
    .getByRole("button", { name: /Add project|添加项目/ })
    .first()
    .click();
  await page.getByText("Local folder", { exact: true }).click();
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
  await page.keyboard.press("Escape");
  await page.keyboard.press("Escape");
  await page
    .getByRole("button", { name: /Add project|添加项目/ })
    .first()
    .click();
  await page.getByText("新建工作区", { exact: true }).click();
  await page.getByRole("dialog").locator("input").first().fill("e2e-ws");
  await page.getByRole("dialog").locator("input").first().press("Enter");
  await expect(page.getByRole("dialog")).toHaveCount(0, { timeout: 30_000 });
  await expect(page.getByText("e2e-ws", { exact: true }).first()).toBeVisible();

  await page.getByRole("button", { name: state!.member_email, exact: true }).click();
  await page.getByRole("menuitem", { name: "个人设置" }).click();
  await Promise.all(
    ["个人资料", "个人模型密钥与 Git 凭据", "登录设备"].map((name) =>
      expect(dialog.getByText(name, { exact: true })).toBeVisible(),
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
  expect(await dialog.innerText()).not.toContain(secret);
  await expect(dialog.getByLabel("密钥值（只写）", { exact: true })).toHaveValue("");
  await secretRow.getByRole("button", { name: "删除", exact: true }).click();
  await page.getByRole("button", { name: /^(Confirm|确认)$/ }).click();
  await expect(dialog.getByText(secretName, { exact: false })).toHaveCount(0);
  await page.keyboard.press("Escape");

  // Use an isolated API context: only og_gw is sent, never the browser's platform credentials.
  const api = await playwright.request.newContext({ baseURL: new URL(page.url()).origin });
  try {
    const login = await api.post("/api/v1/auth/login", {
      data: { email: state!.member_email, password: state!.member_password },
    });
    expect(login.ok()).toBe(true);
    const { access_token: token } = await login.json();
    expect(typeof token).toBe("string");
    const ticketResponse = await api.post(`/api/v1/instances/${instanceID}/gateway-tickets`, {
      headers: { Authorization: `Bearer ${token}`, "X-OpenGent-Tenant": state!.tenant },
    });
    expect(ticketResponse.status()).toBe(201);
    const { ticket } = await ticketResponse.json();
    const origin = instanceRequests.find((r) => r.authorized)!.origin;
    const session = await api.get(`${origin}/_og/session?og_ticket=${encodeURIComponent(ticket)}`, {
      maxRedirects: 0,
    });
    expect(session.status()).toBeLessThan(400);
    const cookie = (await api.storageState()).cookies.find((c) => c.name === "og_gw");
    expect(Boolean(cookie)).toBe(true);
    const cookieOnly = await playwright.request.newContext();
    try {
      const rejected = await cookieOnly.post(`${origin}/api/ping`, {
        headers: { Cookie: `og_gw=${cookie!.value}`, Origin: origin },
        data: {},
        maxRedirects: 0,
      });
      expect(rejected.status()).toBe(403);
    } finally {
      await cookieOnly.dispose();
    }
  } finally {
    await api.dispose();
  }

  await page.getByRole("button", { name: state!.member_email, exact: true }).click();
  await page.getByRole("menuitem", { name: "退出登录" }).click();
  await expect(page.getByRole("heading", { name: "登录 OpenGent" })).toBeVisible();
  expect(instanceRequests.every((request) => request.authorized)).toBe(true);
  expect(sockets.every((socket) => socket.ticket)).toBe(true);
  expect(csp).toEqual([]);
});
