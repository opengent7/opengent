import { readFile } from "node:fs/promises";

import { expect, test } from "@playwright/test";

import { mockApi, PASSWORD } from "./mockApi";

for (const [id, name, state] of [
  ["ins_bob-dev", "bob-dev", "running"],
  ["ins_bob-old", "bob-old", "stopped"],
  ["ins_carol-api", "carol-api", "hibernated"],
] as const) {
  test(`upgrade ${state} instance with the platform default`, async ({ page }) => {
    const api = await mockApi(page, { persona: "tenantAdmin" });
    api.runtimes[0]!.is_default = false;
    Object.assign(api.runtimes[1]!, { status: "published", is_default: true });
    await page.goto(`./t/acme/instances/${id}`);
    const runtime = page.getByLabel("Runtime 版本", { exact: true });
    await expect(runtime.getByText("0.3.0", { exact: true })).toBeVisible();
    await expect(page.getByLabel("最低客户端版本", { exact: true })).toHaveText("0.3.0");
    await page.getByRole("button", { name: "升级 Runtime" }).click();
    await expect(page.getByRole("combobox", { name: "目标 Runtime 版本" })).toContainText(
      "0.4.0（平台默认）",
    );
    await page.getByRole("button", { name: "继续", exact: true }).click();
    await expect(page.getByRole("alertdialog")).toContainText(
      state === "running" ? "立即重启" : "下次启动",
    );
    await page.getByRole("alertdialog").getByRole("button", { name: "确定", exact: true }).click();
    await expect
      .poll(() => api.writes.find((w) => w.key === `POST /instances/${id}:upgrade`)?.body)
      .toEqual({ runtime_version_id: "rtv_2" });
    if (state === "running") {
      await expect(page.getByText(`${name} 的 Runtime 已升级`, { exact: true })).toBeVisible();
      await expect(runtime.getByText("0.4.0", { exact: true })).toBeVisible();
      await expect(page.getByRole("button", { name: "升级 Runtime" })).toBeVisible();
    } else {
      await expect(page.getByText("将在下次启动时生效", { exact: true })).toBeVisible();
      await expect(runtime.getByText("待生效：0.4.0", { exact: true })).toBeVisible();
      await expect(page.getByRole("button", { name: "升级 Runtime" })).toHaveCount(0);
    }
  });
}

test("upgrade waits for the custom image build when the tenant policy says so", async ({
  page,
}) => {
  const api = await mockApi(page, { persona: "tenantAdmin" });
  api.runtimes[0]!.is_default = false;
  Object.assign(api.runtimes[1]!, { status: "published", is_default: true });
  await page.route("**/api/v1/instances/ins_bob-dev:upgrade", (route) => {
    const instance = api.instances.find((x) => x.id === "ins_bob-dev")!;
    instance.pending_runtime_version_id = "rtv_2";
    return route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({ instance, waiting_image: true }),
    });
  });
  await page.goto("./t/acme/instances/ins_bob-dev");
  await page.getByRole("button", { name: "升级 Runtime" }).click();
  await page.getByRole("button", { name: "继续", exact: true }).click();
  await page.getByRole("alertdialog").getByRole("button", { name: "确定", exact: true }).click();
  await expect(page.getByText("镜像就绪后生效", { exact: true })).toBeVisible();
  await expect(
    page.getByText(/镜像正在为目标 Runtime 版本构建，完成后在下次启动时生效/),
  ).toBeVisible();
  await expect(page.getByText("bob-dev 的 Runtime 已升级", { exact: true })).toHaveCount(0);
});

test("upgrade hides when no published alternative exists", async ({ page }) => {
  await mockApi(page, { persona: "tenantAdmin" });
  await page.goto("./t/acme/instances/ins_bob-old");
  await expect(page.getByRole("heading", { name: "bob-old" })).toBeVisible();
  await expect(page.getByRole("button", { name: "升级 Runtime" })).toHaveCount(0);
});

