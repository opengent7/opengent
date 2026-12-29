import { expect, type Page, test } from "@playwright/test";

import { mockApi, PASSWORD, type Persona } from "./mockApi";

const TENANT_MENU = [
  "概览",
  "项目",
  "能力中心",
  "Agent 与接入策略",
  "评测",
  "模型",
  "密钥",
  "实例",
  "机器",
  "镜像与模板",
  "出站网络",
  "成员",
  "用量与配额",
  "审计日志",
  "设置",
];

const TENANT_GROUPS = ["工作台", "智能体资源", "运行与环境", "组织与治理"];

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

test.describe("menus by role", () => {
  const cases: { persona: Persona; start: string; url: RegExp; items: string[] }[] = [
    { persona: "tenantAdmin", start: "./", url: /\/t\/acme$/, items: TENANT_MENU },
    {
      persona: "projectAdmin",
      start: "./",
      url: /\/t\/acme\/projects$/,
      items: ["项目", "Web", "自定义镜像", "用量"],
    },
    {
      persona: "auditor",
      start: "./",
      url: /\/t\/acme\/audit$/,
      items: ["护栏策略", "用量", "审计日志"],
    },
  ];
  for (const c of cases) {
    test(c.persona, async ({ page }) => {
      await mockApi(page, { persona: c.persona });
      await page.goto(c.start);
      await expect(page).toHaveURL(c.url);
      await expect.poll(() => menu(page)).toEqual(c.items);
      if (c.persona === "tenantAdmin") {
        await expect(page.locator("[data-sidebar=sidebar] [data-sidebar=group-label]")).toHaveCount(
          0,
        );
        const groupLabels = await page
          .locator("[data-sidebar=sidebar] [data-sidebar=group]")
          .evaluateAll((els) => els.map((el) => el.getAttribute("aria-label")));
        expect(groupLabels).toEqual(TENANT_GROUPS);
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
    await expect(
      page.getByText("当前角色无权访问该页面，已为你跳转到可访问的页面。"),
    ).toBeVisible();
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
        "概览",
        "租户",
        "目录",
        "套餐与资源池",
        "Agent 目录",
        "Runtime 版本",
        "镜像构建",
        "审计日志",
        "设置",
      ]);

    await page.getByRole("link", { name: "Runtime 版本" }).click();
    await expect(page).toHaveURL(/\/platform\/runtimes$/);

    await page.getByRole("button", { name: "切换租户" }).click();
    await page.getByRole("option", { name: "Globex" }).click();
    await expect(page).toHaveURL(/\/t\/globex$/);
    await expect(page.getByText("正在以超级管理员身份管理租户 Globex")).toBeVisible();
    await expect.poll(() => menu(page)).toEqual(TENANT_MENU);
    expect(state.enterViewCalls).toEqual(["tnt_globex"]);

    await page.getByRole("link", { name: "用量与配额" }).click();
    await page.getByRole("link", { name: "配额与套餐" }).click();
    await expect(page).toHaveURL(/\/t\/globex\/config\/quotas$/);
    await page.reload();
    await expect(page.getByText("正在以超级管理员身份管理租户 Globex")).toBeVisible();
    expect(state.enterViewCalls).toEqual(["tnt_globex"]);

    await page.getByRole("link", { name: "返回平台管理" }).click();
    await expect(page).toHaveURL(/\/platform\/runtimes$/);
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

  test("the command palette navigates with the keyboard and bilingual sub-tab keywords", async ({
    page,
  }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme");
    await expect(page.getByRole("heading", { name: "概览" })).toBeVisible();
    await page.keyboard.press("ControlOrMeta+k");
    await page.getByPlaceholder("输入页面、租户或命令…").fill("配额");
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(/\/t\/acme\/config\/quotas$/);
    await expect(page.getByRole("heading", { name: "配额与套餐" })).toBeVisible();

    await page.keyboard.press("ControlOrMeta+k");
    await page.getByPlaceholder("输入页面、租户或命令…").fill("sso");
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(/\/t\/acme\/settings\?tab=sso$/);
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
    await page.getByRole("button", { name: "明暗模式" }).click();
    await page.getByRole("menuitemradio", { name: "深色" }).click();
    await expect(page.locator("html")).toHaveClass(/dark/);
    await expect
      .poll(() => state.preferenceUpdates)
      .toContainEqual({
        preferences: { theme: "dark", color_theme: "zinc" },
      });

    await page.getByRole("button", { name: "明暗模式" }).click();
    await page.getByRole("menuitemradio", { name: "晴蓝" }).click();
    await expect(page.locator("html")).toHaveAttribute("data-theme", "blue");
    await expect
      .poll(() => state.preferenceUpdates)
      .toContainEqual({
        preferences: { theme: "dark", color_theme: "blue" },
      });
  });

  test("profile display name can be updated from the user menu", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme");
    await page.getByRole("button", { name: "用户菜单" }).click();
    await page.getByRole("menuitem", { name: "个人资料" }).click();
    const dialog = page.getByRole("dialog", { name: "个人资料", exact: true });
    await dialog.getByLabel("显示名称").fill("Alice Lin");
    await dialog.getByRole("button", { name: "保存" }).click();
    await expect(dialog).toHaveCount(0);
    await expect(page.getByText("个人资料已更新")).toBeVisible();
    await expect.poll(() => state.userName).toBe("Alice Lin");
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
    await page.getByPlaceholder("输入时区、城市或偏移量搜索…").fill("Honolulu");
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

  test("mobile sidebar drawer closes automatically after tapping a nav item", async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme");
    await page.getByRole("button", { name: /侧边栏|Sidebar/ }).click();
    const drawer = page.getByRole("dialog");
    await expect(drawer).toBeVisible();
    await drawer.getByRole("link", { name: "项目" }).click();
    await expect(page).toHaveURL(/\/t\/acme\/projects$/);
    await expect(drawer).toHaveCount(0);
  });

  test("unknown tenant path renders 404 inside AppShell and links back to the same tenant", async ({
    page,
  }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/does-not-exist");
    await expect(page.getByText("404")).toBeVisible();
    await expect(page.getByRole("link", { name: "概览" }).first()).toBeVisible();
    await page.getByRole("link", { name: "返回首页" }).click();
    await expect(page).toHaveURL(/\/t\/acme$/);
  });

  test("detail page BackLink preserves list filters", async ({ page }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/instances?state=running");
    await expect(page.getByRole("link", { name: "bob-dev" })).toBeVisible();
    await page.getByRole("link", { name: "bob-dev" }).click();
    await expect(page).toHaveURL(/\/t\/acme\/instances\/ins_bob-dev$/);
    await page.locator("main").getByRole("link", { name: "实例" }).click();
    await expect(page).toHaveURL(/\/t\/acme\/instances\?state=/);
  });

  test("account sessions page lists active devices and revokes another session", async ({
    page,
  }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme");
    await page.getByRole("button", { name: "用户菜单" }).click();
    await page.getByRole("menuitem", { name: "登录设备" }).click();
    await expect(page).toHaveURL(/\/account\/sessions$/);
    await expect(page.getByRole("heading", { name: "登录设备" })).toBeVisible();
    await expect(page.getByText("198.51.100.10")).toBeVisible();
    await expect(page.getByText("203.0.113.42")).toBeVisible();

    await page.getByRole("button", { name: "注销设备", exact: true }).click();
    const dialog = page.getByRole("alertdialog");
    await dialog.getByRole("button", { name: "注销设备" }).click();
    await expect(page.getByText("203.0.113.42")).toHaveCount(0);
    await expect(page.getByText("198.51.100.10")).toBeVisible();
  });

  test("collapsed sidebar state persists across page reloads via cookie", async ({ page }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme");
    const wrapper = page.locator("[data-slot=sidebar]");
    await expect(wrapper).toHaveAttribute("data-state", "expanded");

    await page.locator("[data-sidebar=trigger]").click();
    await expect(wrapper).toHaveAttribute("data-state", "collapsed");

    await page.reload();
    await expect(page.locator("[data-slot=sidebar]")).toHaveAttribute("data-state", "collapsed");
  });

  test("top bar running instances capsule links to running instances and command palette opens quick create", async ({
    page,
  }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme");
    const capsule = page.locator("header").getByRole("link", { name: /运行中/ });
    await expect(capsule).toBeVisible();
    await capsule.click();
    await expect(page).toHaveURL(/\/t\/acme\/instances/);

    await page.keyboard.press("ControlOrMeta+k");
    await page.getByPlaceholder("输入页面、租户或命令…").fill("新建自定义镜像");
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(/\/t\/acme\/config\/custom-images\/new$/);
  });
});
