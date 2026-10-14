import { expect, test } from "@playwright/test";

import { mockApi } from "./mockApi";

test("renders the login page in the browser language", async ({ page }) => {
  await mockApi(page, { persona: "tenantAdmin", loggedIn: false });
  await page.goto("./login");
  await expect(page.getByText("登录 OpenGent 管理控制台")).toBeVisible();
  await expect(page).toHaveTitle("OpenGent Admin");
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
    if (m.type() === "error" && m.text().includes("Content Security Policy"))
      violations.push(m.text());
  });
  await mockApi(page, { persona: "tenantAdmin" });
  // 概览含图表（颜色变量）；品牌设置含 Logo 预览。
  await page.goto("./t/acme");
  await expect(page.getByText("今天已唤醒 4 次")).toBeVisible();
  await expect(page.locator("[data-slot=chart]").first()).toBeVisible();
  await page.goto("./t/acme/settings?tab=branding");
  await expect(page.getByLabel("主色", { exact: true })).toBeVisible();
  expect(violations).toEqual([]);
});