test("create, pause, resume, promote and cancel a runtime rollout", async ({ page }) => {
  const api = await mockApi(page, { persona: "superAdmin" });
  api.runtimes[1]!.status = "published";
  await page.goto("./platform/runtimes?tab=rollouts");
  await expect(page.getByText("暂无发布计划", { exact: true })).toBeVisible();
  await page.getByRole("button", { name: "创建发布计划", exact: true }).click();
  const dialog = page.getByRole("dialog");
  await expect(dialog).toContainText("立即成为平台默认版本");
  await dialog.getByRole("combobox", { name: "Runtime 版本" }).click();
  await page.getByRole("option", { name: "0.4.0", exact: true }).click();
  await dialog.getByRole("combobox", { name: "策略", exact: true }).click();
  await page.getByRole("option", { name: "灰度发布", exact: true }).click();
  await dialog.getByLabel("灰度比例（%）").fill("25");
  await dialog.getByLabel("失败率暂停阈值（%）").fill("15");
  await dialog.getByRole("button", { name: "创建发布计划", exact: true }).click();
  await expect
    .poll(() => api.rollouts[0])
    .toMatchObject({
      runtime_version_id: "rtv_2",
      strategy: "canary",
      canary_percent: 25,
      failure_threshold_percent: 15,
    });
  const section = page.getByRole("region", { name: "发布计划", exact: true });
  await expect(section.getByRole("row", { name: /0.4.0.*灰度发布/ })).toContainText(
    "灰度 25%，失败阈值 15%",
  );
  await section.getByRole("button", { name: "暂停", exact: true }).click();
  await expect(section.getByText("已暂停", { exact: true })).toBeVisible();
  await expect(section.getByText("暂停原因：manual")).toBeVisible();
  await section.getByRole("button", { name: "恢复", exact: true }).click();
  await expect(section.getByText("进行中", { exact: true })).toBeVisible();
  await section.getByRole("button", { name: "扩大灰度", exact: true }).click();
  await page.getByRole("dialog").getByLabel("灰度比例（%）").fill("25");
  await expect(page.getByRole("dialog").getByRole("button", { name: "扩大灰度" })).toBeDisabled();
  await page.getByRole("dialog").getByLabel("灰度比例（%）").fill("50");
  await page.getByRole("dialog").getByRole("button", { name: "扩大灰度" }).click();
  await expect.poll(() => api.rollouts[0]?.canary_percent).toBe(50);
  await section.getByRole("button", { name: "取消计划" }).click();
  await page.getByRole("alertdialog").getByRole("button", { name: "取消计划" }).click();
  await expect(section.getByText("已取消", { exact: true })).toBeVisible();
  expect(api.runtimes[1]!.is_default).toBe(true);
});

test("maintenance window validates, persists, and can be cleared", async ({ page }) => {
  const api = await mockApi(page, { persona: "tenantAdmin" });
  await page.goto("./t/acme/settings");
  const card = page
    .locator("[data-slot=card]")
    .filter({ has: page.getByText("基本信息与维护", { exact: true }) });
  await expect(card).toContainText("Asia/Shanghai");
  await card.getByRole("switch", { name: "启用维护窗口" }).click();
  await expect(card.getByRole("button", { name: "保存" })).toBeDisabled();
  await card.getByRole("button", { name: "周日", exact: true }).click();
  await card.getByLabel("开始时间").fill("23:30");
  await card.getByRole("button", { name: "自定义", exact: true }).click();
  const duration = card.getByRole("spinbutton", { name: "持续时间（分钟）" });
  await duration.fill("29");
  await expect(card.getByRole("button", { name: "保存" })).toBeDisabled();
  await duration.fill("90");
  await card.getByRole("button", { name: "保存" }).click();
  await expect
    .poll(() => api.tenants[0]?.maintenance_window)
    .toEqual({ days: [0], start: "23:30", duration_minutes: 90 });
  await page.reload();
  await expect(card.getByLabel("开始时间")).toHaveValue("23:30");
  await expect(card.getByRole("spinbutton", { name: "持续时间（分钟）" })).toHaveValue("90");
  await card.getByRole("switch", { name: "启用维护窗口" }).click();
  await card.getByRole("button", { name: "保存" }).click();
  await expect.poll(() => api.tenants[0]?.maintenance_window).toBeNull();
});

