import { expect, test } from "@playwright/test";
import { mockApi, PASSWORD } from "./mockApi";

test("signup link, validation, slug conflict and email sent", async ({ page }) => {
  const api = await mockApi(page, { persona: "tenantAdmin", loggedIn: false, signupMode: "open" });
  await page.goto("./login");
  await page.getByRole("link", { name: "注册新租户" }).click();
  await expect(page.getByLabel("租户名称", { exact: true })).toBeVisible();
  await page.getByLabel("邮箱", { exact: true }).fill("new@example.com");
  await page.getByLabel("姓名", { exact: true }).fill("New Admin");
  await page.getByLabel("密码", { exact: true }).fill("too-short");
  await page.getByLabel("租户名称", { exact: true }).fill("New Tenant");
  await page.getByLabel("租户标识", { exact: true }).fill("new-tenant");
  await page.getByRole("button", { name: "发送验证邮件" }).click();
  await expect(page.getByText("密码须为 12–256 个字符。")).toBeVisible();
  expect(api.writes.find((w) => w.key === "POST /auth/signup")).toBeUndefined();
  await page.getByLabel("密码", { exact: true }).fill(PASSWORD);
  api.signupError = "CONFLICT";
  await page.getByRole("button", { name: "发送验证邮件" }).click();
  await expect(page.getByText("此租户标识已被使用，请更换。").first()).toBeVisible();
  api.signupError = undefined;
  await page.getByLabel("租户标识", { exact: true }).fill("available-tenant");
  await page.getByRole("button", { name: "发送验证邮件" }).click();
  await expect(page.getByText("请查收验证邮件", { exact: true })).toBeVisible();
  expect(api.writes.findLast((w) => w.key === "POST /auth/signup")?.body).toMatchObject({
    locale: "zh-CN",
    tenant_slug: "available-tenant",
  });
});

test("signup disabled hides login entry", async ({ page }) => {
  await mockApi(page, { persona: "tenantAdmin", loggedIn: false });
  await page.goto("./login");
  await expect(page.getByRole("button", { name: "登录", exact: true })).toBeVisible();
  await expect(page.getByRole("link", { name: "注册新租户" })).toHaveCount(0);
});

test("signup uses the current English UI locale", async ({ page }) => {
  const api = await mockApi(page, { persona: "tenantAdmin", loggedIn: false, signupMode: "open" });
  await page.addInitScript(() => localStorage.setItem("opengent:locale", "en-US"));
  await page.goto("./signup");
  await page.getByLabel("Email", { exact: true }).fill("new@example.com");
  await page.getByLabel("Name", { exact: true }).fill("New Admin");
  await page.getByLabel("Password", { exact: true }).fill(PASSWORD);
  await page.getByLabel("Tenant name", { exact: true }).fill("New Tenant");
  await page.getByLabel("Tenant slug", { exact: true }).fill("new-tenant");
  await page.getByRole("button", { name: "Send verification email", exact: true }).click();
  await expect(page.getByText("Check your email", { exact: true })).toBeVisible();
  expect(api.writes.find((w) => w.key === "POST /auth/signup")?.body).toMatchObject({
    locale: "en-US",
  });
});

test("tenant plan selection is hidden when no plans are available", async ({ page }) => {
  await mockApi(page, { persona: "tenantAdmin" });
  await page.goto("./t/acme/settings?tab=plan");
  await expect(page.getByRole("heading", { name: "配额与套餐" })).toBeVisible();
  await expect(page.getByText("可自选套餐", { exact: true })).toHaveCount(0);
});

for (const mode of ["open", "approval"] as const) {
  test(`signup verification waits for click in ${mode} mode`, async ({ page }) => {
    const api = await mockApi(page, { persona: "tenantAdmin", loggedIn: false, signupMode: mode });
    const authorizationHeaders: string[] = [];
    page.on("request", (request) => {
      const authorization = request.headers().authorization;
      if (authorization) authorizationHeaders.push(authorization);
    });
    await page.goto("./signup/verify#token=ogs_test");
    const confirm = page.getByRole("button", { name: "确认邮箱并继续" });
    await expect(confirm).toBeEnabled();
    await expect(page).toHaveURL(/\/admin\/signup\/verify$/);
    expect(api.writes.filter((w) => w.key === "POST /auth/signup:verify")).toHaveLength(0);
    await confirm.click();
    if (mode === "open") {
      await expect(page).toHaveURL(/\/admin\/t\/acme\/?$/);
      expect(api.loggedIn).toBe(true);
      expect(authorizationHeaders).toContain("Bearer signup-at");
    } else {
      await expect(page.getByText(/正在等待平台审批/)).toBeVisible();
      expect(api.loggedIn).toBe(false);
    }
    expect(api.writes.filter((w) => w.key === "POST /auth/signup:verify")).toHaveLength(1);
  });
}

