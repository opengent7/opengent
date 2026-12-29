import { expect, test } from "@playwright/test";

import { mockApi } from "./mockApi";

test.describe("break-glass controlled access", () => {
  test("an administrator requests an active grant and revokes it", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    const listRequest = page.waitForRequest((request) => {
      const url = new URL(request.url());
      return (
        url.pathname === "/api/v1/break-glass-grants" &&
        url.searchParams.get("instance_id") === "ins_bob-dev"
      );
    });
    await page.goto("./t/acme/instances/ins_bob-dev");
    expect((await listRequest).headers()["x-opengent-tenant"]).toBe("tnt_acme");
    await expect(page.getByText("暂无受控访问授权")).toBeVisible();
    await page.getByRole("button", { name: "申请受控访问" }).click();
    const dialog = page.getByRole("dialog");
    await expect(dialog.getByLabel("时长（分钟）")).toHaveValue("60");
    await dialog
      .getByLabel("原因", { exact: true })
      .fill("排查用户报告的运行时异常，仅查看当前会话状态");
    await dialog.getByLabel("时长（分钟）").fill("90");
    await dialog.getByRole("checkbox", { name: "允许只读查看文件" }).check();
    const createRequest = page.waitForRequest("**/api/v1/instances/ins_bob-dev/break-glass-grants");
    await dialog.getByRole("button", { name: "申请受控访问" }).click();
    expect((await createRequest).headers()["x-opengent-tenant"]).toBe("tnt_acme");
    await expect(dialog).toHaveCount(0);
    await expect
      .poll(
        () =>
          state.writes.find((item) => item.key === "POST /instances/ins_bob-dev/break-glass-grants")
            ?.body,
      )
      .toEqual({
        reason: "排查用户报告的运行时异常，仅查看当前会话状态",
        duration_minutes: 90,
        include_filesystem: true,
      });

    const row = page.getByRole("row", { name: /排查用户报告的运行时异常/ });
    await expect(row).toContainText("Alice Zhang");
    await expect(row).toContainText("生效中");
    await expect(row).toContainText("90 分钟");
    await expect(row.getByRole("button", { name: "打开只读会话" })).toBeVisible();
    await row.getByRole("button", { name: "撤销", exact: true }).click();
    const confirm = page.getByRole("alertdialog");
    await expect(confirm).toContainText("申请人会立即失去对该实例的访问权限");
    await confirm.getByRole("button", { name: "撤销", exact: true }).click();
    await expect(row).toContainText("已撤销");
    await expect(row.getByRole("button", { name: "打开只读会话" })).toHaveCount(0);
    expect(state.breakGlassGrants[0]?.status).toBe("revoked");
  });

  test("an owner without admin access approves a pending grant from its email link", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "member" });
    state.breakGlassGrants.push({
      id: "bgg_pending",
      kind: "break_glass",
      instance_id: "ins_bob-dev",
      project_id: "prj_web",
      owner_id: "usr_1",
      requester_id: "usr_2",
      reason: "排查实例中的错误日志，需要所有者批准只读访问",
      duration_minutes: 60,
      include_filesystem: false,
      approval_mode: "owner_approval",
      status: "pending",
      created_at: new Date().toISOString(),
      approval_deadline: new Date(Date.now() + 30 * 60_000).toISOString(),
    });
    const grantRequest = page.waitForRequest("**/api/v1/break-glass-grants/bgg_pending");
    await page.goto("./break-glass/bgg_pending?tenant=tnt_acme");
    expect((await grantRequest).headers()["x-opengent-tenant"]).toBe("tnt_acme");
    await expect(page.getByRole("heading", { name: "受控访问审批" })).toBeVisible();
    await expect(page).toHaveURL(/\/admin\/break-glass\/bgg_pending\?tenant=tnt_acme$/);
    await expect(page.getByText("ins_bob-dev")).toBeVisible();
    await expect(page.getByRole("button", { name: "拒绝", exact: true })).toBeVisible();
    await expect(page.getByRole("button", { name: "撤销", exact: true })).toBeVisible();
    const approveRequest = page.waitForRequest("**/api/v1/break-glass-grants/bgg_pending:approve");
    await page.getByRole("button", { name: "批准", exact: true }).click();
    expect((await approveRequest).headers()["x-opengent-tenant"]).toBe("tnt_acme");
    await expect(page.getByText("生效中", { exact: true })).toBeVisible();
    await expect(page.getByRole("button", { name: "批准", exact: true })).toHaveCount(0);
    await expect(page.getByRole("button", { name: "拒绝", exact: true })).toHaveCount(0);
    await expect(page.getByRole("button", { name: "撤销", exact: true })).toBeVisible();
    expect(state.breakGlassGrants[0]?.decided_by).toBe("usr_1");
  });

  test("tenant settings submit the selected approval mode", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/settings?tab=security");
    const select = page.getByRole("combobox", { name: "受控访问的审批方式" });
    await expect(select).toContainText("立即生效并通知所有者");
    await expect(page.getByText("更改审批方式会通过站内信和邮件通知租户全体成员。")).toBeVisible();
    await select.click();
    await page.getByRole("option", { name: "需所有者审批（30 分钟内，超时自动拒绝）" }).click();
    await page.getByRole("button", { name: "保存", exact: true }).click();
    await expect
      .poll(
        () => state.writes.find((item) => item.key === "PUT /tenants/acme/security-policy")?.body,
      )
      .toMatchObject({ break_glass_approval: "owner_approval" });
    await page.reload();
    await expect(select).toContainText("需所有者审批（30 分钟内，超时自动拒绝）");
  });
});
