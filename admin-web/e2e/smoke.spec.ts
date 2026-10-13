import { expect, test } from "@playwright/test";

test("renders the console in the browser language", async ({ page }) => {
  await page.goto("./");
  await expect(page.getByRole("heading", { name: "欢迎使用 OpenGent" })).toBeVisible();
  await expect(page).toHaveTitle("OpenGent Admin");
});

test("theme and language preferences survive a reload without a flash", async ({ page }) => {
  await page.goto("./");
  await page.getByRole("button", { name: "深色" }).click();
  await page.getByRole("button", { name: "绿色" }).click();
  await page.getByRole("combobox").click();
  await page.getByRole("option", { name: "English" }).click();
  await expect(page.getByRole("heading", { name: "Welcome to OpenGent" })).toBeVisible();

  // 首屏脚本在任何应用代码之前设置主题：在 DOMContentLoaded 时检查。
  await page.reload({ waitUntil: "domcontentloaded" });
  const html = page.locator("html");
  await expect(html).toHaveClass(/dark/);
  await expect(html).toHaveAttribute("data-theme", "green");
  await expect(html).toHaveAttribute("lang", "en-US");
  await expect(page.getByRole("heading", { name: "Welcome to OpenGent" })).toBeVisible();
});

test("unknown pages show the not-found state", async ({ page }) => {
  await page.goto("./no-such-page");
  await expect(page.getByText("页面不存在")).toBeVisible();
});
