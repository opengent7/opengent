import { expect, test } from "@playwright/test";

import { mockApi } from "./mockApi";
import { mockVisibilitySwitches } from "./mockVisibilitySwitches";

test.describe("visibility, log and provider test switches", () => {
  test("tenant admin hides tenant egress rules and machines from members", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/settings?tab=security");
    await page.getByTestId("security-advanced-section").getByRole("button").first().click();
    const egress = page.getByRole("switch", { name: "对成员隐藏租户级出站规则" });
    const machines = page.getByRole("switch", { name: "只对项目成员显示机器" });
    await expect(egress).not.toBeChecked();
    await expect(machines).not.toBeChecked();
    await egress.click();
    await machines.click();
    await page.getByRole("button", { name: "保存", exact: true }).click();
    await expect
      .poll(() => state.writes.find((w) => w.key === "PUT /tenants/acme/security-policy")?.body)
      .toMatchObject({ hide_tenant_egress_rules: true, targets_require_project_membership: true });
  });

  test("super admin toggles log redaction off and back on", async ({ page }) => {
    await mockApi(page, { persona: "superAdmin" });
    const state = await mockVisibilitySwitches(page);
    await page.goto("./platform/settings?tab=security");
    const card = page.getByTestId("platform-security-options-card");
    await expect(card.getByText("实例日志", { exact: true })).toBeVisible();
    const toggle = card.getByRole("switch", { name: "替换日志中的 Key 与令牌" });
    await expect(toggle).toBeChecked();
    await toggle.click();
    await card.getByRole("button", { name: "保存" }).click();
    await expect
      .poll(() =>
        state.writes
          .filter((w) => w.key === "PUT /platform/instance-log-settings")
          .map((w) => w.body),
      )
      .toEqual([{ redact_secrets: false }]);
    await expect(toggle).not.toBeChecked();

    await toggle.click();
    await card.getByRole("button", { name: "保存" }).click();
    await expect
      .poll(() =>
        state.writes
          .filter((w) => w.key === "PUT /platform/instance-log-settings")
          .map((w) => w.body),
      )
      .toEqual([{ redact_secrets: false }, { redact_secrets: true }]);
    await expect(toggle).toBeChecked();
  });

  test("tenant admin remembers provider test results and sees the status column", async ({
    page,
  }) => {
    const api = await mockApi(page, { persona: "tenantAdmin" });
    api.providers.push({
      id: "mpr_anthropic",
      type: "anthropic",
      name: "Claude",
      base_url: "",
      models: [{ slug: "m1" }],
      secret_id: "sec_key",
      api_key_last4: "abcd",
      allowed_project_ids: [],
      credential_mode: "substitute",
      created_at: "2026-10-25T08:00:00Z",
      updated_at: "2026-10-25T08:00:00Z",
    });
    const state = await mockVisibilitySwitches(page, api.providers);
    await page.goto("./t/acme/config/model-providers");
    await expect(page.getByRole("cell", { name: "Claude" }).first()).toBeVisible();
    await expect(page.getByRole("columnheader", { name: "状态" })).toHaveCount(0);
    const card = page.locator("[data-slot=card]").filter({ hasText: "连通性状态" });
    await card.getByRole("switch", { name: "记住测试结果并定期自动测试" }).click();
    await card.getByRole("button", { name: "保存" }).click();
    await expect
      .poll(() => state.writes.find((w) => w.key === "PUT /model-provider-settings")?.body)
      .toEqual({ auto_test: true });
    await expect(page.getByRole("columnheader", { name: "状态" })).toBeVisible();
    await expect(page.getByText("失败", { exact: true })).toBeVisible();
  });
});
