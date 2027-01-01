import { expect, test } from "@playwright/test";

import { mockApi } from "./mockApi";
import { mockModelGateway } from "./mockModelGateway";

test.describe("model gateway switches", () => {
  test("super admin changes the model gateway platform settings", async ({ page }) => {
    const state = await mockApi(page, { persona: "superAdmin" });
    await page.goto("./platform/settings?tab=gateway");
    const card = page.getByTestId("model-gateway-settings");
    await expect(card.getByText("模型网关", { exact: true })).toBeVisible();
    const save = card.getByRole("button", { name: "保存" });
    await expect(save).toBeDisabled();
    await card.getByRole("switch", { name: "新租户默认允许模型 API Key" }).click();
    await card
      .getByTestId("mgw-base-defaults-advanced")
      .getByRole("button", { name: "高级模型网关默认选项" })
      .click();
    await card.getByRole("switch", { name: "审计每个模型 API Key 推理请求" }).click();
    await card.getByRole("combobox", { name: "推理强度取舍方向" }).click();
    await page.getByRole("option", { name: "取较低的（更省 Token、更快）" }).click();
    await save.click();
    await expect
      .poll(() => state.modelGatewaySettings)
      .toEqual({
        new_tenant_allow_model_virtual_keys: true,
        personal_tokens_manage_model_keys: false,
        audit_virtual_key_requests: true,
        effort_rounding: "down",
      });
  });

  test("super admin sets a plugin's tenant default and sees a digest mismatch", async ({
    page,
  }) => {
    await mockApi(page, { persona: "superAdmin" });
    const gw = await mockModelGateway(page, { persona: "superAdmin" });
    gw.plugins.opengent.integrity = "digest_mismatch";
    await page.goto("./platform/model-gateway-plugins");
    await expect(
      page.getByTestId("plugin-opengent").getByTestId("plugin-digest-mismatch"),
    ).toBeVisible();
    await expect(
      page.getByTestId("plugin-cliproxyapi").getByTestId("plugin-digest-mismatch"),
    ).toHaveCount(0);
    const cpa = page.getByTestId("plugin-cliproxyapi");
    const toggle = cpa.getByRole("switch", { name: "租户默认" });
    await expect(toggle).not.toBeChecked();
    await toggle.click();
    const confirm = page.getByRole("alertdialog");
    await expect(confirm).toContainText("2 个租户");
    await confirm.getByRole("button", { name: "默认启用" }).click();
    await expect.poll(() => gw.plugins.cliproxyapi.tenant_default_status).toBe("enabled");
    await expect(toggle).toBeChecked();
    expect(gw.plugins.cliproxyapi.status).toBe("enabled");
  });

  test("tenants see a plugin disabled by a digest mismatch and can't enable it", async ({
    page,
  }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    const gw = await mockModelGateway(page, { persona: "tenantAdmin" });
    gw.plugins["new-api"].integrity = "digest_mismatch";
    await page.goto("./t/acme/config/model-gateway-plugins");
    const card = page.getByTestId("plugin-new-api");
    await expect(card.getByText(/未通过完整性检查，已对所有租户停用/)).toBeVisible();
    await expect(card.getByRole("button", { name: "启用" })).toBeDisabled();
  });

  test("tenant admin sets who may issue model API keys and the per-member limit", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    state.securityPolicy.allow_model_virtual_keys = true;
    await page.goto("./t/acme/config/model-gateway?drawer=settings");
    const drawer = page.getByRole("dialog");
    const issuers = drawer.getByRole("combobox", { name: "谁能签发" });
    await expect(issuers).toContainText("项目的任何成员（默认）");
    await issuers.click();
    await page.getByRole("option", { name: "只限项目管理员" }).click();
    const limit = drawer.getByLabel("每人有效 Key 数上限");
    await limit.fill("1001");
    await expect(drawer.getByText("请输入 1 到 1000 之间的整数。")).toBeVisible();
    await expect(drawer.getByRole("button", { name: "保存", exact: true })).toBeDisabled();
    await limit.fill("5");
    await drawer.getByRole("button", { name: "保存", exact: true }).click();
    await expect
      .poll(() => state.securityPolicy)
      .toMatchObject({
        model_virtual_key_issuers: "project_admins",
        model_virtual_key_member_limit: 5,
      });
  });

  test("project admin overrides who may issue model API keys in a project", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    state.securityPolicy.allow_model_virtual_keys = true;
    const writes: unknown[] = [];
    page.on("request", (req) => {
      if (req.method() === "PATCH" && req.url().endsWith("/api/v1/projects/prj_web")) {
        writes.push(req.postDataJSON());
      }
    });
    await page.goto("./t/acme/projects/prj_web?tab=overview");
    const section = page.getByTestId("project-model-keys");
    const select = section.getByRole("combobox", { name: "谁能签发" });
    await expect(select).toContainText("跟随租户策略");
    await select.click();
    await page.getByRole("option", { name: "只限项目管理员" }).click();
    await page.getByRole("button", { name: "保存" }).click();
    await expect.poll(() => writes).toContainEqual({ model_key_issuers: "project_admins" });
  });

  test("usage report groups by custom image", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/usage?from=2026-09-20&to=2026-10-19&tz=Asia%2FShanghai");
    await page.getByRole("combobox", { name: "分组方式" }).click();
    await page.getByRole("option", { name: "自定义镜像", exact: true }).click();
    await expect(page).toHaveURL(/group_by=custom_image/);
    const row = page.getByRole("row", { name: /Web toolchain cim_web/ });
    await expect(row.getByRole("cell")).toHaveText(["Web toolchaincim_web", "30", "4"]);
    await expect(page.getByText(/按自定义镜像分组时只统计构建与存储分钟/)).toBeVisible();
    await expect.poll(() => state.usageRequests.at(-1)?.params.group_by).toBe("custom_image");
  });

  test("tenant admin approves a version-pinned community subscription plugin when delegated", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    Object.assign(state.securityPolicy, {
      platform_model_gateway_d129: {
        allow_body_capture: false,
        allow_pii_audit_records: false,
        allow_upstream_error_echo: false,
        allow_policy_system_prompt: false,
        allow_policy_regex: false,
        allow_provider_plugins: true,
        allow_tenant_subscription_plugin_approval: true,
        body_capture_max_bytes: 16384,
        body_capture_retention_days: 7,
      },
    });
    await page.goto("./t/acme/config/model-gateway?drawer=settings");
    const drawer = page.getByRole("dialog");
    await expect(drawer.getByTestId("subscription-plugin-approvals")).toHaveCount(0);
    await drawer
      .getByRole("switch", { name: "允许通过 Magpie / OpenCode v1 插件接入供应商" })
      .click();
    const box = drawer.getByTestId("subscription-plugin-approvals");
    const validIntegrity = `sha512-${"A".repeat(86)}==`;
    await box.getByLabel("固定版本插件包（spec@version）").fill("opencode-anthropic-auth@*");
    await box.getByLabel("SRI 完整性摘要").fill(validIntegrity);
    await box.getByRole("button", { name: "添加批准" }).click();
    await expect(box.getByText(/请填写含 @version 的确切版本/)).toBeVisible();

    await box.getByLabel("固定版本插件包（spec@version）").fill("opencode-anthropic-auth@1.2.3");
    await box.getByRole("checkbox", { name: /我确认由本租户承担/ }).click();
    await box.getByRole("button", { name: "添加批准" }).click();
    await expect(box.getByText("opencode-anthropic-auth@1.2.3")).toBeVisible();

    await drawer.getByRole("button", { name: "保存", exact: true }).click();
    await expect
      .poll(() => state.securityPolicy.subscription_plugin_approvals)
      .toEqual([
        {
          spec: "opencode-anthropic-auth@1.2.3",
          integrity: validIntegrity,
          tos_ack: true,
        },
      ]);
  });
});
