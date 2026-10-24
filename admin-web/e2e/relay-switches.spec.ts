import { expect, test } from "@playwright/test";

import { mockApi } from "./mockApi";

// 公网中继的管理员开关（确认事项 34/53、49、54）：系统设置中的中继设置与续期申请、套餐的“允许公网中继”、机器详情中的平台入口
// 权限与修改入口后已有实例的处理。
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
    await page.goto("./platform/settings");
    await expect(page.getByText("公网中继", { exact: true })).toBeVisible();
    await page.getByRole("combobox", { name: "谁可以选择平台入口" }).click();
    await page.getByRole("option", { name: "只有超级管理员" }).click();
    await page.getByRole("combobox", { name: "中继证书续期" }).click();
    await page.getByRole("option", { name: "需要超级管理员批准" }).click();
    await expect(page.getByText(/续期请求登记为待批准的申请/)).toBeVisible();
    const relayCard = page.locator("[data-slot=card]").filter({ hasText: "谁可以选择平台入口" });
    await relayCard.getByRole("button", { name: "保存" }).click();
    await expect
      .poll(() => state.writes.find((w) => w.key === "PUT /platform/relay-settings")?.body)
      .toEqual({ platform_entry_chooser: "super_admin_only", cert_renewal: "manual" });

    // 续期申请：剩余不到 14 天时突出显示；批准需要确认。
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
    await dialog.getByLabel("并发限额").fill("3");
    await dialog.getByRole("button", { name: "下一步" }).click();
    await dialog.getByLabel("名称").fill("osb");
    await dialog.getByRole("button", { name: "下一步" }).click();
    await dialog.getByRole("button", { name: "创建并填写凭据" }).click();
    await dialog.getByLabel("API Key").fill("good-key");
    await dialog.getByRole("button", { name: "保存并校验" }).click();
    await expect(dialog.getByText("校验通过")).toBeVisible();
    await dialog.getByRole("button", { name: "查看机器" }).click();
    await expect(page).toHaveURL(/targets\/tgt_osb/);

    await page.getByRole("combobox", { name: "修改入口后的已有实例" }).click();
    await page.getByRole("option", { name: "下一次启动或唤醒时自动重建" }).click();
    await expect(page.getByText(/先做重建前快照/)).toBeVisible();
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

    // 只有超级管理员可以修改入口：入口只读并说明原因。
    const target = state.targets.find((x) => x.id === "tgt_osb")!;
    target.sandbox!.platform_entry_editable = false;
    target.sandbox!.relay_selectable = false;
    await page.reload();
    await expect(
      page.getByText("只有超级管理员可以修改沙箱目标的平台入口（平台的中继设置）。"),
    ).toBeVisible();
    await expect(page.getByRole("button", { name: "公网中继" })).toBeDisabled();
  });
});
