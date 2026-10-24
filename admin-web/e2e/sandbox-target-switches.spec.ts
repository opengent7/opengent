import { expect, test } from "@playwright/test";

import { mockApi } from "./mockApi";

// 沙箱目标的管理员开关（D-083；用户待确认第 99、119 / 126、121 / 130 / 143、129、140 项）：系统设置中平台提供的驱动，机器详情中
// 目标创建后可以修改的设置。
test.describe("sandbox target switches", () => {
  test("super admin stops offering a sandbox driver", async ({ page }) => {
    const state = await mockApi(page, { persona: "superAdmin" });
    await page.goto("./platform/settings");
    const card = page.locator("[data-slot=card]").filter({ hasText: "沙箱平台驱动" });
    await expect(card.getByRole("switch", { name: "Vercel Sandbox" })).toBeChecked();
    await expect(card.getByRole("button", { name: "保存" })).toBeDisabled();
    await card.getByRole("switch", { name: "Vercel Sandbox" }).click();
    await card.getByRole("switch", { name: "Daytona" }).click();
    await card.getByRole("button", { name: "保存" }).click();
    await expect
      .poll(() => state.writes.find((w) => w.key === "PUT /platform/sandbox-driver-settings")?.body)
      .toEqual({ hidden_drivers: ["vercel", "daytona"] });
    await expect(card.getByRole("switch", { name: "Vercel Sandbox" })).not.toBeChecked();
  });

  test("tenant admin changes the settings of a sandbox target", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/targets");
    await page.getByRole("button", { name: "接入机器" }).first().click();
    const dialog = page.getByRole("dialog");
    await dialog.getByRole("button", { name: /沙箱平台/ }).click();
    await dialog.getByRole("button", { name: "OpenSandbox", exact: true }).click();
    await dialog.getByLabel("平台 API 地址").fill("http://10.0.0.5:8090");
    await dialog.getByLabel("并发限额").fill("3");
    await dialog.getByRole("button", { name: "下一步" }).click();
    await dialog.getByLabel("名称").fill("osb");
    await dialog.getByRole("button", { name: "下一步" }).click();
    await dialog.getByRole("button", { name: "创建并填写凭据" }).click();
    await dialog.getByLabel("API Key").fill("good-key");
    await dialog.getByRole("button", { name: "保存并校验" }).click();
    await dialog.getByRole("button", { name: "查看机器" }).click();
    await expect(page).toHaveURL(/targets\/tgt_osb/);
    // OpenSandbox 没有账号提示，不显示严格校验；驱动不支持自定义镜像时不显示开关。
    await expect(page.getByText("目标设置", { exact: true })).toBeVisible();
    await expect(page.getByRole("switch", { name: "严格账号校验" })).toHaveCount(0);
    await expect(page.getByRole("switch", { name: "运行自定义镜像" })).toHaveCount(0);

    // 模拟一台 Vercel 目标：驱动已不再提供、支持自定义镜像。
    const target = state.targets.find((x) => x.id === "tgt_osb")!;
    const sb = target.sandbox!;
    sb.driver = "vercel";
    sb.driver_offered = false;
    sb.capabilities = { ...(sb.capabilities as Record<string, unknown>), custom_image: true };
    sb.settings = {
      strict_account_checks: false,
      custom_images: true,
      snapshot_retention: 1,
      snapshot_expiration_days: 0,
      resource_shape: "round_up",
    };
    await page.reload();
    await expect(page.getByText("平台已不再提供这个驱动")).toBeVisible();
    await page.getByRole("switch", { name: "严格账号校验" }).click();
    await expect(page.getByText(/按校验失败处理，目标为不可用/)).toBeVisible();
    await page.getByRole("switch", { name: "运行自定义镜像" }).click();
    await page.getByLabel("保留快照份数").fill("11");
    await expect(page.getByRole("button", { name: "保存" })).toBeDisabled();
    await page.getByLabel("保留快照份数").fill("3");
    await page.getByLabel("快照过期天数").fill("30");
    await expect(page.getByText("长期休眠的实例可能丢失数据")).toBeVisible();
    await page.getByRole("combobox", { name: "规格与 Vercel 配比不符时" }).click();
    await page.getByRole("option", { name: "不调度到这里" }).click();
    await page.getByRole("button", { name: "保存" }).click();
    await expect
      .poll(
        () =>
          state.writes.find(
            (w) =>
              w.key === "PATCH /targets/tgt_osb" &&
              (w.body as Record<string, unknown>).sandbox_settings !== undefined,
          )?.body,
      )
      .toEqual({
        sandbox_settings: {
          strict_account_checks: true,
          custom_images: false,
          snapshot_retention: 3,
          snapshot_expiration_days: 30,
          resource_shape: "reject",
        },
      });
  });
});
