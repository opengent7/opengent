import { expect, test } from "@playwright/test";

import { makeNode, mockApi } from "./mockApi";

test.describe("dashboard, audit and settings", () => {
  test("dashboard shows metrics, the trend and alerts", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    state.nodes.tgt_main!.push(makeNode("nod_2", { hostname: "worker-2", status: "not_ready" }));
    state.instances[0]!.state = "failed";
    await page.goto("./t/acme");
    await expect(page.getByRole("link", { name: /^实例/ }).last()).toContainText("3");
    await expect(page.getByText("今日唤醒 4 次")).toBeVisible();
    const alerts = page.getByRole("list", { name: "告警" });
    await expect(alerts).toContainText("main 的节点 worker-2 离线");
    await expect(alerts).toContainText("1 个实例失败或不可用");
    const pending = page.getByRole("list", { name: "待我处理" });
    await expect(pending).toContainText("出站放行申请");
    await expect(pending).toContainText("2 项");
    await expect(page.getByText("平台服务", { exact: true })).toBeVisible();
    await expect(page.getByText(/唤醒 \/ bob-dev/)).toBeVisible();
    await expect(page.getByText(/休眠 \/ alice-api/)).toHaveCount(0);
    await page.getByRole("button", { name: "全部", exact: true }).click();
    await expect(page.getByText(/休眠 \/ alice-api/)).toBeVisible();
    await expect(page.getByText("创建项目")).toBeVisible();
  });

  test("capacity chart clamps long unbroken tooltips and axis labels inside 375px viewport", async ({
    page,
  }) => {
    await page.setViewportSize({ width: 375, height: 812 });
    const state = await mockApi(page, { persona: "tenantAdmin" });
    const baseTarget = state.targets[0]!;
    state.targets = Array.from({ length: 20 }, (_, i) => {
      const id = `tgt_cap_${i}`;
      const name =
        i === 0
          ? "ultra-long-unbroken-machine-hostname-production-cluster-00000000000000000000000000000000"
          : i === 19
            ? "WWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWWW19"
            : `cap-machine-${i}`;
      state.nodes[id] = [makeNode(`nod_cap_${i}`, { hostname: `host-${i}` })];
      return { ...baseTarget, id, name };
    });

    await page.goto("./t/acme");
    const capacitySvg = page.locator('[data-slot="chart"] svg[role="application"]').nth(1);
    await expect(capacitySvg).toBeVisible();
    await capacitySvg.scrollIntoViewIfNeeded();
    await capacitySvg.focus();

    const checkClamped = async (key: "Home" | "End", expectedFragment: string) => {
      await page.keyboard.press(key);
      const chart = capacitySvg.locator("xpath=ancestor::*[@data-slot='chart'][1]");
      const tooltip = chart.locator("[data-chart-tooltip]");
      await expect(tooltip).toBeVisible();
      await expect(tooltip).toContainText(expectedFragment);

      const metrics = await chart.evaluate((chartEl) => {
        const tt = chartEl.querySelector<HTMLElement>("[data-chart-tooltip]");
        const inner = tt?.firstElementChild as HTMLElement | null;
        const svg = chartEl.querySelector<SVGSVGElement>("svg");
        const chartRect = chartEl.getBoundingClientRect();
        const ttRect = tt?.getBoundingClientRect();
        const minTextX = svg
          ? Math.min(
              ...Array.from(svg.querySelectorAll<SVGTextElement>("text")).map((t) => t.getBBox().x),
            )
          : 0;
        return {
          chartRect: {
            left: chartRect.left,
            right: chartRect.right,
            top: chartRect.top,
            bottom: chartRect.bottom,
          },
          ttRect: ttRect
            ? {
                left: ttRect.left,
                right: ttRect.right,
                top: ttRect.top,
                bottom: ttRect.bottom,
              }
            : null,
          chartOverflowX: chartEl.scrollWidth - chartEl.clientWidth,
          ttOverflowX: tt ? tt.scrollWidth - tt.clientWidth : 999,
          innerOverflowX: inner ? inner.scrollWidth - inner.clientWidth : 999,
          docOverflowX: document.documentElement.scrollWidth - window.innerWidth,
          minTextX,
        };
      });

      expect(metrics.ttRect).not.toBeNull();
      expect(metrics.ttRect!.left).toBeGreaterThanOrEqual(metrics.chartRect.left - 0.5);
      expect(metrics.ttRect!.right).toBeLessThanOrEqual(metrics.chartRect.right + 0.5);
      expect(metrics.ttRect!.top).toBeGreaterThanOrEqual(metrics.chartRect.top - 0.5);
      expect(metrics.ttRect!.bottom).toBeLessThanOrEqual(metrics.chartRect.bottom + 0.5);
      expect(metrics.chartOverflowX).toBeLessThanOrEqual(0);
      expect(metrics.ttOverflowX).toBeLessThanOrEqual(0);
      expect(metrics.innerOverflowX).toBeLessThanOrEqual(0);
      expect(metrics.docOverflowX).toBeLessThanOrEqual(0);
      expect(metrics.minTextX).toBeGreaterThanOrEqual(0);
    };

    await checkClamped("Home", "ultra-long-unbroken-machine-hostname");
    await checkClamped("End", "WWWWWWWW");
  });

  test("audit log filters through the URL and opens the detail drawer", async ({ page }) => {
    await mockApi(page, { persona: "auditor" });
    await page.goto("./t/acme/audit?result=failure");
    await expect(page.getByRole("button", { name: "删除机器" })).toBeVisible();
    await expect(page.getByRole("button", { name: "创建项目" })).toHaveCount(0);
    await page.getByRole("button", { name: "删除机器" }).click();
    const drawer = page.getByRole("dialog");
    await expect(drawer).toContainText("机器");
    await expect(drawer).toContainText("tgt_main");
    await expect(drawer).toContainText('"reason": "denied"');
    await drawer.getByRole("button", { name: "关闭" }).click();

    const downloadPromise = page.waitForEvent("download");
    await page.getByRole("button", { name: "导出" }).click();
    await page.getByRole("menuitem", { name: "导出 CSV" }).click();
    const download = await downloadPromise;
    expect(download.suggestedFilename()).toMatch(/^audit-acme-\d{4}-\d{2}-\d{2}\.csv$/);
  });

  test("tenant settings: branding contrast, SSO and security policy", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/settings?tab=branding");
    await page.getByLabel("主色", { exact: true }).fill("#fde047");
    await expect(page.getByText("浅色模式下将使用默认强调色")).toBeVisible();
    await page.getByLabel("主色", { exact: true }).fill("#7c3aed");
    await expect(page.getByText(/将使用默认强调色/)).toHaveCount(0);
    await page.getByRole("button", { name: "保存" }).click();
    await expect
      .poll(() => state.writes.find((w) => w.key === "PUT /tenants/acme/branding")?.body)
      .toEqual({ primary_color: "#7c3aed" });

    await page.getByRole("tab", { name: "单点登录" }).click();
    await page.getByLabel("Issuer").fill("https://login.example.com");
    await page.getByLabel("Client ID").fill("opengent");
    await page.getByLabel("Client Secret").fill("s3cret");
    await page
      .getByTestId("sso-role-mappings-section")
      .getByRole("button", { name: "角色映射" })
      .click();
    await page.getByRole("button", { name: "添加映射" }).click();
    await page.getByLabel("第 1 条的组").fill("platform-admins");
    await page.getByRole("button", { name: "保存" }).click();
    await expect
      .poll(() => state.writes.find((w) => w.key === "PUT /tenants/acme/sso")?.body)
      .toMatchObject({
        issuer: "https://login.example.com",
        protocol: "oidc",
        role_mappings: [{ group: "platform-admins", role: "member" }],
      });

    await page.getByRole("combobox", { name: "身份提供方" }).click();
    await page.getByRole("option", { name: "飞书" }).click();
    await expect(page.getByLabel("Issuer")).toHaveCount(0);
    await expect(page.getByTestId("sso-role-mappings-section")).toHaveCount(0);
    await expect(page.getByRole("button", { name: "添加映射" })).toHaveCount(0);
    await page.getByLabel("App ID").fill("cli_a1");
    await page.getByLabel("限定组织").fill("tk_acme");
    await expect(page.getByRole("button", { name: "保存" })).toBeDisabled();
    await page.getByLabel("App Secret").fill("feishu-s3cret");
    await page.getByRole("button", { name: "保存" }).click();
    await expect
      .poll(() => state.writes.filter((w) => w.key === "PUT /tenants/acme/sso").at(-1)?.body)
      .toMatchObject({
        protocol: "feishu",
        client_id: "cli_a1",
        org_id: "tk_acme",
        role_mappings: [],
      });
    await expect(page.getByRole("button", { name: "保存" })).toBeDisabled();

    await page.getByRole("tab", { name: "安全策略" }).click();
    await page.getByRole("button", { name: "gvisor" }).click();
    await page.getByRole("button", { name: "保存" }).click();
    await expect(page.getByText("请先修改或删除这些规格：standard-2c4g")).toBeVisible();
  });

  test("agent versions are listed read-only", async ({ page }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/agents");
    await page.getByRole("button", { name: "Claude Code 版本" }).click();
    const sheet = page.getByRole("dialog");
    await expect(sheet.getByText("stable：2.1.40，beta：—")).toBeVisible();
    await expect(sheet.getByRole("row", { name: /2\.1\.10/ })).toContainText("已拉黑");
  });
});

