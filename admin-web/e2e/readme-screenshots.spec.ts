import { fileURLToPath } from "node:url";

import { expect, test } from "@playwright/test";

import { mockApi } from "./mockApi";

// 生成 README 截图：README_SCREENSHOTS=1 pnpm e2e readme-screenshots（平时 e2e 跳过）。
const OUT =
  process.env.README_SCREENSHOTS_DIR ??
  fileURLToPath(new URL("../../.github/assets/", import.meta.url));

const SHOTS = [
  { name: "dashboard", path: "./t/acme", mode: "light" },
  { name: "instances", path: "./t/acme/instances", mode: "dark" },
  { name: "usage", path: "./t/acme/usage", mode: "light" },
] as const;

test.describe("README screenshots", () => {
  test.skip(!process.env.README_SCREENSHOTS, "set README_SCREENSHOTS=1 to regenerate");
  test.use({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: 2, timezoneId: "UTC" });

  for (const locale of ["zh-CN", "en-US"] as const) {
    test.describe(locale, () => {
      test.use({ locale });

      for (const { name, path, mode } of SHOTS) {
        test(name, async ({ page }) => {
          await page.addInitScript(
            ([locale, mode]) => {
              localStorage.setItem("opengent:locale", locale);
              localStorage.setItem("opengent:theme", JSON.stringify({ mode, color: "zinc" }));
            },
            [locale, mode] as const,
          );
          await mockApi(page, { persona: "tenantAdmin" });
          await page.goto(path);
          await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
          await expect(page.locator("[data-slot=skeleton]")).toHaveCount(0);
          await page.screenshot({
            path: `${OUT}admin-web-${name}.${locale}.png`,
            animations: "disabled",
          });
        });
      }
    });
  }
});
