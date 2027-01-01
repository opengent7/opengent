import { expect, test } from "@playwright/test";

import { mockApi } from "./mockApi";

test.describe("configuration", () => {
  test("instance classes validate the sandbox level and can become the default", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/config/instance-classes");
    await page.getByRole("button", { name: "新建规格" }).click();
    const dialog = page.getByRole("dialog");
    await dialog.getByLabel("名称", { exact: true }).fill("Large");
    await dialog.getByLabel("标识").fill("large-4c8g");
    await dialog.getByLabel("CPU（核）").fill("4");
    await dialog.getByLabel("内存（GiB）").fill("8");
    await dialog.getByRole("button", { name: "gvisor" }).click();
    await expect(dialog.getByText(/Docker 节点须安装 gVisor（runsc）/)).toBeVisible();
    await dialog.getByRole("button", { name: "kata" }).click();
    await expect(dialog.getByText("当前有 0 台就绪的机器支持 kata。")).toBeVisible();
    await dialog.getByRole("button", { name: "保存" }).click();
    await expect(dialog.getByText("允许 Docker 时沙箱等级不能是 kata")).toBeVisible();
    await dialog.getByRole("button", { name: "standard" }).click();
    await dialog.getByRole("button", { name: "保存" }).click();
    await expect(page.getByText("规格已创建")).toBeVisible();
    expect(state.classes.at(-1)).toMatchObject({
      key: "large-4c8g",
      cpu_millis: 4000,
      memory_bytes: 8 * 1024 ** 3,
    });

    await page.getByRole("button", { name: "Large 的操作" }).click();
    await page.getByRole("menuitem", { name: "设为默认" }).click();
    await expect(page.getByRole("row", { name: /Large/ }).getByText("默认")).toBeVisible();
  });

  test("lifecycle policy overrides only the checked fields and the preview shows sources", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/config/lifecycle");
    await page.getByRole("checkbox", { name: "在本层设置 存活时间（分钟）" }).first().click();
    await page.locator("#lc-tenant-idle_timeout_minutes").fill("60");
    await page.getByRole("button", { name: "保存" }).first().click();
    await expect(page.getByText("策略已保存")).toBeVisible();
    expect(
      state.writes.find((w) => w.key === "PUT /lifecycle-policies/tenant/tnt_acme")?.body,
    ).toEqual({
      idle_timeout_minutes: 60,
    });
    const preview = page.getByRole("table", { name: "生效策略预览" });
    const row = preview.getByRole("row", { name: /存活时间（分钟）/ });
    await expect(row.getByText("60")).toBeVisible();
    await expect(row.getByText("租户")).toBeVisible();
  });

  test("quotas: member defaults and a project quota", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/config/quotas");
    await page.locator("#member-defaults-instances").fill("5");
    await page.getByRole("button", { name: "保存" }).click();
    await expect.poll(() => state.memberDefaults).toEqual({ instances: 5 });

    await page.getByRole("button", { name: "编辑 Web" }).click();
    await page.getByRole("dialog").getByLabel("同时运行").fill("4");
    await page.getByRole("dialog").getByLabel("自定义镜像").fill("3");
    await page.getByRole("dialog").getByRole("button", { name: "保存" }).click();
    await expect
      .poll(() => state.projectQuotas.prj_web)
      .toEqual({ running_instances: 4, custom_images: 3 });

    const imageQuota = page.getByTestId("tenant-image-quota-section");
    await expect(imageQuota.getByText("2 / 10")).toBeVisible();
    await expect(imageQuota.getByText("1.5 GiB / 20 GiB")).toBeVisible();
    await expect(imageQuota.getByText("21 / 600")).toBeVisible();
    await expect(imageQuota.getByText(/本月构建分钟自 .*起统计/)).toBeVisible();

    await page.getByRole("button", { name: "编辑 Alice Zhang" }).click();
    await expect(page.getByRole("dialog").getByLabel("自定义镜像")).toHaveCount(0);
  });

  test("model providers and write-only secrets", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/config/model-providers");
    await page.getByRole("button", { name: "添加供应商" }).first().click();
    const dialog = page.getByRole("dialog");
    await dialog.getByLabel("名称").fill("Anthropic");
    await dialog.getByLabel("API Key", { exact: true }).fill("sk-ant-secret-9876");
    await dialog.getByLabel("模型 1 的标识").fill("claude-sonnet-5-5");
    await expect(dialog.getByRole("button", { name: "平台转发（推荐）" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    await dialog.getByRole("button", { name: "直接注入" }).click();
    await expect(dialog.getByText(/实例内的进程能读到它/)).toBeVisible();
    await dialog.getByRole("button", { name: "保存" }).click();
    await expect(page.getByText("****9876")).toBeVisible();
    await expect(page.getByRole("row", { name: /Anthropic/ }).getByText("直接注入")).toBeVisible();
    expect(JSON.stringify(state.providers)).not.toContain("sk-ant-secret");
    expect(state.providers[0]?.credential_mode).toBe("direct");

    await page.goto("./t/acme/config/model-gateway");
    await page.getByRole("button", { name: "模型网关设置", exact: true }).click();
    const drawer = page.getByRole("dialog");
    const instanceGw = drawer.getByRole("switch", { name: "实例经模型网关使用模型" });
    if (await instanceGw.isChecked()) {
      await instanceGw.click();
    }
    await drawer.getByRole("switch", { name: "允许直接注入供应商 API Key" }).click();
    await drawer.getByRole("button", { name: "保存", exact: true }).click();
    await expect(drawer.getByText("有供应商仍在直接注入 Key")).toBeVisible();
    await page.goto("./t/acme/config/model-providers");

    await page.locator("main").getByRole("link", { name: "密钥" }).click();
    await expect(page).toHaveURL(/\/config\/secrets$/);
    await page.getByRole("button", { name: "新建密钥" }).first().click();
    await dialog.getByLabel("名称").fill("github");
    await dialog.getByLabel("环境变量名").fill("gh_token");
    await expect(dialog.getByText("大写字母、数字与下划线")).toBeVisible();
    await dialog.getByLabel("环境变量名").fill("GH_TOKEN");
    await dialog.getByLabel("值").fill("ghp_abcdef1234");
    await dialog.getByRole("button", { name: "保存" }).click();
    await expect(page.getByRole("row", { name: /github/ }).getByText("****1234")).toBeVisible();
  });

  test("egress: rules with a private-range warning, approvals and blocks", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    state.userTimezone = "America/New_York";
    await page.goto("./t/acme/config/egress");
    await page.getByRole("button", { name: "添加规则" }).first().click();
    const dialog = page.getByRole("dialog");
    await dialog.getByLabel("目标").fill("10.20.0.0/16");
    await expect(dialog.getByText(/放行私有或本地地址后/)).toBeVisible();
    await dialog.getByLabel("端口").fill("5432");
    await dialog.getByLabel("到期时间").fill("2026-03-08T02:30");
    await expect(dialog.getByText("请输入在所选时区中存在的时间")).toBeVisible();
    await expect(dialog.getByRole("button", { name: "添加" })).toBeDisabled();
    await dialog.getByLabel("到期时间").fill("2026-10-20T09:30");
    await dialog.getByRole("button", { name: "添加" }).click();
    await expect(page.getByRole("row", { name: /10\.20\.0\.0\/16/ })).toBeVisible();
    expect(state.rules.at(-1)?.expires_at).toBe("2026-10-20T13:30:00.000Z");

    await expect(page.getByRole("region", { name: "内置预设" })).toBeVisible();
    await expect(page).not.toHaveURL(/tab=/);

    await page.getByTestId("egress-pending-banner").getByRole("button", { name: "去审批" }).click();
    await expect(page).toHaveURL(/tab=requests/);
    const sheet = page.getByRole("dialog", { name: "放行申请" });
    const first = sheet.getByRole("row", { name: /internal\.example\.com/ });
    await first.getByRole("button", { name: "批准" }).click();
    const decision = page.getByRole("dialog").last();
    await decision.getByLabel("目标").fill("artifacts.internal.example.com");
    await decision.getByRole("switch", { name: "升级为租户级规则（对全部项目生效）" }).click();
    await decision.getByRole("button", { name: "批准" }).click();
    await expect
      .poll(
        () => state.writes.find((w) => w.key === "POST /egress-rule-requests/egr_1:approve")?.body,
      )
      .toMatchObject({
        domain: "artifacts.internal.example.com",
        to_tenant: true,
      });

    await sheet
      .getByRole("row", { name: /api\.example\.org/ })
      .getByRole("button", { name: "拒绝" })
      .click();
    await expect(decision.getByRole("button", { name: "拒绝" })).toBeDisabled();
    await decision.getByLabel("拒绝原因（会通知申请人）").fill("请改用代理");
    await decision.getByRole("button", { name: "拒绝" }).click();
    await expect(sheet.getByText("没有待审批的申请")).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(sheet).toBeHidden();
    await expect(page).not.toHaveURL(/tab=/);

    await page.goto("./t/acme/config/egress?tab=requests&status=pending");
    await expect(page.getByRole("dialog", { name: "放行申请" })).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("tab", { name: "白名单规则" })).toHaveAttribute(
      "aria-selected",
      "true",
    );

    await page.getByRole("tab", { name: "拦截记录" }).click();
    await expect(page.getByText("域名不在白名单", { exact: true })).toBeVisible();
    await page.getByRole("combobox", { name: "实例" }).click();
    await page.getByPlaceholder("搜索实例名称或输入 ID…").fill("ins_bob-dev");
    await page
      .getByRole("option", { name: /ins_bob-dev/ })
      .first()
      .click();
    await page.getByLabel("开始时间").fill("2026-10-01T00:00");
    await page.getByLabel("结束时间").fill("2026-10-31T00:00");
    await expect(page).toHaveURL(/instance=ins_bob-dev/);
    await expect(page).toHaveURL(/since=2026-10-01T00%3A00/);
    await expect(page).toHaveURL(/until=2026-10-31T00%3A00/);
    await page.getByLabel("按目标搜索").fill("metadata");
    await expect(page.getByText("evil.example.net")).toHaveCount(0);
  });
});