test.describe("project tabs", () => {
  test("project admins edit only their lifecycle fields and submit egress requests", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "projectAdmin" });
    await page.goto("./t/acme/projects/prj_web?tab=environment");
    await expect(page.getByText("存活时间（分钟）").first()).toBeVisible();
    await expect(page.getByText("删除宽限期（小时）")).toHaveCount(0);

    await page.getByRole("button", { name: "申请放行" }).click();
    const dialog = page.getByRole("dialog");
    await dialog.getByLabel("目标").fill("pypi.internal.example.com");
    await expect(dialog.getByRole("button", { name: "提交申请" })).toBeDisabled();
    await dialog.getByLabel("到期时间").fill("2026-10-20T09:30");
    await dialog.getByLabel("理由").fill("内部 Python 镜像");
    await dialog.getByRole("button", { name: "提交申请" }).click();
    await expect
      .poll(() => state.requests.at(-1))
      .toMatchObject({
        project_id: "prj_web",
        domain: "pypi.internal.example.com",
        expires_at: "2026-10-20T01:30:00.000Z",
      });
  });

  test("project secrets and quota tabs", async ({ page }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/projects/prj_web?tab=quota");
    await expect(page.getByRole("term").filter({ hasText: "同时运行" })).toBeVisible();
    await expect(page.getByLabel("同时运行")).toBeVisible();
    await page.getByRole("tab", { name: "能力与密钥" }).click();
    await page.getByRole("button", { name: "新建密钥" }).first().click();
    const dialog = page.getByRole("dialog");
    await expect(dialog.getByRole("button", { name: "API Key" })).toHaveCount(0);
    await dialog.getByLabel("名称").fill("npm");
    await dialog.getByLabel("环境变量名").fill("NPM_TOKEN");
    await dialog.getByLabel("值").fill("npm_0000aaaa");
    await dialog.getByRole("button", { name: "保存" }).click();
    await expect(page.getByRole("row", { name: /npm/ }).getByText("****aaaa")).toBeVisible();
  });
});
