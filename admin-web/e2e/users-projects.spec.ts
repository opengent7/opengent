import { expect, test } from "@playwright/test";

import { mockApi } from "./mockApi";

test.describe("users", () => {
  test("invites a member without exposing the token when e-mail delivery fails", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/users");
    await expect(page.getByRole("cell", { name: /Bob Li/ })).toBeVisible();

    await page.getByRole("button", { name: "邀请成员" }).first().click();
    const invite = page.getByRole("dialog", { name: "邀请成员" });
    await invite.getByLabel("邮箱").fill("erin@example.com");
    await invite.getByRole("button", { name: "加入项目" }).click();
    await invite.getByRole("checkbox", { name: "Web" }).click();
    const responsePromise = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        new URL(response.url()).pathname.endsWith("/tenants/acme/members"),
    );
    await page.getByRole("button", { name: "发送邀请" }).click();
    const response = await responsePromise;
    expect(await response.json()).not.toHaveProperty("invitation_token");
    await expect(invite.getByRole("alert")).toContainText("邀请邮件未发出");
    await expect(invite.getByRole("alert")).toContainText("请检查邮件服务后撤销并重新邀请");
    await expect(
      page.locator('[data-slot="toast-title"]').filter({ hasText: "邀请已创建" }),
    ).toHaveCount(0);
    await expect(invite.getByLabel("邀请链接")).toHaveCount(0);
    await expect(invite).not.toContainText("ogi_test");
    await page.getByRole("button", { name: "完成" }).click();
    expect(state.invitations.at(-1)).toMatchObject({
      email: "erin@example.com",
      project_ids: ["prj_web"],
    });

    await page.getByRole("tab", { name: "待接受的邀请" }).click();
    await expect(page).toHaveURL(/tab=invitations/);
    await expect(page.getByRole("cell", { name: "erin@example.com" })).toBeVisible();
    await page
      .getByRole("row", { name: /dave@example.com/ })
      .getByRole("button", { name: "撤销" })
      .click();
    await page.getByRole("alertdialog").getByRole("button", { name: "撤销" }).click();
    await expect(page.getByRole("cell", { name: "dave@example.com" })).toHaveCount(0);
  });

  test("changes a member's role and disables them after confirmation", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/users");
    await page.getByRole("button", { name: "bob@example.com 的操作" }).click();
    await page.getByRole("menuitemradio", { name: "审计员" }).click();
    await expect(page.getByRole("row", { name: /Bob Li/ }).getByText("审计员")).toBeVisible();

    await page.getByRole("button", { name: "bob@example.com 的操作" }).click();
    await page.getByRole("menuitem", { name: "停用" }).click();
    await expect(page.getByRole("alertdialog")).toContainText(
      "停用后 bob@example.com 无法再进入本租户",
    );
    await page.getByRole("alertdialog").getByRole("button", { name: "停用" }).click();
    await expect(page.getByRole("row", { name: /Bob Li/ }).getByText("已停用")).toBeVisible();
    expect(state.members.find((m) => m.user_id === "usr_2")).toMatchObject({
      role: "auditor",
      status: "disabled",
    });
  });
});

test.describe("projects", () => {
  test("creates a project and lands on its detail page", async ({ page }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/projects");
    await page.getByRole("button", { name: "创建项目" }).first().click();
    const dialog = page.getByRole("dialog");
    await dialog.getByLabel("名称").fill("Data Platform");
    await expect(dialog.getByLabel("标识")).toHaveValue("data-platform");
    await dialog.getByLabel("标识").fill("Data!");
    await dialog.getByRole("button", { name: "创建", exact: true }).click();
    await expect(dialog.getByText("1–63 个小写字母、数字或连字符")).toBeVisible();
    await dialog.getByLabel("标识").fill("data");
    await dialog.getByRole("button", { name: "创建", exact: true }).click();
    await expect(page).toHaveURL(/\/t\/acme\/projects\/prj_data$/);
    await expect(page.getByRole("heading", { name: "Data Platform" })).toBeVisible();
  });

  test("filters the list through the URL and archives, restores and deletes", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/projects?q=ap");
    await expect(page.getByRole("cell", { name: "API", exact: true })).toBeVisible();
    await expect(page.getByRole("cell", { name: "Web", exact: true })).toHaveCount(0);

    await page.getByRole("button", { name: "API 的操作" }).click();
    await page.getByRole("menuitem", { name: "归档" }).click();
    await page.getByRole("alertdialog").getByRole("button", { name: "归档" }).click();
    await expect(page.getByRole("row", { name: /API/ }).getByText("已归档")).toBeVisible();

    await page.getByRole("button", { name: "API 的操作" }).click();
    await page.getByRole("menuitem", { name: "删除" }).click();
    const dialog = page.getByRole("alertdialog");
    await expect(dialog.getByRole("button", { name: "删除" })).toBeDisabled();
    await dialog.getByLabel("输入 api 以确认").fill("api");
    await dialog.getByRole("button", { name: "删除" }).click();
    await expect(page.getByText("没有符合筛选条件的项目")).toBeVisible();
    expect(state.projects.map((p) => p.id)).toEqual(["prj_web"]);
  });

  test("manages project members", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/projects/prj_web?tab=members");
    await expect(page.getByRole("cell", { name: /Bob Li/ })).toBeVisible();

    await page.getByRole("button", { name: "添加成员" }).click();
    await page.getByRole("dialog").getByLabel("成员", { exact: true }).click();
    await page.getByRole("option", { name: /carol@example.com/ }).click();
    await page.getByRole("dialog").getByRole("button", { name: "添加" }).click();
    await expect(page.getByRole("cell", { name: /Carol/ })).toBeVisible();

    await page.getByLabel("bob@example.com 的项目角色").click();
    await page.getByRole("option", { name: "项目管理员" }).click();
    await expect
      .poll(() => state.projectMembers.prj_web?.find((m) => m.user_id === "usr_2")?.role)
      .toBe("project_admin");

    await page.getByRole("row", { name: /Carol/ }).getByRole("button", { name: "移除" }).click();
    await page.getByRole("alertdialog").getByRole("button", { name: "移除" }).click();
    await expect(page.getByRole("cell", { name: /Carol/ })).toHaveCount(0);
  });

  test("project admins can edit their project but not create or delete projects", async ({
    page,
  }) => {
    await mockApi(page, { persona: "projectAdmin" });
    await page.goto("./t/acme/projects");
    await expect(page.getByRole("button", { name: "创建项目" })).toHaveCount(0);
    await page.getByRole("link", { name: "Web" }).last().click();
    await expect(page.getByRole("heading", { name: "Web" })).toBeVisible();
    await page.getByLabel("描述").fill("Frontend");
    await page.locator("form").getByRole("button", { name: "保存" }).click();
    await expect(page.getByText("项目已更新")).toBeVisible();
    await expect(page.getByRole("button", { name: "删除" })).toHaveCount(0);
  });
});
