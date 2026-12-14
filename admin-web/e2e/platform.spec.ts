import { expect, test } from "@playwright/test";

import { mockApi } from "./mockApi";

test.describe("platform area", () => {
  test("non super admins are sent away from the platform area", async ({ page }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./platform/tenants");
    await expect(page).not.toHaveURL(/platform/);
  });

  test("overview counts tenants, cross-tenant metrics, components and lists alerts", async ({
    page,
  }) => {
    await mockApi(page, { persona: "superAdmin" });
    await page.goto("./platform");
    await expect(page.getByText("1 个正常，1 个已暂停")).toBeVisible();
    await expect(page.getByText("租户 Globex 已暂停")).toBeVisible();
    await expect(page.getByText("各租户实例与资源排行")).toBeVisible();
    await expect(page.getByText("平台底层组件状态")).toBeVisible();
    await expect(page.getByText("控制面数据库")).toBeVisible();
    await expect(page.getByText("生命周期任务队列")).toBeVisible();
    await page.getByRole("button", { name: "30 天" }).click();
    await expect(page.getByText("全平台近 30 天运行时长")).toBeVisible();
  });

  test("create, suspend and resume tenants", async ({ page }) => {
    const state = await mockApi(page, { persona: "superAdmin" });
    await page.goto("./platform/tenants");
    await page.getByRole("button", { name: "创建租户" }).click();
    const dialog = page.getByRole("dialog");
    await dialog.getByLabel("名称").fill("Initech Labs");
    await expect(dialog.getByLabel("标识")).toHaveValue("initech-labs");
    await dialog.getByLabel("管理员邮箱").fill("peter@initech.example");
    await dialog.getByRole("button", { name: "创建" }).click();
    await expect(page.getByLabel("初始密码")).toHaveValue("Init-Pass-123");
    expect(state.writes.find((w) => w.key === "POST /tenants")?.body).toMatchObject({
      name: "Initech Labs",
      slug: "initech-labs",
      default_locale: "zh-CN",
      default_timezone: "Asia/Shanghai",
      admin: { email: "peter@initech.example" },
    });
    await page.getByRole("button", { name: "完成" }).click();
    await expect(page.getByRole("row", { name: /Initech Labs/ })).toBeVisible();

    await page.getByRole("button", { name: "Acme 的操作" }).click();
    await page.getByRole("menuitem", { name: "暂停" }).click();
    const confirm = page.getByRole("alertdialog");
    await expect(confirm.getByRole("button", { name: "暂停" })).toBeDisabled();
    await confirm.getByLabel("输入 acme 以确认").fill("acme");
    await confirm.getByRole("button", { name: "暂停" }).click();
    await expect
      .poll(() => state.writes.some((w) => w.key === "POST /tenants/tnt_acme:suspend"))
      .toBe(true);

    await page.getByRole("button", { name: "Globex 的操作" }).click();
    await page.getByRole("menuitem", { name: "恢复" }).click();
    await expect
      .poll(() => state.writes.some((w) => w.key === "POST /tenants/tnt_globex:resume"))
      .toBe(true);
  });

  test("runtime versions: digest validation, auto-register, publish, default and block", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "superAdmin" });
    await page.goto("./platform/runtimes");
    await page.getByRole("button", { name: "添加版本" }).click();
    const dialog = page.getByRole("dialog");
    await dialog.locator("#rt-image").fill("registry.example.com/opengent/runtime:0.5.0");
    await expect(dialog.getByText("镜像必须以 @sha256:<64 位十六进制> 结尾")).toBeVisible();
    await dialog
      .getByLabel("镜像")
      .fill(`registry.example.com/opengent/runtime@sha256:${"c".repeat(64)}`);
    await dialog.getByRole("button", { name: "从镜像登记" }).click();
    await expect(page.getByRole("cell", { name: /0\.5\.0/ }).first()).toBeVisible();
    await expect
      .poll(() => state.writes.some((w) => w.key === "POST /runtimes:register-from-image"))
      .toBe(true);

    await page.getByRole("button", { name: "0.4.0 的操作" }).click();
    await page.getByRole("menuitem", { name: "发布" }).click();
    await page.getByRole("alertdialog").getByRole("button", { name: "发布" }).click();
    await expect
      .poll(() => state.writes.some((w) => w.key === "POST /runtimes/0.4.0:publish"))
      .toBe(true);
    await page.getByRole("button", { name: "0.4.0 的操作" }).click();
    await page.getByRole("menuitem", { name: "设为默认" }).click();
    const force = page.getByRole("dialog", { name: "强制继续", exact: true });
    await force.getByLabel("强制操作原因").fill("E2E default switch");
    await force.getByRole("button", { name: "强制继续", exact: true }).click();
    await expect
      .poll(() => state.writes.some((w) => w.key === "POST /runtimes/0.4.0:set-default"))
      .toBe(true);

    await page.getByRole("button", { name: "0.3.0 的操作" }).click();
    await page.getByRole("menuitem", { name: "拉黑" }).click();
    const reason = page.getByRole("dialog");
    await reason.getByLabel("原因").fill("CVE-2026-0001");
    await reason.getByRole("button", { name: "拉黑" }).click();
    await expect
      .poll(() => state.writes.find((w) => w.key === "POST /runtimes/0.3.0:block")?.body)
      .toEqual({ reason: "CVE-2026-0001" });
  });

  test("agent catalog: tabs, version policy, sync, add, verify and publish a version", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "superAdmin" });
    await page.goto("./platform/agents");
    await expect(page.getByRole("tab", { name: "Claude Code" })).toBeVisible();
    await expect(page.getByRole("tab", { name: "Codex" })).toBeVisible();

    await page.getByLabel("平台版本范围（SemVer）").fill(">=2.1.40 <3.0.0");
    await page.getByRole("button", { name: "保存策略" }).click();
    await expect
      .poll(() => state.writes.find((w) => w.key === "PATCH /agents/claude-code")?.body)
      .toMatchObject({ version_policy: { range: ">=2.1.40 <3.0.0" } });

    await page.getByRole("button", { name: "立即同步上游" }).click();
    await expect
      .poll(() => state.writes.some((w) => w.key === "POST /agents/claude-code:sync-upstream"))
      .toBe(true);

    await page.getByRole("button", { name: "添加版本" }).click();
    await page.getByRole("dialog").getByLabel("版本", { exact: true }).fill("2.2.0");
    await page.getByRole("dialog").getByRole("button", { name: "添加" }).click();
    await expect(page.getByText("版本 2.2.0 已添加")).toBeVisible();

    await page.getByRole("button", { name: "2.2.0 的操作" }).click();
    await page.getByRole("menuitem", { name: "标记为已验证" }).click();
    await expect
      .poll(() =>
        state.writes.some((w) => w.key === "POST /agents/claude-code/versions/2.2.0:verify"),
      )
      .toBe(true);
    await page.getByRole("button", { name: "2.2.0 的操作" }).click();
    await page.getByRole("menuitem", { name: "发布到 Beta 通道" }).click();
    await page.getByRole("alertdialog").getByRole("button", { name: "发布到 Beta 通道" }).click();
    await expect
      .poll(
        () =>
          state.writes.find((w) => w.key === "POST /agents/claude-code/versions/2.2.0:publish")
            ?.body,
      )
      .toEqual({ channel: "beta" });

    await page.getByRole("tab", { name: "Codex" }).click();
    await expect(page).toHaveURL(/agent=codex/);
  });

  test("all projects search and tenant filter go through the URL", async ({ page }) => {
    await mockApi(page, { persona: "superAdmin" });
    await page.goto("./platform/projects");
    await expect(page.getByRole("cell", { name: /Ops/ })).toBeVisible();
    await page.getByPlaceholder("搜索项目名称或标识").fill("web");
    await expect(page).toHaveURL(/q=web/);
    await expect(page.getByRole("cell", { name: /Ops/ })).toHaveCount(0);
    await expect(page.getByRole("cell", { name: /Web/ })).toBeVisible();
  });

  test("cross-tenant audit filters by tenant", async ({ page }) => {
    await mockApi(page, { persona: "superAdmin" });
    await page.goto("./platform/audit");
    await expect(page.getByRole("button", { name: "账号密码登录" })).toBeVisible();
    await expect(page.getByRole("cell", { name: "平台" })).toBeVisible();
    await page.goto("./platform/audit?tenant=tnt_globex");
    await expect(page.getByRole("button", { name: "暂停租户" })).toBeVisible();
    await expect(page.getByRole("button", { name: "账号密码登录" })).toHaveCount(0);
  });

  test("desktop releases list and per-channel policy editing", async ({ page }) => {
    const state = await mockApi(page, { persona: "superAdmin" });
    state.desktopReleases = [
      {
        id: "drl_1",
        version: "1.2.0",
        channel: "stable",
        platform: "mac",
        arch: "arm64",
        staging_percentage: 25,
        created_at: "2026-10-15T08:00:00Z",
      },
    ];
    await page.goto("./platform/settings?tab=desktop");
    await expect(
      page.getByRole("row", { name: /1.2.0.*稳定通道.*macOS.*arm64.*25%/ }),
    ).toBeVisible();
    const stable = page.getByRole("form", { name: "稳定通道更新策略" });
    await stable.getByLabel("推荐版本").fill("1.2.0");
    await stable.getByLabel("最低版本").fill("1.0.0");
    await stable.getByRole("button", { name: "保存" }).click();
    await expect
      .poll(() => state.writes.find((w) => w.key === "PUT /desktop-releases/policy/stable")?.body)
      .toEqual({ recommended_version: "1.2.0", minimum_version: "1.0.0" });
    await expect(stable.getByRole("button", { name: "保存" })).toBeDisabled();
    await stable.getByLabel("最低版本").fill("");
    await stable.getByRole("button", { name: "保存" }).click();
    await expect
      .poll(() => state.desktopPolicies.find((p) => p.channel === "stable")?.minimum_version)
      .toBe("");
    const beta = page.getByRole("form", { name: "Beta 通道更新策略" });
    await beta.getByLabel("推荐版本").fill("1.3.0-beta.1");
    await beta.getByRole("button", { name: "保存" }).click();
    await expect
      .poll(() => state.desktopPolicies.find((p) => p.channel === "beta")?.recommended_version)
      .toBe("1.3.0-beta.1");
  });

  test("system settings warn about a same-site instance domain", async ({ page }) => {
    const state = await mockApi(page, { persona: "superAdmin" });
    await page.goto("./platform/settings");
    await expect(page.getByText("实例域名与控制台域名重叠")).toBeVisible();
    await page.getByLabel("显示名").fill("Initech Cloud");
    await page.getByRole("button", { name: "保存", disabled: false }).click();
    await expect
      .poll(() => state.writes.find((w) => w.key === "PUT /settings")?.body)
      .toMatchObject({
        branding: { display_name: "Initech Cloud" },
        default_timezone: "Asia/Shanghai",
      });
  });
});