test("tenant data export downloads ZIP and validates the audit range", async ({ page }) => {
  const api = await mockApi(page, { persona: "tenantAdmin" });
  await page.goto("./t/acme/settings");
  const downloadPromise = page.waitForEvent("download");
  await page.getByRole("button", { name: "下载数据 ZIP" }).click();
  const download = await downloadPromise;
  expect(download.suggestedFilename()).toBe("opengent-acme.zip");
  expect((await readFile((await download.path())!)).subarray(0, 2).toString()).toBe("PK");
  expect(api.exportRequests[0]).toMatchObject({ params: {}, authorization: "Bearer at" });
  await page.getByRole("button", { name: "自定义日期范围", exact: true }).click();
  await expect(page.getByRole("button", { name: "下载数据 ZIP" })).toBeDisabled();
  await page.getByLabel("审计开始日期").fill("2024-01-01");
  await page.getByLabel("审计结束日期").fill("2025-01-02");
  await expect(page.getByRole("button", { name: "下载数据 ZIP" })).toBeDisabled();
  await page.getByLabel("审计开始日期").fill("2026-10-01");
  await page.getByLabel("审计结束日期").fill("2026-10-19");
  const customDownload = page.waitForEvent("download");
  await page.getByRole("button", { name: "下载数据 ZIP" }).click();
  await customDownload;
  expect(api.exportRequests.at(-1)?.params).toEqual({
    from: "2026-10-01T00:00:00.000Z",
    to: "2026-10-20T00:00:00.000Z",
  });
});

test("delete requires exact slug and reason then removes tenant access", async ({ page }) => {
  const api = await mockApi(page, { persona: "tenantAdmin" });
  await page.goto("./t/acme/settings");
  await page.getByRole("button", { name: "删除租户", exact: true }).click();
  const dialog = page.getByRole("dialog");
  await expect(dialog).toContainText("30 天宽限期");
  await dialog.getByLabel("输入 acme 以确认").fill("Acme");
  await dialog.getByLabel("删除原因").fill("Workspace retired");
  await expect(dialog.getByRole("button", { name: "删除租户", exact: true })).toBeDisabled();
  await dialog.getByLabel("输入 acme 以确认").fill("acme");
  await dialog.getByRole("button", { name: "删除租户", exact: true }).click();
  await expect
    .poll(() => api.writes.find((w) => w.key === "POST /tenants/acme:delete")?.body)
    .toEqual({ confirm_slug: "acme", reason: "Workspace retired" });
  await expect(page).toHaveURL(/\/t\/acme\/settings$/);
  await expect(page.getByRole("button", { name: "撤销删除", exact: true })).toBeVisible();
  await page.goto("./t/acme");
  await expect(page).toHaveURL(/\/t\/acme\/settings$/);
});

test("super admin can see deletion deadline and restore tenant", async ({ page }) => {
  const api = await mockApi(page, { persona: "superAdmin" });
  Object.assign(api.tenants[0]!, {
    status: "deleting",
    previous_status: "suspended",
    delete_after: "2026-11-18T08:00:00Z",
  });
  await page.goto("./platform/tenants");
  await expect(page.getByText("删除中", { exact: true })).toBeVisible();
  await expect(page.getByText(/清除时间：/)).toBeVisible();
  await page.getByRole("button", { name: "Acme 的操作" }).click();
  await page.getByRole("menuitem", { name: "取消删除", exact: true }).click();
  await page
    .getByRole("alertdialog")
    .getByRole("button", { name: "取消删除", exact: true })
    .click();
  await expect.poll(() => api.tenants[0]!.status).toBe("suspended");
});

