import { expect, test } from "@playwright/test";

import { mockApi } from "./mockApi";

test.describe("platform runtimes, T3 policy baseline & rollout rollback", () => {
  test("manages platform T3 policy baseline on /platform/settings?tab=security", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "superAdmin" });
    await page.goto("./");
    await page.getByRole("link", { name: "设置", exact: true }).click();
    await page.getByRole("tab", { name: "安全与策略" }).click();

    const card = page.getByTestId("platform-t3-policy-card");
    await expect(card).toBeVisible();
    await expect(card.getByText("客户端展示信息", { exact: true })).toBeVisible();
    await card.getByLabel("组织展示名").fill("OpenGent Enterprise");
    await card.getByLabel("支持链接").fill("https://support.opengent.example");
    await card.getByRole("combobox", { name: "最高运行权限上限" }).click();
    await page.getByRole("option", { name: /自动执行/ }).click();
    await expect(page.getByRole("listbox")).toHaveCount(0);

    const localBrowser = card.getByRole("checkbox", { name: /本地浏览器/ });
    await expect(localBrowser).toBeChecked();
    await expect(localBrowser).toBeDisabled();
    await expect(card.getByText("必选", { exact: true })).toBeVisible();
    await card.getByRole("switch", { name: "允许关联环境（linkedEnvironments）" }).click();

    await card.getByRole("button", { name: "受管 T3 设置" }).click();
    await card.getByRole("button", { name: "添加配置键" }).click();
    const defaultModeSelect = card.getByRole("combobox", { name: "默认运行权限" });
    await expect(defaultModeSelect).toContainText("自动执行");
    await defaultModeSelect.click();
    await expect(page.getByRole("option", { name: "完全访问" })).toHaveCount(0);
    await page.getByRole("option", { name: "自动执行" }).click();
    await card.getByRole("switch", { name: "仅默认值" }).click();

    await card.getByRole("button", { name: "保存" }).click();
    await expect
      .poll(() => state.writes.find((w) => w.key === "PUT /platform/t3-policy")?.body)
      .toEqual({
        organization: "OpenGent Enterprise",
        support_url: "https://support.opengent.example",
        max_runtime_mode_ceiling: "auto",
        allowed_clients: ["desktop", "local-browser", "remote"],
        allow_webhook_tasks: false,
        allow_preview_tunnel: true,
        allow_worktree_layout_commands: true,
        allow_linked_environments: true,
        managed_settings: {
          defaultRuntimeMode: { value: "auto", locked: true },
        },
      });
  });

  test("triggers one-click rollout rollback and renders categorized rollback summary", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "superAdmin" });
    state.rollouts.push({
      id: "rrl_e2e_1",
      runtime_version_id: "rtv_1",
      strategy: "canary",
      canary_percent: 25,
      failure_threshold_percent: 20,
      status: "active",
      pause_reason: "",
      created_by: "usr_super",
      created_at: "2026-10-20T08:00:00Z",
      updated_at: "2026-10-20T08:00:00Z",
      progress: {
        pending: 2,
        waiting_image: 0,
        upgrading: 1,
        applied: 4,
        failed: 0,
        remaining_eligible: 3,
      },
    });

    await page.goto("./platform/runtimes?tab=rollouts");
    await page.getByRole("button", { name: "回滚发布计划" }).click();
    const dialog = page.getByRole("dialog");
    await expect(dialog.getByText("回滚 0.3.0 发布计划")).toBeVisible();
    await dialog.getByLabel("回滚原因（可选）").fill("regression in t3 server");
    await dialog.getByRole("button", { name: "回滚发布计划" }).click();

    await expect
      .poll(
        () => state.writes.find((w) => w.key === "POST /runtime-rollouts/rrl_e2e_1:rollback")?.body,
      )
      .toEqual({ reason: "regression in t3 server" });

    await expect(page.getByText("回滚中").first()).toBeVisible();
    await expect(page.getByText("跳过（无法回到原版本）：1")).toBeVisible();
    await expect(page.getByText("跳过（尚未应用）：2")).toBeVisible();
    await expect(page.getByText("等待进行中的操作：1")).toBeVisible();
  });

  test("shows runtime metadata, desktop policy mismatch warning, and structured manifest hints", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "superAdmin" });
    state.runtimes[0]!.min_client_version = "1.5.0";
    state.desktopPolicies[0]!.minimum_version = "1.0.0";
    state.desktopPolicies[0]!.recommended_version = "1.2.0";

    await page.goto("./platform/runtimes");
    await expect(page.getByText("受控访问 v2").first()).toBeVisible();
    await expect(page.getByText("3 项 V2 迁移")).toBeVisible();
    await expect(page.getByText("默认配置摘要 sha256:11223")).toBeVisible();
    await expect(page.getByTestId("runtime-desktop-policy-warning")).toBeVisible();

    await page.getByRole("button", { name: "添加版本" }).click();
    const dialog = page.getByRole("dialog");
    await dialog.getByRole("button", { name: "离线清单与可选覆盖" }).click();
    await dialog
      .getByLabel("离线 runtime.json 清单（可选）")
      .fill('{"schema":2,"version":"latest"}');
    await expect(dialog.getByTestId("manifest-validation-hints")).toBeVisible();
    await expect(dialog.getByText("字段 schema 必须为整数 1。")).toBeVisible();
    await expect(
      dialog.getByText("字段 version 必须是合法版本号（不能为 latest）。"),
    ).toBeVisible();
  });

  test("repairs multiple tenant conflicts by keyboard and previews the draft before saving", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    Object.assign(state.tenantT3Policy, {
      allowed_clients: ["remote"],
      max_runtime_mode: "full-access",
      platform_max_runtime_mode_ceiling: "auto",
      effective_max_runtime_mode: "auto",
      allow_webhook_tasks: "enabled",
      runnable: false,
      managed_settings: {
        pullRequestMergeMethod: { value: "squash", locked: true },
        defaultRuntimeMode: { value: "auto", locked: false },
      },
      platform_managed_settings: { pullRequestMergeMethod: { value: "merge", locked: true } },
      conflicts: [
        { field: "allowed_clients", reason: "local_browser_required" },
        { field: "allow_webhook_tasks", reason: "platform_disabled" },
        { field: "managed_settings", key: "pullRequestMergeMethod", reason: "platform_locked" },
        { field: "max_runtime_mode", reason: "platform_ceiling" },
      ],
    });
    await page.goto("./");
    await page.getByRole("link", { name: "Agent 与接入策略" }).click();
    await page.getByRole("tab", { name: "T3 受管策略" }).click();
    const section = page.getByTestId("tenant-t3-policy-section");
    const preview = section.getByTestId("t3-policy-preview-button");
    await expect(preview).toBeDisabled();
    await section.getByRole("button", { name: "将冲突项恢复为继承" }).press("Enter");
    await expect(preview).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(page.getByTestId("t3-policy-preview-json")).toContainText(
      '"maxRuntimeMode": "auto"',
    );
    const draft = {
      allowed_clients: [],
      max_runtime_mode: "inherit",
      allow_webhook_tasks: "inherit",
      managed_settings: { defaultRuntimeMode: { value: "auto", locked: false } },
    };
    expect(state.writes.filter((w) => w.key === "PATCH /t3-policy")).toHaveLength(0);
    expect(state.writes.find((w) => w.key === "POST /t3-policy:preview")?.body).toMatchObject({
      draft_policy: draft,
    });
    await page.keyboard.press("Escape");
    await section.getByRole("button", { name: "保存", exact: true }).click();
    await expect(section.getByTestId("t3-policy-conflicts")).toHaveCount(0);
    expect(state.writes.filter((w) => w.key === "PATCH /t3-policy").map((w) => w.body)).toEqual([
      expect.objectContaining(draft),
    ]);
  });

  test("blocks unauthorized admin policy routes for members on narrow English screens", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "member" });
    await page.setViewportSize({ width: 390, height: 844 });
    await page.addInitScript(() => localStorage.setItem("opengent:locale", "en-US"));
    await page.goto("./");
    await expect(page.getByText("No admin access")).toBeVisible();
    await page.goto("./t/acme/agents?tab=t3-policy");
    await expect(page).toHaveURL(/no-access/);
    await expect(page.getByTestId("tenant-t3-policy-section")).toHaveCount(0);
    expect(state.writes.some((w) => w.key.includes("/t3-policy"))).toBe(false);
    await page.getByRole("button", { name: "Sign out" }).click();
    await expect(page).toHaveURL(/login/);
  });

  test("adapts T3 policy, platform policy, and account password cards to full container width", async ({
    page,
  }) => {
    await page.setViewportSize({ width: 1440, height: 900 });
    await mockApi(page, { persona: "superAdmin" });

    await page.goto("./t/acme/agents?tab=t3-policy");
    const section = page.getByTestId("tenant-t3-policy-section");
    const card = section.locator("[data-slot=card]").first();
    const title = card.locator("[data-slot=card-title]").first();
    const preview = section.getByTestId("t3-policy-preview-button");
    const fieldGroup = card.locator("[data-slot=card-content] > [data-slot=field-group]").first();
    await expect(preview).toBeVisible();

    const [cardBox, titleBox, previewBox, groupBox] = await Promise.all([
      card.boundingBox(),
      title.boundingBox(),
      preview.boundingBox(),
      fieldGroup.boundingBox(),
    ]);
    expect(cardBox && titleBox && previewBox && groupBox).toBeTruthy();
    expect(cardBox!.width).toBeGreaterThan(950);
    expect(groupBox!.width).toBeGreaterThan(cardBox!.width - 64);
    expect(previewBox!.x).toBeGreaterThan(titleBox!.x + titleBox!.width);
    expect(Math.abs(previewBox!.y - titleBox!.y)).toBeLessThan(24);
    expect(previewBox!.width).toBeLessThan(cardBox!.width * 0.35);

    await page.goto("./platform/settings?tab=security");
    const platformCard = page.getByTestId("platform-t3-policy-card");
    const platformGroup = platformCard
      .locator("[data-slot=card-content] > [data-slot=field-group]")
      .first();
    await expect(platformGroup).toBeVisible();
    const [pCardBox, pGroupBox] = await Promise.all([
      platformCard.boundingBox(),
      platformGroup.boundingBox(),
    ]);
    expect(pCardBox && pGroupBox).toBeTruthy();
    expect(pGroupBox!.width).toBeGreaterThan(pCardBox!.width - 64);

    await page.goto("./account/password");
    const passwordCard = page.locator("[data-slot=card]").first();
    await expect(passwordCard).toBeVisible();
    const pwCardBox = await passwordCard.boundingBox();
    expect(pwCardBox).toBeTruthy();
    expect(pwCardBox!.width).toBeGreaterThan(950);
  });
});
