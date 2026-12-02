import { expect, type Page, test } from "@playwright/test";

import { mockApi, PASSWORD, type Persona } from "./mockApi";

const TENANT_MENU = [
  "概览",
  "项目",
  "Skill、MCP 与插件",
  "Agent 版本",
  "模型",
  "用户",
  "服务账号",
  "实例",
  "机器",
  "自定义镜像",
  "实例规格",
  "生命周期策略",
  "网络出站策略",
  "用量",
  "审计日志",
  "配额",
  "租户设置",
];

const TENANT_GROUPS = [
  "工作台",
  "智能体资源",
  "组织与权限",
  "运行与环境",
  "记录与统计",
  "系统设置",
];

async function menu(page: Page): Promise<string[]> {
  const sidebar = page.locator("[data-sidebar=sidebar]");
  return (
    await sidebar
      .locator("[data-sidebar=menu-button], [data-sidebar=menu-sub-button]")
      .allInnerTexts()
  ).map((s) => s.trim());
}

test.describe("login", () => {
  test("signs in and lands on the tenant dashboard", async ({ page }) => {
    await mockApi(page, { persona: "tenantAdmin", loggedIn: false });
    await page.goto("./");
    await expect(page).toHaveURL(/\/admin\/login/);
    await page.getByLabel("邮箱").fill("alice@example.com");
    await page.getByLabel("密码", { exact: true }).fill("wrong-password-123");
    await page.getByRole("button", { name: "登录", exact: true }).click();
    await expect(page.getByText("邮箱或密码不正确。")).toBeVisible();

    await page.getByLabel("密码", { exact: true }).fill(PASSWORD);
    await page.getByRole("button", { name: "登录", exact: true }).click();
    await expect(page).toHaveURL(/\/admin\/t\/acme$/);
    await expect(page.getByRole("heading", { name: "概览" })).toBeVisible();

    // 刷新后用 Refresh Token Cookie 恢复会话。
    await page.reload();
    await expect(page.getByRole("heading", { name: "概览" })).toBeVisible();
  });

  test("forces an initial password change before anything else", async ({ page }) => {
    const state = await mockApi(page, {
      persona: "tenantAdmin",
      loggedIn: false,
      mustChangePassword: true,
    });
    await page.goto("./login");
    await page.getByLabel("邮箱").fill("alice@example.com");
    await page.getByLabel("密码", { exact: true }).fill(PASSWORD);
    await page.getByRole("button", { name: "登录", exact: true }).click();
    await expect(page).toHaveURL(/\/change-password$/);
    await expect(page.getByText("首次登录需要修改初始密码")).toBeVisible();

    // 直接访问其他页面仍被带回改密页。
    await page.goto("./t/acme/users");
    await expect(page).toHaveURL(/\/change-password$/);

    await page.getByLabel("当前密码").fill(PASSWORD);
    await page.getByLabel("新密码", { exact: true }).fill("short");
    await page.getByLabel("确认新密码").fill("short");
    await page.getByRole("button", { name: "修改密码" }).click();
    await expect(page.getByText("至少 12 个字符").first()).toBeVisible();
    expect(state.passwordChanges).toBe(0);

    await page.getByLabel("新密码", { exact: true }).fill("a-much-better-passphrase");
    await page.getByLabel("确认新密码").fill("a-much-better-passphrase");
    await page.getByRole("button", { name: "修改密码" }).click();
    await expect(page).toHaveURL(/\/admin\/t\/acme$/);
    expect(state.passwordChanges).toBe(1);
  });

  test("redirects back to the requested page after signing in", async ({ page }) => {
    await mockApi(page, { persona: "tenantAdmin", loggedIn: false });
    await page.goto("./t/acme/config/quotas");
    await expect(page).toHaveURL(/\/login\?redirect=/);
    await page.getByLabel("邮箱").fill("alice@example.com");
    await page.getByLabel("密码", { exact: true }).fill(PASSWORD);
    await page.getByRole("button", { name: "登录", exact: true }).click();
    await expect(page).toHaveURL(/\/admin\/t\/acme\/config\/quotas$/);
  });
});

