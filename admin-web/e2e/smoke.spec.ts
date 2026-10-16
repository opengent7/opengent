import { expect, test } from "@playwright/test";

import { mockApi } from "./mockApi";

test("renders the login page in the browser language", async ({ page }) => {
  await mockApi(page, { persona: "tenantAdmin", loggedIn: false });
  await page.goto("./login");
  await expect(page.getByText("登录 OpenGent 管理控制台")).toBeVisible();
  await expect(page).toHaveTitle("OpenGent Admin");
});

test("login explains when SSO e-mail verification is required", async ({ page }) => {
  await mockApi(page, { persona: "tenantAdmin", loggedIn: false });
  await page.goto("./login?sso_error=verification_required");
  await expect(page.getByText("请检查邮箱并完成单点登录验证")).toBeVisible();
});

test("SSO verification previews the tenant, clears the token and restores the destination", async ({
  page,
}) => {
  const state = await mockApi(page, { persona: "tenantAdmin", loggedIn: false });
  await page.goto("./sso/verify#token=ogv_test");
  await expect(page.getByText(/租户:\s*Acme/)).toBeVisible();
  await expect(page).toHaveURL(/\/admin\/sso\/verify$/);
  expect(state.writes).toEqual([]);

  await page.getByRole("button", { name: "确认并登录" }).click();
  await expect(page).toHaveURL(/\/admin\/t\/acme\/projects$/);
  expect(state.writes).toContainEqual({
    key: "POST /auth/oidc:verify",
    body: { token: "ogv_test" },
  });
});

test("SSO verification can retry a temporary failure after clearing the URL token", async ({
  page,
}) => {
  const state = await mockApi(page, { persona: "tenantAdmin", loggedIn: false });
  let attempts = 0;
  await page.route("**/api/v1/auth/oidc:verify", async (route) => {
    attempts += 1;
    if (attempts > 1) return route.fallback();
    await route.fulfill({
      status: 503,
      contentType: "application/json",
      body: JSON.stringify({ error: { code: "INTERNAL", message: "Temporary failure" } }),
    });
  });
  await page.goto("./sso/verify#token=ogv_test");
  const confirm = page.getByRole("button", { name: "确认并登录" });
  await expect(confirm).toBeEnabled();
  await confirm.click();
  await expect(page.getByRole("alert")).toBeVisible();
  await expect(confirm).toBeEnabled();
  await expect(page).toHaveURL(/\/admin\/sso\/verify$/);
  await confirm.click();
  await expect(page).toHaveURL(/\/admin\/t\/acme\/projects$/);
  expect(attempts).toBe(2);
  expect(state.writes).toEqual([{ key: "POST /auth/oidc:verify", body: { token: "ogv_test" } }]);
});

test("invalid SSO verification links do not reveal the tenant or permit confirmation", async ({
  page,
}) => {
  const state = await mockApi(page, { persona: "tenantAdmin", loggedIn: false });
  await page.goto("./sso/verify#token=ogv_invalid");
  await expect(page.getByRole("alert")).toBeVisible();
  await expect(
    page.getByRole("button", { name: "确认并登录" }).and(page.locator(":enabled")),
  ).toHaveCount(0);
  await expect(page.getByText(/租户:\s*Acme/)).toHaveCount(0);
  await expect(page).toHaveURL(/\/admin\/sso\/verify$/);
  expect(state.writes).toEqual([]);
});

test("theme and language preferences survive a reload without a flash", async ({ page }) => {
  await mockApi(page, { persona: "tenantAdmin", loggedIn: false });
  await page.goto("./login");
  await page.getByRole("button", { name: "明暗模式" }).click();
  await page.getByRole("menuitemradio", { name: "深色" }).click();
  await page.getByRole("button", { name: "语言" }).click();
  await page.getByRole("menuitemradio", { name: "English" }).click();
  await expect(page.getByText("Sign in to the OpenGent admin console")).toBeVisible();

  // 首屏脚本在任何应用代码之前设置主题：在 DOMContentLoaded 时检查。
  await page.reload({ waitUntil: "domcontentloaded" });
  const html = page.locator("html");
  await expect(html).toHaveClass(/dark/);
  await expect(html).toHaveAttribute("lang", "en-US");
  await expect(page.getByText("Sign in to the OpenGent admin console")).toBeVisible();
});

test("unknown pages show the not-found state", async ({ page }) => {
  await mockApi(page, { persona: "tenantAdmin", loggedIn: false });
  await page.goto("./login/no-such-page");
  await expect(page.getByText("页面不存在")).toBeVisible();
});

test("pages run under the platform CSP without violations", async ({ page }) => {
  const violations: string[] = [];
  page.on("console", (m) => {
    if (
      m.type() === "error" &&
      (m.text().includes("Content Security Policy") || m.text().startsWith("CSP violation:"))
    )
      violations.push(m.text());
  });
  // Chromium may log only a fallback note for eval probes; use the actual event
  // so caught EvalErrors cannot make a CSP violation invisible to this check.
  await page.addInitScript(() => {
    document.addEventListener("securitypolicyviolation", (event) => {
      console.error(`CSP violation: ${event.effectiveDirective} ${event.blockedURI}`);
    });
  });
  await mockApi(page, { persona: "tenantAdmin" });
  // 概览含图表（颜色变量）；品牌设置含 Logo 预览。
  await page.goto("./t/acme");
  await expect(page.getByText("今天已唤醒 4 次")).toBeVisible();
  await expect(page.locator("[data-slot=chart]").first()).toBeVisible();
  await page.goto("./t/acme/settings?tab=branding");
  await expect(page.getByLabel("主色", { exact: true })).toBeVisible();
  await page.goto("./t/acme/projects");
  await page.getByRole("button", { name: "创建项目" }).first().click();
  await expect(page.getByRole("dialog").getByLabel("名称")).toBeVisible();
  expect(violations).toEqual([]);
});
