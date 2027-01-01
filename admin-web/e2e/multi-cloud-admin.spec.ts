import { expect, test } from "@playwright/test";

import { mockApi } from "./mockApi";

test.describe("multi-cloud admin workflows", () => {
  test("platform super admin manages rollout transitions, driver quarantine, and emergency reconciliation", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "superAdmin" });
    state.multiCloudRollout.blockers.unreconciled_transitions = 1;

    await page.goto("./platform/settings?tab=sandbox");
    const card = page.getByTestId("multi-cloud-rollout-card");
    await expect(card).toBeVisible();
    await expect(card.getByText("已关闭", { exact: true })).toBeVisible();
    await expect(card.getByText("未核销过渡记录")).toBeVisible();

    await card.getByRole("button", { name: "进入升级准备" }).click();
    let dialog = page.getByRole("dialog");
    await expect(dialog.getByRole("button", { name: "进入升级准备" })).toBeDisabled();
    await dialog.getByLabel("变更原因").fill("Start Phase 1A multi-cloud rollout");
    await dialog.getByRole("button", { name: "进入升级准备" }).click();
    await expect
      .poll(() => state.writes.find((w) => w.key === "PUT /platform/multi-cloud-rollout")?.body)
      .toEqual({ rollout: "upgrading", reason: "Start Phase 1A multi-cloud rollout" });

    await expect(card.getByRole("button", { name: "正式启用多云" })).toBeDisabled();

    await expect(card.getByRole("button", { name: "核销过渡记录" })).toHaveCount(0);
    await card
      .getByTestId("multi-cloud-maintenance-section")
      .getByRole("button", { name: "应急核销与授权维护" })
      .click();
    await card.getByRole("button", { name: "核销过渡记录" }).click();
    dialog = page.getByRole("dialog");
    await dialog.getByRole("combobox", { name: "所属租户" }).click();
    await page.getByRole("option", { name: "Acme" }).click();
    await dialog.getByLabel("过渡记录 ID").fill("trp_01blocked");
    await dialog.getByLabel("预期调度修订号").fill("2");
    await dialog.getByLabel("核验说明").fill("Verified absent in cloud console");
    await dialog.getByRole("button", { name: "确认核销" }).click();
    await expect
      .poll(
        () =>
          state.writes.find(
            (w) => w.key === "POST /platform/multi-cloud-rollout/resolve-transition",
          )?.body,
      )
      .toEqual({
        tenant_id: "tnt_acme",
        transition_id: "trp_01blocked",
        expected_dispatch_revision: 2,
        verification_conclusion: "all_resources_absent",
        verification_note: "Verified absent in cloud console",
      });

    await expect(card.getByRole("button", { name: "正式启用多云" })).toBeEnabled();

    const driverCard = page.getByTestId("sandbox-driver-settings-card");
    const daytonaRow = driverCard.getByTestId("sandbox-driver-row-daytona");
    await daytonaRow.getByRole("button", { name: "熔断" }).click();
    dialog = page.getByRole("dialog");
    await dialog.getByLabel("变更原因").fill("Quarantine incident INC-99");
    await dialog.getByRole("button", { name: "熔断" }).click();
    await expect
      .poll(
        () =>
          state.writes.filter((w) => w.key === "PUT /platform/multi-cloud-rollout").at(-1)?.body,
      )
      .toEqual({
        quarantined_drivers: ["daytona"],
        reason: "Quarantine incident INC-99",
      });
    await expect(daytonaRow.getByText("已熔断", { exact: true })).toBeVisible();

    await card.getByRole("button", { name: "撤销新建授权" }).click();
    dialog = page.getByRole("dialog");
    await dialog.getByRole("combobox", { name: "所属租户" }).click();
    await page.getByRole("option", { name: "Acme" }).click();
    await dialog.getByLabel("实例 ID").fill("ins_01recover");
    await dialog.getByLabel("预期数据世代").fill("3");
    await dialog.getByLabel("变更原因").fill("Clear before manual recovery");
    await dialog.getByRole("button", { name: "确认撤销" }).click();
    await expect
      .poll(
        () =>
          state.writes.find(
            (w) => w.key === "POST /platform/multi-cloud-rollout/clear-fresh-create-grant",
          )?.body,
      )
      .toEqual({
        tenant_id: "tnt_acme",
        instance_id: "ins_01recover",
        expected_generation: 3,
        reason: "Clear before manual recovery",
      });
  });

  test("tenant admin resolves reclaimable resources on a machine detail page", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    state.reclaimablePlacements["tgt_main"] = [
      {
        resource_kind: "placement",
        resource_id: "plm_01recover",
        instance_id: "ins_bob-dev",
        target_id: "tgt_main",
        original_project_id: "prj_web",
        reclaim_kind: "d079_manual_recovery_volumes",
        state: "retired_awaiting_recovery_release",
        data_generation: 4,
        provider_handle: "vol-9988",
        created_at: "2026-12-27T10:00:00Z",
      },
      {
        resource_kind: "transition",
        resource_id: "trp_01orphan",
        instance_id: "ins_alice-api",
        target_id: "tgt_main",
        original_project_id: "prj_web",
        reclaim_kind: "orphan_transition",
        state: "unknown",
        data_generation: 2,
        dispatch_revision: 5,
        created_at: "2026-12-27T11:00:00Z",
      },
    ];

    await page.goto("./t/acme/targets/tgt_main");
    const reclaimTab = page.getByRole("tab", { name: /可回收资源/ });
    await expect(reclaimTab).toContainText("2");
    await reclaimTab.click();
    await expect(page).toHaveURL(/tab=reclaimable/);

    const panel = page.getByTestId("reclaimable-placements-panel");
    await expect(panel.getByText("plm_01recover")).toBeVisible();
    await expect(panel.getByText("vol-9988")).toBeVisible();

    const row = panel.getByRole("row", { name: /plm_01recover/ });
    await row.getByRole("button", { name: "处置" }).click();

    const dialog = page.getByRole("dialog");
    await expect(dialog.getByRole("button", { name: "授权物理销毁" })).toBeDisabled();
    await dialog.getByLabel("核验说明").fill("Exported workspace backup before destroy");
    await dialog.getByLabel("输入 plm_01recover 以确认").fill("plm_01recover");
    await dialog.getByRole("button", { name: "授权物理销毁" }).click();

    await expect
      .poll(
        () =>
          state.writes.find(
            (w) => w.key === "DELETE /targets/tgt_main/reclaimable-placements/plm_01recover",
          )?.body,
      )
      .toEqual({
        resource_kind: "placement",
        reclaim_kind: "d079_manual_recovery_volumes",
        verification_conclusion: "d079_data_exported_or_disposal_authorized",
        verification_note: "Exported workspace backup before destroy",
      });
    await expect(panel.getByText("plm_01recover")).toHaveCount(0);
  });

  test("tenant admin migrates an instance across machines and enables sandbox fallback on create", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    state.targets.push({
      id: "tgt_sb2",
      name: "cloud-sb-2",
      type: "sandbox",
      status: "ready",
      visibility: "tenant",
      project_ids: [],
      labels: {},
      min_sandbox_level: "standard",
      nodes_ready: 0,
      nodes_total: 0,
      sandbox: {
        driver: "e2b",
        hosting: "saas",
        egress_mode: "tunnel",
        egress_modes: ["tunnel"],
        capabilities: {
          persistence: "disk",
          hibernate: "pause",
          egress: "tunnel",
          hosting: "saas",
          user_isolation: true,
          custom_image: true,
          max_run_seconds: 86400,
        },
      } as never,
      created_at: "2026-12-20T00:00:00Z",
    });
    state.classes.push({
      id: "icl_sb",
      key: "sandbox-2c4g",
      name: "Cloud Sandbox",
      cpu_millis: 2000,
      memory_bytes: 4 * 1024 ** 3,
      disk_bytes: 20 * 1024 ** 3,
      sandbox_level: "standard",
      allowed_target_types: ["sandbox"],
      allowed_project_ids: [],
      default: false,
    });
    state.snapshots["ins_bob-dev"] = [
      {
        id: "snp_point1",
        status: "available",
        trigger: "manual",
        size_bytes: 2048,
        created_at: "2026-12-26T08:00:00Z",
      } as never,
    ];

    await page.goto("./t/acme/instances/ins_bob-dev");
    await page.getByRole("button", { name: "更多操作" }).click();
    await page.getByRole("menuitem", { name: "迁移机器" }).click();

    const dialog = page.getByRole("dialog");
    await dialog.getByRole("combobox", { name: "目标机器" }).click();
    await page.getByRole("option", { name: /cloud-sb-2/ }).click();
    await dialog.getByRole("combobox", { name: "切换后状态" }).click();
    await page.getByRole("option", { name: /offline_park/ }).click();
    await dialog.getByRole("combobox", { name: "数据来源" }).click();
    await page.getByRole("option", { name: /snp_point1/ }).click();

    await expect(dialog.getByRole("button", { name: "开始迁移" })).toBeDisabled();
    await dialog.getByRole("switch", { name: "确认授权按该时间点快照迁移" }).click();
    await dialog.getByRole("button", { name: "开始迁移" }).click();

    await expect
      .poll(
        () =>
          state.writes.find((w) => w.key === "POST /instances/ins_bob-dev:migrate-target")?.body,
      )
      .toEqual({
        destination_target_id: "tgt_sb2",
        activation_mode: "offline_park",
        source_snapshot_id: "snp_point1",
        allow_point_in_time_snapshot: true,
      });

    state.targets.push({
      id: "tgt_sb3",
      name: "cloud-sb-3",
      type: "sandbox",
      status: "ready",
      visibility: "tenant",
      project_ids: [],
      labels: {},
      min_sandbox_level: "standard",
      nodes_ready: 0,
      nodes_total: 0,
      sandbox: {
        driver: "daytona",
        hosting: "saas",
        egress_mode: "tunnel",
        egress_modes: ["tunnel"],
        capabilities: {
          persistence: "disk",
          hibernate: "pause",
          egress: "tunnel",
          hosting: "saas",
          user_isolation: true,
          custom_image: true,
          max_run_seconds: 86400,
        },
      } as never,
      created_at: "2026-12-20T00:00:00Z",
    });

    await page.goto("./t/acme/instances?create=true");
    await expect(page.getByRole("combobox", { name: "项目" })).toContainText("Web");
    const advancedToggle = page.getByRole("button", { name: "高级选项" });
    const fallbackSwitch = page.getByRole("switch", { name: "开通失败时自动尝试其他可用沙箱机器" });
    await expect(page.getByRole("radio", { name: /Cloud Sandbox/ })).toBeVisible();
    await expect(advancedToggle).toHaveCount(0);
    await expect(fallbackSwitch).toHaveCount(0);
    await page.getByRole("radio", { name: /Cloud Sandbox/ }).click();
    await expect(advancedToggle).toBeVisible();
    await advancedToggle.click();
    await expect(fallbackSwitch).toBeVisible();
    await fallbackSwitch.click();
    await expect(page.getByText("已开启（最多 4 台）")).toBeVisible();
    await page.getByRole("textbox", { name: "名称" }).fill("multi-cloud-ws");
    await page.getByRole("button", { name: "创建实例" }).click();

    await expect
      .poll(() => state.writes.find((w) => w.key === "POST /instances")?.body)
      .toMatchObject({
        name: "multi-cloud-ws",
        instance_class: "sandbox-2c4g",
        allow_target_fallback: true,
      });
  });
});
