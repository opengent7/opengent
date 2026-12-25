import { expect, test } from "@playwright/test";

import { mockApi } from "./mockApi";

test.describe("sandbox target switches", () => {
  test("super admin stops offering a sandbox driver", async ({ page }) => {
    const state = await mockApi(page, { persona: "superAdmin" });
    await page.goto("./platform/settings?tab=sandbox");
    const card = page.locator("[data-slot=card]").filter({ hasText: "沙箱平台驱动" });
    await expect(card.getByRole("switch", { name: "CubeSandbox" })).toBeChecked();
    await expect(card.getByRole("switch", { name: "Perplexity SPACE" })).toBeChecked();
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

  test("reloads a conflicting driver revision before submitting an extension-only delta", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "superAdmin" });
    state.sandboxDriverSettings = {
      ...state.sandboxDriverSettings,
      revision: 4,
      extension_drivers: [
        { key: "cloud-lab", registered: true, hidden: false },
        { key: "retired-lab", registered: false, hidden: true },
      ],
    };
    await page.goto("./platform/settings?tab=sandbox");
    const card = page.locator("[data-slot=card]").filter({ hasText: "沙箱平台驱动" });
    const driver = card.getByRole("switch", { name: "cloud-lab" });
    await expect(card.getByRole("switch", { name: "retired-lab" })).toBeDisabled();
    await driver.click();
    state.sandboxDriverSettings = {
      ...state.sandboxDriverSettings,
      revision: 5,
      hidden_drivers: ["daytona"],
    };
    const save = card.getByRole("button", { name: "保存" });
    await save.click();
    await expect(save).toBeDisabled();
    const reload = card.getByRole("button", { name: /重新加载|刷新/ });
    await expect(reload).toBeVisible();
    await card.screenshot({ path: test.info().outputPath("driver-revision.png") });
    await reload.click();
    await expect(driver).toBeChecked();
    await driver.click();
    await save.click();
    await expect.poll(() => state.sandboxDriverSettings.revision).toBe(6);
    expect(
      state.writes
        .filter((w) => w.key === "PUT /platform/sandbox-driver-settings")
        .map((w) => w.body),
    ).toEqual([
      { hidden_drivers: [], if_revision: 4, extension_changes: { "cloud-lab": true } },
      { hidden_drivers: ["daytona"], if_revision: 5, extension_changes: { "cloud-lab": true } },
    ]);
  });

  test("creates an extension target, recovers from a stale revision and keeps hidden targets editable until unregistered", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    state.extensionDrivers = [
      {
        driver: "cloud-lab",
        display_name: "Cloud Lab",
        hosting: ["self-hosted"],
        egress_modes: ["tunnel"],
        capabilities: {
          persistence: "snapshot",
          hibernate: "stop",
          egress: "tunnel",
          hosting: "self-hosted",
          user_isolation: true,
          custom_image: true,
          max_run_seconds: 0,
        },
        limits: { max_cpu_millis: 0, max_memory_bytes: 0, max_disk_bytes: 0 },
        configuration_schema: {
          uses_traffic_url: false,
          allows_cluster_egress: false,
          private_http_allowed: false,
          saas_requires_https: true,
          supports_templates: false,
          supports_session_cap: false,
          supports_snapshot_settings: false,
          supports_resource_shape: false,
          requires_public_entry: false,
          option_specs: [
            {
              key: "zone",
              label: "Zone",
              storage: "extra_options",
              required: true,
              addressing: true,
              max_length: 12,
              format: "identifier",
            },
            {
              key: "pool",
              label: "Pool",
              storage: "extra_options",
              required: false,
              addressing: false,
              max_length: 20,
              format: "text",
            },
          ],
        },
      },
    ];
    await page.goto("./");
    await page.getByRole("link", { name: "机器", exact: true }).click();
    await page.getByRole("button", { name: "接入机器" }).first().click();
    const dialog = page.getByRole("dialog");
    await dialog.getByRole("button", { name: /沙箱平台/ }).click();
    await dialog.getByRole("button", { name: "Cloud Lab" }).click();
    await dialog.getByLabel("平台 API 地址").fill("https://cloud.example.com");
    await dialog.getByLabel("名称").fill("lab");
    await dialog.getByLabel("API Key").fill("good-key");
    const create = dialog.getByRole("button", { name: "测试并保存" });
    await expect(create).toBeDisabled();
    await dialog.getByLabel("Zone").fill("eu-1");
    await expect(dialog.getByLabel("API Key")).toHaveValue("");
    await dialog.getByLabel("Pool").fill("team");
    await dialog.getByLabel("API Key").fill("good-key");
    await create.click();
    await expect(page).toHaveURL(/targets\/tgt_lab/);
    await expect(page.getByText("eu-1", { exact: true })).toBeVisible();
    const target = state.targets.find((t) => t.id === "tgt_lab")!;
    expect(target.sandbox).toBeUndefined();
    expect(target.extension_sandbox?.extra_options).toEqual({ zone: "eu-1", pool: "team" });
    const edit = page.getByRole("button", { name: "编辑配置" });
    await edit.click();
    target.extension_sandbox = {
      ...target.extension_sandbox!,
      configuration_revision: 2,
      driver_offered: false,
      running_instances: 1,
    };
    state.extensionDrivers = [];
    const save = page.getByRole("button", { name: "保存", exact: true });
    await page.getByLabel("Pool").fill("");
    await save.click();
    await expect(page.getByText(/驱动配置已在其他位置变更/)).toBeVisible();
    await expect(save).toBeDisabled();
    await page.getByRole("button", { name: "重新加载当前配置" }).click();
    await edit.click();
    await expect(page.getByLabel("Zone")).toBeDisabled();
    await page.getByLabel("Pool").fill("");
    await page.screenshot({
      animations: "disabled",
      path: test.info().outputPath("tenant-extension.png"),
    });
    await save.click();
    await expect.poll(() => target.extension_sandbox?.configuration_revision).toBe(3);
    expect(target.extension_sandbox?.extra_options).toEqual({ zone: "eu-1" });
    expect(
      state.writes.filter((w) => w.key === "PATCH /targets/tgt_lab").at(-1)?.body,
    ).toMatchObject({
      expected_driver: "cloud-lab",
      if_configuration_revision: 2,
      sandbox: { extra_options: { pool: "" } },
    });
    target.extension_sandbox = { ...target.extension_sandbox!, configuration_schema: undefined };
    await page.reload();
    await expect(page.getByText("当前部署不支持该驱动能力。")).toBeVisible();
    await expect(edit).toHaveCount(0);
  });

  test("tenant admin changes the settings of a sandbox target", async ({ page }) => {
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
    await expect(page.getByText("目标设置", { exact: true })).toBeVisible();
    await expect(page.getByRole("switch", { name: "严格账号校验" })).toHaveCount(0);
    await expect(page.getByRole("switch", { name: "运行自定义镜像" })).toBeChecked();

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
    const strictSwitch = page.getByRole("switch", { name: "严格账号校验" });
    await strictSwitch.click();
    await strictSwitch
      .locator("xpath=ancestor::*[@data-slot='field']")
      .getByRole("button", { name: "查看说明" })
      .click();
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