test("add and verify email domain, configure policies, and delete it", async ({ page }) => {
  const api = await mockApi(page, { persona: "tenantAdmin" });
  api.domainVerificationReady = false;
  await page.goto("./t/acme/settings?tab=sso");
  const card = page
    .locator("[data-slot=card]")
    .filter({ has: page.getByText("邮箱域名", { exact: true }) });
  await expect(card.getByText("尚未添加邮箱域名")).toBeVisible();
  await card.getByLabel("域名", { exact: true }).fill("acme.example");
  await card.getByRole("button", { name: "添加", exact: true }).click();
  await expect(card.getByLabel("TXT 记录名称", { exact: true })).toHaveValue(
    "_opengent-verification.acme.example",
  );
  await expect(card.getByLabel("TXT 记录值", { exact: true })).toHaveValue(
    "opengent-verification=proof",
  );
  await expect(card.getByRole("switch", { name: "首次 SSO 登录自动加入" })).toBeDisabled();
  await card.getByRole("button", { name: "验证", exact: true }).click();
  await expect(card.getByText(/预期 TXT 记录：_opengent-verification.acme.example/)).toBeVisible();
  api.domainVerificationReady = true;
  await card.getByRole("button", { name: "验证", exact: true }).click();
  await expect(card.getByText("已验证", { exact: true })).toBeVisible();
  await expect(card.getByLabel("TXT 记录名称", { exact: true })).toHaveCount(0);
  await card.getByRole("button", { name: "查看已验证的 DNS TXT 记录" }).click();
  await expect(card.getByLabel("TXT 记录名称", { exact: true })).toHaveValue(
    "_opengent-verification.acme.example",
  );
  await expect(card.getByRole("switch", { name: "首次 SSO 登录自动加入" })).toBeDisabled();
  await expect(card.getByRole("switch", { name: "强制使用 SSO" })).toBeDisabled();
  await expect(card.getByText(/请先在上方启用单点登录，再开启自动加入或强制 SSO/)).toBeVisible();
  api.ssoConfig = { enabled: true };
  await page.reload();
  await card.getByRole("switch", { name: "首次 SSO 登录自动加入" }).click();
  await expect.poll(() => api.domains[0]?.auto_join).toBe(true);
  await card.getByRole("switch", { name: "强制使用 SSO" }).click();
  await expect.poll(() => api.domains[0]?.require_sso).toBe(true);
  await card.getByRole("button", { name: "删除", exact: true }).click();
  await page.getByRole("alertdialog").getByRole("button", { name: "删除", exact: true }).click();
  await expect(card.getByText("尚未添加邮箱域名")).toBeVisible();
});

test("password login shows tenant SSO_REQUIRED action", async ({ page }) => {
  const api = await mockApi(page, { persona: "tenantAdmin", loggedIn: false });
  api.ssoRequiredTenant = "acme";
  await page.goto("./login");
  await page.getByLabel("邮箱", { exact: true }).fill("alice@acme.example");
  await page.getByLabel("密码", { exact: true }).fill(PASSWORD);
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await expect(page.getByText("租户 acme 要求通过企业 SSO 登录。", { exact: true })).toBeVisible();
  const request = page.waitForRequest((req) => req.url().includes("/auth/oidc/acme/authorize"));
  await page.getByRole("button", { name: "通过 acme SSO 登录", exact: true }).click();
  const reqUrl = new URL((await request).url());
  const nonce = reqUrl.searchParams.get("initiator_nonce");
  expect(nonce).toBeTruthy();
  expect(reqUrl.searchParams.get("return_to")).toBe(`/admin/?_og_sso_nonce=${nonce}`);
});
