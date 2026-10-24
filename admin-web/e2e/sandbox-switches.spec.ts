import { expect, test } from "@playwright/test";

import { mockApi } from "./mockApi";
import { mockSandboxSwitches } from "./mockSandboxSwitches";

// 沙箱实例的管理开关（D-084，确认事项 106、117、137、145）。
test.describe("sandbox instance switches", () => {
  test("super admin configures forced-restart notifications", async ({ page }) => {
    await mockApi(page, { persona: "superAdmin" });
    const state = await mockSandboxSwitches(page);
    await page.goto("./platform/settings");
    const card = page.locator("[data-slot=card]").filter({ hasText: "沙箱实例" });
    await expect(
      card.getByRole("switch", { name: "强制重启时同时通知租户管理员" }),
    ).not.toBeChecked();
    await card.getByRole("switch", { name: "强制重启时同时通知租户管理员" }).click();
    await card.getByRole("textbox", { name: "强制重启前提前提醒（分钟）" }).fill("15");
    await card.getByRole("button", { name: "保存" }).click();
    await expect
      .poll(
        () => state.writes.find((w) => w.key === "PATCH /platform/sandbox-instance-settings")?.body,
      )
      .toEqual({
        session_restart_notify_tenant_admins: true,
        session_restart_warning_minutes: 15,
        egress_reapply_on_startup: false,
      });
  });

  test("tenant admin chooses how upgrades apply on sandbox machines", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/settings?tab=security");
    const select = page.getByRole("combobox", { name: "沙箱目标上的升级生效方式" });
    await expect(select).toContainText("重建后生效（默认）");
    await select.click();
    await page.getByRole("option", { name: "下次启动时自动重建" }).click();
    await page.getByRole("button", { name: "保存", exact: true }).click();
    await expect
      .poll(() => state.writes.find((w) => w.key === "PUT /tenants/acme/security-policy")?.body)
      .toMatchObject({ sandbox_upgrade_apply: "auto_rebuild" });
  });

  test("instance details show the stored egress warning and a pending sandbox upgrade", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "projectAdmin" });
    state.instances.push({
      ...state.instances[0]!,
      id: "ins_sandbox",
      name: "sandbox",
      egress_warning: {
        code: "egress_policy_fallback",
        reason: "tighten_timeout",
        target_id: "tgt_main",
        occurred_at: "2026-10-24T08:00:00Z",
      },
      sandbox: { wake: "warm", upgrade_pending: { apply: "on_rebuild" } },
    } as (typeof state.instances)[number]);
    await page.goto("./t/acme/instances/ins_sandbox");
    await expect(page.getByText("出站已收紧为只允许访问平台")).toBeVisible();
    await expect(page.getByText(/60 秒内未生效/)).toBeVisible();
    await expect(page.getByText("升级待重建后生效")).toBeVisible();
    await expect(page.getByText(/重建实例后才实际运行/)).toBeVisible();
  });

  test("tenant admin re-applies egress rules to existing sandboxes", async ({ page }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    const sw = await mockSandboxSwitches(page);
    sw.reapply.items = [
      { instance_id: "ins_a", name: "dev", state: "running", status: "applied" },
      { instance_id: "ins_b", name: "old", state: "hibernated", status: "not_running" },
    ];
    await page.goto("./t/acme/targets");
    await page.getByRole("button", { name: "接入机器" }).first().click();
    const dialog = page.getByRole("dialog");
    await dialog.getByRole("button", { name: /沙箱平台/ }).click();
    await dialog.getByRole("button", { name: "E2B 兼容", exact: true }).click();
    await dialog.getByLabel("平台 API 地址").fill("http://192.168.31.234:3000");
    await dialog.getByLabel("并发限额").fill("2");
    await dialog.getByRole("button", { name: "下一步" }).click();
    await dialog.getByLabel("名称").fill("native");
    await dialog.getByRole("button", { name: "下一步" }).click();
    await dialog.getByRole("button", { name: "创建并填写凭据" }).click();
    await dialog.getByLabel("API Key").fill("good-key");
    await dialog.getByRole("button", { name: "保存并校验" }).click();
    await expect(dialog.getByText("校验通过")).toBeVisible();
    await dialog.getByRole("button", { name: "查看机器" }).click();
    await expect(page).toHaveURL(/targets\/tgt_native/);
    await page.getByRole("button", { name: "重新下发", exact: true }).click();
    await expect(page.getByRole("row", { name: /dev/ }).getByText("已下发")).toBeVisible();
    await expect(page.getByRole("row", { name: /old/ }).getByText("未运行，未更改")).toBeVisible();
    expect(sw.writes.find((w) => w.key === "POST /targets/tgt_native:reapply-egress")?.tenant).toBe(
      "acme",
    );
  });
});
