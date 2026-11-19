import { fileURLToPath } from "node:url";

import { expect, test } from "@playwright/test";

import { mockApi } from "./mockApi";

// 生成根目录 README 中的界面截图：README_SCREENSHOTS=1 pnpm e2e readme-screenshots。
// 数据来自 mockApi，不含真实环境的信息；界面有明显变化时重新生成并提交，平时的 e2e 运行跳过。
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
  // 固定时区，截图里的日期与时间不随生成者的机器变化。
  test.use({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: 2, timezoneId: "UTC" });

  for (const locale of ["zh-CN", "en-US"] as const) {
    test.describe(locale, () => {
      // 原生日期输入框按浏览器语言显示，和界面语言保持一致。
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
