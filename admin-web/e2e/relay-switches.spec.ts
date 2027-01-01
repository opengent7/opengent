import { expect, test } from "@playwright/test";

import { mockApi } from "./mockApi";

test.describe("relay switches", () => {
  test("super admin changes the relay settings and approves a certificate renewal", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "superAdmin" });
    const soon = new Date(Date.now() + 5 * 24 * 3600 * 1000).toISOString();
    state.relayRenewals = [
      {
        id: "rcr_1",
        relay_name: "relay-hk",
        spki_sha256: "ab".repeat(32),
        status: "pending",
        current_not_after: soon,
        request_count: 3,
        last_requested_at: "2026-10-24T08:00:00Z",
        requested_by: "gateway:gw-0",
        issued_serial: "",
        created_at: "2026-10-24T06:00:00Z",
        updated_at: "2026-10-24T08:00:00Z",
      },
    ];
    await page.goto("./platform/settings?tab=sandbox");
    await expect(page.getByText("公网中继", { exact: true })).toBeVisible();
    await page.getByRole("combobox", { name: "谁可以选择平台入口" }).click();
    await page.getByRole("option", { name: "只有超级管理员" }).click();
    await expect(page.getByText(/只有超级管理员可以切换直连与公网中继/)).toBeVisible();
    const renewalToggle = page
      .getByTestId("relay-renewal-advanced")
      .getByRole("button", { name: "中继证书续期" });
    await expect(renewalToggle).toBeVisible();
    if ((await renewalToggle.getAttribute("aria-expanded")) !== "true") {
      await renewalToggle.click();
    }
    const renewalSelect = page.getByRole("combobox", { name: "中继证书续期" });
    await renewalSelect.click();
    await page.getByRole("option", { name: "需要超级管理员批准" }).click();
    await expect(
      renewalSelect
        .locator("xpath=ancestor::*[@data-slot='field']")
        .getByRole("button", { name: "查看说明" }),
    ).toHaveCount(0);
    await expect(page.getByText(/续期需要在下方批准/)).toBeVisible();
    const relayCard = page.locator("[data-slot=card]").filter({ hasText: "谁可以选择平台入口" });
    await relayCard.getByRole("button", { name: "保存" }).click();
    await expect
      .poll(() => state.writes.find((w) => w.key === "PUT /platform/relay-settings")?.body)
      .toEqual({ platform_entry_chooser: "super_admin_only", cert_renewal: "manual" });

    const row = page.getByRole("row", { name: /relay-hk/ });
    await expect(row.getByText("待批准")).toBeVisible();
    await expect(row.getByText("即将到期")).toBeVisible();
    await expect(page.getByText("有中继证书将在 14 天内到期，续期仍待批准。")).toBeVisible();
    await row.getByRole("button", { name: "批准续期" }).click();
    await page.getByRole("alertdialog").getByRole("button", { name: "批准续期" }).click();
    await expect.poll(() => state.relayRenewals[0]?.status).toBe("approved");
    await expect(row.getByText("已批准，待签发")).toBeVisible();
  });

  test("plans can allow the public relay", async ({ page }) => {
    const state = await mockApi(page, { persona: "superAdmin" });
    state.plans = [
      {
        id: "pln_default",
        key: "default",
        name: "默认套餐",
        default_quotas: { instances: 10 },
        is_default: true,
        allow_saas_sandbox: false,
        self_service: false,
        allow_relay: false,
      },
    ];
    await page.goto("./platform/plans");
    await page.getByRole("switch", { name: "允许公网中继" }).click();
    await page.getByRole("button", { name: "保存" }).click();
    await expect
      .poll(() => state.writes.find((w) => w.key === "PATCH /plans/pln_default")?.body)
      .toMatchObject({ allow_relay: true });
  });

  test("sandbox target detail sets the migration policy and respects a locked entry", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/targets");
    await page.getByRole("button", { name: "接入机器" }).first().click();
    const dialog = page.getByRole("dialog");
    await dialog.getByRole("button", { name: /沙箱平台/ }).click();
    await dialog.getByRole("button", { name: "OpenSandbox", exact: true }).click();
    await dialog.getByLabel("平台 API 地址").fill("http://10.0.0.5:8090");
    await dialog.getByLabel("名称").fill("osb");
    await dialog.getByLabel("API Key").fill("good-key");
    await dialog.getByRole("button", { name: "测试并保存" }).click();
    await expect(page).toHaveURL(/targets\/tgt_osb/);

    await page.getByRole("combobox", { name: "修改入口后的已有实例" }).click();
    await page.getByRole("option", { name: "下一次启动或唤醒时自动重建" }).click();
    await expect(page.getByText(/下次启动或唤醒时先创建快照/)).toBeVisible();
    await page.getByRole("button", { name: "保存" }).click();
    await expect
      .poll(
        () =>
          state.writes.find(
            (w) =>
              w.key === "PATCH /targets/tgt_osb" &&
              (w.body as Record<string, unknown>).platform_entry_migration !== undefined,
          )?.body,
      )
      .toEqual({ platform_entry_migration: "rebuild_on_next_wake" });

    const target = state.targets.find((x) => x.id === "tgt_osb")!;
    target.sandbox!.platform_entry_editable = false;
    target.sandbox!.relay_selectable = false;
    await page.reload();
    await expect(page.getByText("只有超级管理员可以修改沙箱机器的平台入口。")).toBeVisible();
    await expect(page.getByRole("button", { name: "公网中继" })).toBeDisabled();
  });
});