test("signup requests approval and optional rejection reason with status filter", async ({
  page,
}) => {
  const api = await mockApi(page, { persona: "superAdmin" });
  api.signupRequests.push(
    ...["approve", "reject"].map((id) => ({
      id: `sgr_${id}`,
      email: `${id}@example.com`,
      name: id,
      tenant_name: `Tenant ${id}`,
      tenant_slug: id,
      status: "pending_approval" as const,
      created_at: "2026-10-20T08:00:00Z",
    })),
  );
  await page.goto("./platform/signup-requests");
  await expect(page.getByRole("link", { name: /^注册审批/ })).toBeVisible();
  await expect(page.getByRole("combobox", { name: "申请状态" })).toContainText("待平台审批");
  await page
    .getByRole("row")
    .filter({ hasText: "approve@example.com" })
    .getByRole("button", { name: "批准", exact: true })
    .click();
  await page.getByRole("alertdialog").getByRole("button", { name: "批准", exact: true }).click();
  await expect(page.getByRole("row").filter({ hasText: "approve@example.com" })).toHaveCount(0);
  expect(api.signupRequests[0]?.status).toBe("approved");
  await page
    .getByRole("row")
    .filter({ hasText: "reject@example.com" })
    .getByRole("button", { name: "拒绝", exact: true })
    .click();
  await page.getByRole("dialog").getByRole("button", { name: "拒绝", exact: true }).click();
  await expect(page.getByText("没有匹配的结果", { exact: true })).toBeVisible();
  expect(api.signupRequests[1]?.status).toBe("rejected");
  await page.getByRole("combobox", { name: "申请状态" }).click();
  await page.getByRole("option", { name: "全部状态", exact: true }).click();
  await expect(page.getByRole("row").filter({ hasText: "approve@example.com" })).toContainText(
    "已批准",
  );
  await expect(page.getByRole("row").filter({ hasText: "reject@example.com" })).toContainText(
    "已拒绝",
  );
});

test("tenant switches to a self-service plan after confirmation", async ({ page }) => {
  const api = await mockApi(page, { persona: "tenantAdmin" });
  api.plans[1]!.self_service = true;
  await page.goto("./t/acme/settings?tab=plan");
  await page.getByRole("button", { name: "切换套餐", exact: true }).click();
  await page
    .getByRole("alertdialog")
    .getByRole("button", { name: "切换套餐", exact: true })
    .click();
  await expect(page.getByRole("button", { name: "当前套餐", exact: true })).toBeDisabled();
  expect(api.tenants[0]!.plan_id).toBe("pln_pro");
  expect(api.writes.find((w) => w.key === "POST /tenants/tnt_acme:change-plan")?.body).toEqual({
    plan_id: "pln_pro",
  });
});

test("platform plan editor saves self-service switch", async ({ page }) => {
  const api = await mockApi(page, { persona: "superAdmin" });
  await page.goto("./platform/plans");
  const card = page.locator('[data-slot="card"]').filter({ hasText: "专业版" });
  await card.getByRole("switch", { name: "允许租户自助切换" }).click();
  await card.getByRole("button", { name: "保存", exact: true }).click();
  await expect.poll(() => api.plans[1]!.self_service).toBe(true);
});

test("runtime verification settings use tenant, project and user selects", async ({ page }) => {
  const api = await mockApi(page, { persona: "superAdmin" });
  const projectMemberRequests: { pathname: string; tenant?: string }[] = [];
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (url.pathname.endsWith("/projects/prj_web/members")) {
      projectMemberRequests.push({
        pathname: url.pathname,
        tenant: request.headers()["x-opengent-tenant"],
      });
    }
  });
  await page.goto("./platform/runtimes?tab=policy");
  const card = page
    .locator('[data-slot="card"]')
    .filter({ has: page.getByText("Runtime 验证", { exact: true }) });
  await card.getByRole("combobox", { name: "验证租户" }).click();
  await page.getByRole("option", { name: "Acme", exact: true }).click();
  await expect(card.getByRole("combobox", { name: "验证项目" })).toContainText("Web");
  await card.getByRole("combobox", { name: "验证所有者" }).click();
  await page.getByRole("option", { name: "Bob Li (bob@example.com)", exact: true }).click();
  await card.getByRole("combobox", { name: "实例规格（可选）" }).click();
  await page.getByRole("option", { name: "Standard (standard-2c4g)", exact: true }).click();
  await card.getByRole("button", { name: "保存", exact: true }).click();
  const expectedVerification = {
    tenant_id: "tnt_acme",
    project_id: "prj_web",
    owner_id: "usr_2",
    instance_class: "standard-2c4g",
  };
  await expect
    .poll(
      () => api.writes.find((w) => w.key === "PUT /platform/runtime-verification-settings")?.body,
    )
    .toEqual({ verification: expectedVerification });
  expect(api.writes.filter((w) => w.key === "PUT /settings")).toHaveLength(0);
  expect(api.verificationSettings).toEqual(expectedVerification);
  expect(projectMemberRequests).toContainEqual({
    pathname: "/api/v1/projects/prj_web/members",
    tenant: "tnt_acme",
  });
});