// 需求文档 §10.1"按角色可见"。
test.describe("menus by role", () => {
  const cases: { persona: Persona; start: string; url: RegExp; items: string[] }[] = [
    { persona: "tenantAdmin", start: "./", url: /\/t\/acme$/, items: TENANT_MENU },
    {
      persona: "projectAdmin",
      start: "./",
      url: /\/t\/acme\/projects$/,
      items: ["项目", "Web", "自定义镜像", "用量"],
    },
    { persona: "auditor", start: "./", url: /\/t\/acme\/audit$/, items: ["用量", "审计日志"] },
  ];
  for (const c of cases) {
    test(c.persona, async ({ page }) => {
      await mockApi(page, { persona: c.persona });
      await page.goto(c.start);
      await expect(page).toHaveURL(c.url);
      await expect.poll(() => menu(page)).toEqual(c.items);
      if (c.persona === "tenantAdmin") {
        const groups = await page
          .locator("[data-sidebar=sidebar] [data-sidebar=group-label]")
          .allInnerTexts();
        expect(groups.map((s) => s.trim())).toEqual(TENANT_GROUPS);
      }
    });
  }

  test("project admins only see the projects they manage and cannot open other modules", async ({
    page,
  }) => {
    await mockApi(page, { persona: "projectAdmin" });
    await page.goto("./t/acme/projects");
    await expect(page.getByRole("cell", { name: "Web", exact: true })).toBeVisible();
    await expect(page.getByRole("cell", { name: "API", exact: true })).toHaveCount(0);
    await page.goto("./t/acme/users");
    await expect(page).toHaveURL(/\/t\/acme\/projects$/);
  });

  test("project members get the no-access page", async ({ page }) => {
    await mockApi(page, { persona: "member" });
    await page.goto("./");
    await expect(page).toHaveURL(/\/no-access\?tenant=acme$/);
    await expect(page.getByText("没有管理权限")).toBeVisible();
  });

  test("super admins land in the platform area and can enter a tenant view", async ({ page }) => {
    const state = await mockApi(page, { persona: "superAdmin" });
    await page.goto("./");
    await expect(page).toHaveURL(/\/platform$/);
    await expect(page.getByText("平台管理").first()).toBeVisible();
    await expect
      .poll(() => menu(page))
      .toEqual([
        "平台概览",
        "租户管理",
        "全部项目",
        "全部用户",
        "注册申请",
        "套餐定义",
        "资源池",
        "Agent 目录",
        "Runtime 版本",
        "镜像构建",
        "模型网关插件",
        "跨租户审计",
        "系统设置",
      ]);

    await page.getByRole("button", { name: "切换租户" }).click();
    await page.getByRole("option", { name: "Globex" }).click();
    await expect(page).toHaveURL(/\/t\/globex$/);
    await expect(page.getByText("正在以超级管理员身份管理租户 Globex")).toBeVisible();
    await expect.poll(() => menu(page)).toEqual(TENANT_MENU);
    expect(state.enterViewCalls).toEqual(["tnt_globex"]);

    // 同一会话内再次进入不重复记录。
    await page.getByRole("link", { name: "配额" }).click();
    await page.reload();
    await expect(page.getByText("正在以超级管理员身份管理租户 Globex")).toBeVisible();
    expect(state.enterViewCalls).toEqual(["tnt_globex"]);

    await page.getByRole("link", { name: "返回平台管理" }).click();
    await expect(page).toHaveURL(/\/platform$/);
  });
});

test.describe("shell", () => {
  test("switching tenants keeps the page type", async ({ page }) => {
    await mockApi(page, { persona: "superAdmin" });
    await page.goto("./t/acme/config/quotas");
    await page.getByRole("button", { name: "切换租户" }).click();
    await page.getByRole("option", { name: "Globex" }).click();
    await expect(page).toHaveURL(/\/t\/globex\/config\/quotas$/);
  });

  test("the command palette navigates with the keyboard", async ({ page }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme");
    await expect(page.getByRole("heading", { name: "概览" })).toBeVisible();
    await page.keyboard.press("ControlOrMeta+k");
    await page.getByPlaceholder("输入页面、租户或命令…").fill("配额");
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(/\/t\/acme\/config\/quotas$/);
    await expect(page.getByRole("heading", { name: "配额" })).toBeVisible();
  });

  test("notifications show the unread count and can be marked as read", async ({ page }) => {
    await mockApi(page, {
      persona: "tenantAdmin",
      notifications: [
        { id: "ntf_1", title: "你已加入 Acme", body: "Alice 已把你加入该租户。", read: false },
        { id: "ntf_2", title: "出站申请已批准", body: "registry.npmjs.org", read: false },
      ],
    });
    await page.goto("./t/acme");
    const bell = page.getByRole("button", { name: /通知（2 条未读）/ });
    await expect(bell).toBeVisible();
    await bell.click();
    await expect(page.getByText("你已加入 Acme")).toBeVisible();
    await page.getByRole("button", { name: "全部标为已读" }).click();
    await expect(page.getByRole("button", { name: /通知（无未读）/ })).toBeVisible();
  });

  test("theme changes are saved to the account", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme");
    await page.getByRole("button", { name: "用户菜单" }).click();
    await page.getByRole("menuitem", { name: "外观设置" }).click();
    await page.getByRole("button", { name: "深色" }).click();
    await expect(page.locator("html")).toHaveClass(/dark/);
    await expect
      .poll(() => state.preferenceUpdates)
      .toContainEqual({
        preferences: { theme: "dark", color_theme: "zinc" },
      });
  });

  test("personal time zone is saved to the account", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    state.userTimezone = "Mars/Olympus";
    await page.goto("./t/acme/projects");
    const projectRow = page.getByRole("row", { name: /Web/ });
    await expect(projectRow).toContainText("2026年10月10日");
    await page.getByRole("button", { name: "用户菜单" }).click();
    await page.getByRole("menuitem", { name: "时区" }).click();
    const dialog = page.getByRole("dialog", { name: "个人时区" });
    await dialog.getByLabel("时区").click();
    await page.getByRole("option", { name: /^Pacific\/Honolulu[（(]/ }).click();
    await dialog.getByRole("button", { name: "保存" }).click();

    await expect(dialog).toHaveCount(0);
    await expect(page.getByText("时区已更新")).toBeVisible();
    await expect(projectRow).toContainText("2026年10月9日");
    await expect.poll(() => state.userTimezone).toBe("Pacific/Honolulu");
    await expect(state.preferenceUpdates).toContainEqual({ timezone: "Pacific/Honolulu" });
  });

  test("signing out returns to the login page", async ({ page }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme");
    await page.getByRole("button", { name: "用户菜单" }).click();
    await page.getByRole("menuitem", { name: "退出登录" }).click();
    await expect(page).toHaveURL(/\/login$/);
    await page.goto("./t/acme");
    await expect(page).toHaveURL(/\/login\?redirect=/);
  });
});
