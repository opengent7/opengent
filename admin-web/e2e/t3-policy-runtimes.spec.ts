import { expect, test } from "@playwright/test";

import { mockApi } from "./mockApi";

test.describe("platform runtimes, T3 policy baseline & rollout rollback", () => {
  test("manages platform T3 policy baseline on /platform/runtimes?tab=policy", async ({ page }) => {
    const state = await mockApi(page, { persona: "superAdmin" });
    await page.goto("./");
    await page.getByRole("link", { name: "Runtime 版本" }).click();
    await page.getByRole("tab", { name: "注册与校验策略" }).click();

    const card = page.getByTestId("platform-t3-policy-card");
    await expect(card).toBeVisible();
    await card.getByLabel("组织展示名").fill("OpenGent Enterprise");
    await card.getByLabel("支持链接").fill("https://support.opengent.example");
    await card.getByRole("combobox", { name: "最高运行权限上限" }).click();
    await page.getByRole("option", { name: /自动执行/ }).click();
    await card.getByRole("checkbox", { name: "本地浏览器" }).click();
    await expect(card.getByRole("button", { name: "保存" })).toBeDisabled();
    await expect(page.getByRole("listbox")).toHaveCount(0);
    await card
      .getByTestId("platform-t3-policy-conflicts")
      .screenshot({ animations: "disabled", path: test.info().outputPath("platform-policy.png") });
    await card.getByRole("button", { name: "恢复所需客户端形态" }).press("Enter");
    await expect(card.getByRole("checkbox", { name: "本地浏览器" })).toBeChecked();
    await card.getByRole("switch", { name: "允许关联环境（linkedEnvironments）" }).click();

    await card.getByRole("button", { name: "添加配置键" }).click();
    await card.getByLabel("JSON 值").fill('"auto"');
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
    await expect(page.getByText("跳过（V2 迁移不兼容）：1")).toBeVisible();
    await expect(page.getByText("跳过（尚未应用）：2")).toBeVisible();
    await expect(page.getByText("等待在途操作：1")).toBeVisible();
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
    await section
      .getByTestId("t3-policy-conflicts")
      .screenshot({ animations: "disabled", path: test.info().outputPath("tenant-conflicts.png") });
    await section.getByRole("button", { name: "将冲突项恢复为继承" }).press("Enter");
    await expect(preview).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(page.getByTestId("t3-policy-preview-json")).toContainText(
      '"maxRuntimeMode": "auto"',
    );
    await page
      .getByTestId("t3-policy-preview-sheet")
      .screenshot({ animations: "disabled", path: test.info().outputPath("tenant-preview.png") });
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
    await page.screenshot({
      animations: "disabled",
      path: test.info().outputPath("member-access.png"),
    });
    await page.goto("./t/acme/agents?tab=t3-policy");
    await expect(page).toHaveURL(/no-access/);
    await expect(page.getByTestId("tenant-t3-policy-section")).toHaveCount(0);
    expect(state.writes.some((w) => w.key.includes("/t3-policy"))).toBe(false);
    await page.getByRole("button", { name: "Sign out" }).click();
    await expect(page).toHaveURL(/login/);
  });

  test("supports tenant T3 policy mock endpoints on tenant agents route", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/agents");

    const updated = await page.evaluate(async () => {
      const getRes = await fetch("/api/v1/t3-policy", {
        headers: { "X-OpenGent-Tenant": "acme" },
      });
      const initial = await getRes.json();
      const patchRes = await fetch("/api/v1/t3-policy", {
        method: "PATCH",
        headers: { "Content-Type": "application/json", "X-OpenGent-Tenant": "acme" },
        body: JSON.stringify({ organization: "Acme T3", max_runtime_mode: "auto" }),
      });
      const patched = await patchRes.json();
      const previewRes = await fetch("/api/v1/t3-policy:preview", {
        method: "POST",
        headers: { "Content-Type": "application/json", "X-OpenGent-Tenant": "acme" },
        body: JSON.stringify({ draft_policy: { max_runtime_mode: "auto-accept-edits" } }),
      });
      const preview = await previewRes.json();
      return { initial, patched, preview };
    });

    expect(updated.initial.effective_organization).toBe("OpenGent");
    expect(updated.patched.effective_organization).toBe("Acme T3");
    expect(updated.patched.effective_max_runtime_mode).toBe("auto");
    expect(updated.preview.policy_json.limits.maxRuntimeMode).toBe("auto-accept-edits");
    expect(state.writes.some((w) => w.key === "PATCH /t3-policy")).toBe(true);
    expect(state.writes.some((w) => w.key === "POST /t3-policy:preview")).toBe(true);
  });
});