test("runtime verification reports and forced default require reason", async ({ page }) => {
  const api = await mockApi(page, {
    persona: "superAdmin",
    runtimeGate: true,
    runtimeVerificationStatus: "failed",
  });
  api.runtimes[1]!.status = "published";
  await page.goto("./platform/runtimes");
  await page.getByRole("button", { name: "0.4.0 的操作" }).click();
  await page.getByRole("menuitem", { name: "验证", exact: true }).click();
  const report = page.getByRole("dialog", { name: "0.4.0 验证报告", exact: true });
  await expect(report).toContainText("验证失败");
  await expect(report).toContainText("T3 版本");
  await expect(report).toContainText("跳过");
  await page.keyboard.press("Escape");
  await page.getByRole("button", { name: "0.4.0 的操作" }).click();
  await page.getByRole("menuitem", { name: "设为默认", exact: true }).click();
  const force = page.getByRole("dialog", { name: "强制继续", exact: true });
  await expect(force.getByRole("button", { name: "强制继续", exact: true })).toBeDisabled();
  await force.getByLabel("强制操作原因").fill("Emergency rollback");
  await force.getByRole("button", { name: "强制继续", exact: true }).click();
  await expect(force).toHaveCount(0);
  expect(api.writes.findLast((w) => w.key === "POST /runtimes/0.4.0:set-default")?.body).toEqual({
    force: true,
    reason: "Emergency rollback",
  });
  expect(api.runtimes[1]!.is_default).toBe(true);
});

test("runtime rollout gate supports force and reason", async ({ page }) => {
  const api = await mockApi(page, { persona: "superAdmin", runtimeGate: true });
  await page.goto("./platform/runtimes?tab=rollouts");
  await page.getByRole("button", { name: "创建发布计划", exact: true }).click();
  const dialog = page.getByRole("dialog", { name: "创建发布计划", exact: true });
  await dialog.getByRole("button", { name: "创建发布计划", exact: true }).click();
  await expect(dialog.getByRole("button", { name: "强制继续", exact: true })).toBeDisabled();
  await dialog.getByLabel("强制操作原因").fill("Approved emergency release");
  await dialog.getByRole("button", { name: "强制继续", exact: true }).click();
  await expect(dialog).toHaveCount(0);
  expect(api.rollouts[0]).toMatchObject({ force: true, reason: "Approved emergency release" });
});

test("a passed runtime verification allows setting default without force", async ({ page }) => {
  const api = await mockApi(page, { persona: "superAdmin", runtimeGate: true });
  api.runtimes[1]!.status = "published";
  await page.goto("./platform/runtimes");
  await page.getByRole("button", { name: "0.4.0 的操作" }).click();
  await page.getByRole("menuitem", { name: "验证报告", exact: true }).click();
  const reports = page.getByRole("dialog", { name: "0.4.0 验证报告", exact: true });
  await expect(reports).toContainText("尚无验证报告");
  await page.keyboard.press("Escape");
  await page.getByRole("button", { name: "0.4.0 的操作" }).click();
  await page.getByRole("menuitem", { name: "验证", exact: true }).click();
  await expect(reports).toContainText("验证通过");
  await page.keyboard.press("Escape");
  await page.getByRole("button", { name: "0.4.0 的操作" }).click();
  await page.getByRole("menuitem", { name: "设为默认", exact: true }).click();
  await page
    .getByRole("alertdialog")
    .getByRole("button", { name: "设为默认", exact: true })
    .click();
  await expect.poll(() => api.runtimes[1]!.is_default).toBe(true);
  expect(api.writes.find((w) => w.key === "POST /runtimes/0.4.0:set-default")?.body).toEqual({
    force: false,
  });
  await expect(page.getByRole("dialog", { name: "强制继续", exact: true })).toHaveCount(0);
});
