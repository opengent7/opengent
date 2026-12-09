import { readFile } from "node:fs/promises";

import { expect, test } from "@playwright/test";

import { mockApi } from "./mockApi";
import { mockModelGateway } from "./mockModelGateway";

test("tenant admin sees hours and totals, changes filters, and downloads the same report", async ({
  page,
}) => {
  const state = await mockApi(page, { persona: "tenantAdmin" });
  await page.goto("./t/acme/usage?from=2026-09-20&to=2026-10-19&tz=Asia%2FShanghai");
  await expect(page.getByRole("heading", { name: "用量", exact: true })).toBeVisible();
  const web = page.getByRole("row", { name: /Web prj_web/ });
  await expect(web.getByRole("cell")).toHaveText([
    "Webprj_web",
    "1.5",
    "3",
    "6",
    "12.5",
    "2",
    "3",
    "30",
    "4",
  ]);
  const totals = page.getByRole("region", { name: "用量合计" });
  await expect(totals.locator("[data-slot=card-content]")).toHaveText([
    "3.75",
    "7.5",
    "15",
    "20",
    "3",
    "5",
    "30",
    "4",
  ]);

  await page.getByRole("combobox", { name: "项目筛选" }).click();
  await page.getByRole("option", { name: "Web", exact: true }).click();
  await expect(page).toHaveURL(/project_id=prj_web/);
  await expect(page.getByRole("row", { name: /API prj_api/ })).toHaveCount(0);
  await expect(totals.locator("[data-slot=card-content]").first()).toHaveText("1.5");

  await page.getByLabel("开始日期", { exact: true }).fill("2026-10-01");
  await page.getByLabel("结束日期", { exact: true }).fill("2026-10-18");
  await page.getByRole("combobox", { name: "分组方式" }).click();
  await page.getByRole("option", { name: "成员", exact: true }).click();
  await expect(page).toHaveURL(/group_by=member/);
  await expect(page.getByRole("cell", { name: /Alice Zhang usr_1/ })).toBeVisible();
  await page.reload();
  await expect(page.getByRole("combobox", { name: "分组方式" })).toContainText("成员");
  await expect(page.getByLabel("开始日期", { exact: true })).toHaveValue("2026-10-01");
  await expect(page.getByLabel("结束日期", { exact: true })).toHaveValue("2026-10-18");
  await expect(page.getByRole("combobox", { name: "项目筛选" })).toContainText("Web");
  await expect(page.getByRole("cell", { name: /Alice Zhang usr_1/ })).toBeVisible();

  const downloaded = page.waitForEvent("download");
  await page.getByRole("button", { name: "导出 CSV" }).click();
  const download = await downloaded;
  expect(download.suggestedFilename()).toBe("usage-report.csv");
  expect(await readFile((await download.path())!, "utf8")).toContain(
    "usr_1,Alice Zhang,13500,27000,54000,20,5",
  );
  const lastReport = state.usageRequests.findLast((r) => r.path === "/usage/report")!;
  const exported = state.usageRequests.at(-1)!;
  const { page_size: _pageSize, ...reportFilters } = lastReport.params;
  expect(exported.params).toEqual(reportFilters);
  expect(exported).toMatchObject({
    path: "/usage/report/export",
    tenant: "tnt_acme",
    authorization: "Bearer at",
  });
  expect(exported.params).toEqual({
    group_by: "member",
    from: "2026-10-01",
    to: "2026-10-18",
    tz: "Asia/Shanghai",
    project_id: "prj_web",
  });
});

test("pages the report with the cursor in the URL while totals cover the whole range", async ({
  page,
}) => {
  const state = await mockApi(page, { persona: "tenantAdmin" });
  state.usagePageSize = 1;
  await page.goto("./t/acme/usage?from=2026-09-20&to=2026-10-19&tz=Asia%2FShanghai");
  const totals = page.getByRole("region", { name: "用量合计" });
  const firstTotal = totals.locator("[data-slot=card-content]").first();
  await expect(firstTotal).toHaveText("3.75");
  const body = page.locator("tbody");
  await expect(body.getByRole("row")).toHaveCount(1);
  const first = (await body.getByRole("row").first().textContent()) ?? "";
  await expect(page.getByRole("button", { name: "上一页" })).toBeDisabled();

  await page.getByRole("button", { name: "下一页" }).click();
  await expect(page).toHaveURL(/cursor=off_1/);
  await expect(body.getByRole("row")).toHaveCount(1);
  await expect(body.getByRole("row").first()).not.toHaveText(first);
  await expect(firstTotal).toHaveText("3.75");
  expect(state.usageRequests.at(-1)?.params).toMatchObject({
    page_size: "50",
    page_token: "off_1",
  });

  await page.getByRole("button", { name: "上一页" }).click();
  await expect(page).not.toHaveURL(/cursor=/);
  await expect(body.getByRole("row").first()).toHaveText(first);

  await page.getByRole("button", { name: "下一页" }).click();
  await expect(page).toHaveURL(/cursor=off_1/);
  await page.getByRole("combobox", { name: "分组方式" }).click();
  await page.getByRole("option", { name: "成员", exact: true }).click();
  await expect(page).toHaveURL(/group_by=member/);
  await expect(page).not.toHaveURL(/cursor=/);
});

test("defaults to the last 30 dates in the user's time zone", async ({ page }) => {
  const state = await mockApi(page, { persona: "tenantAdmin" });
  state.userTimezone = "Pacific/Honolulu";
  await page.clock.setFixedTime(new Date("2026-10-19T04:00:00Z"));
  await page.goto("./t/acme/usage");
  await expect(page.getByLabel("开始日期", { exact: true })).toHaveValue("2026-09-19");
  await expect(page.getByLabel("结束日期", { exact: true })).toHaveValue("2026-10-18");
  await expect
    .poll(() => state.usageRequests.at(-1)?.params)
    .toEqual({
      group_by: "project",
      from: "2026-09-19",
      to: "2026-10-18",
      tz: "Pacific/Honolulu",
      page_size: "50",
    });
  await expect(page).toHaveURL(/tz=Pacific%2FHonolulu/);
});

test("project admin can open usage and choose only managed projects", async ({ page }) => {
  const state = await mockApi(page, { persona: "projectAdmin" });
  await page.goto("./t/acme/projects");
  await page.getByRole("link", { name: "用量", exact: true }).click();
  await expect(page.getByRole("heading", { name: "用量", exact: true })).toBeVisible();
  await expect(page.getByRole("row", { name: /Web prj_web/ })).toBeVisible();
  await expect(page.getByRole("row", { name: /API prj_api/ })).toHaveCount(0);
  await expect(
    page.getByRole("region", { name: "用量合计" }).locator("[data-slot=card-content]").first(),
  ).toHaveText("1.5");
  await page.getByRole("combobox", { name: "项目筛选" }).click();
  await expect(page.getByRole("option")).toHaveText(["所管理的项目", "Web"]);
  await page.getByRole("option", { name: "Web", exact: true }).click();
  await expect.poll(() => state.usageRequests.at(-1)?.params.project_id).toBe("prj_web");
});

test("auditor opens only model usage and never requests the resource report", async ({ page }) => {
  const state = await mockApi(page, { persona: "auditor" });
  await page.goto("./t/acme/audit");
  await expect(page.getByRole("heading", { name: "审计日志", exact: true })).toBeVisible();
  await page.getByRole("link", { name: "用量", exact: true }).click();
  await expect(page.getByRole("heading", { name: "模型用量", exact: true })).toBeVisible();
  await expect(page.getByRole("tab", { name: "资源用量" })).toHaveCount(0);
  await expect(page.getByRole("tab", { name: "模型用量" })).toBeVisible();
  await expect(page.getByRole("tab", { name: "请求明细" })).toBeVisible();
  expect(state.usageRequests).toEqual([]);
});

test("shows loading skeletons and an empty report", async ({ page }) => {
  const state = await mockApi(page, { persona: "tenantAdmin" });
  state.usageReports.project = [];
  let release!: () => void;
  const ready = new Promise<void>((resolve) => {
    release = resolve;
  });
  await page.route("**/api/v1/usage/report?**", async (route) => {
    await ready;
    await route.fallback();
  });
  await page.goto("./t/acme/usage");
  await expect(page.locator("main [aria-busy=true]")).toBeVisible();
  release();
  await expect(page.getByText("暂无用量记录", { exact: true })).toBeVisible();
  await expect(
    page.getByRole("region", { name: "用量合计" }).locator("[data-slot=card-content]"),
  ).toHaveText(["0", "0", "0", "0", "0", "0", "0", "0"]);
});

test("shows report errors with retry and export errors without a download", async ({ page }) => {
  await mockApi(page, { persona: "tenantAdmin" });
  await page.route("**/api/v1/usage/report**", (route) =>
    route.fulfill({
      status: 403,
      json: { error: { code: "PERMISSION_DENIED", message: "forbidden", request_id: "req_usage" } },
      headers: { "X-Request-ID": "req_usage" },
    }),
  );
  await page.goto("./t/acme/usage");
  await expect(page.getByRole("button", { name: "重试", exact: true })).toBeVisible();
  await expect(page.getByText(/req_usage/)).toBeVisible();
  await page.getByRole("button", { name: "导出 CSV" }).click();
  await expect(page.getByText("导出失败", { exact: true })).toBeVisible();
});

test("rejects reversed dates and ranges over 366 days before querying or exporting", async ({
  page,
}) => {
  const state = await mockApi(page, { persona: "tenantAdmin" });
  await page.goto("./t/acme/usage?from=2026-10-19&to=2026-10-18");
  await expect(page.getByRole("alert")).toContainText("范围不能超过 366 天");
  await expect(page.getByRole("button", { name: "导出 CSV" })).toBeDisabled();
  expect(state.usageRequests).toEqual([]);
  await page.getByLabel("开始日期", { exact: true }).fill("2024-01-01");
  await expect(page.getByRole("button", { name: "导出 CSV" })).toBeDisabled();
  expect(state.usageRequests).toEqual([]);
});

test("export refreshes authentication and honors a UTF-8 download filename", async ({ page }) => {
  await mockApi(page, { persona: "tenantAdmin" });
  let exports = 0;
  await page.route("**/api/v1/usage/report/export?**", async (route) => {
    exports++;
    await route.fulfill(
      exports === 1
        ? { status: 401, json: { error: { code: "UNAUTHENTICATED" } } }
        : {
            status: 200,
            contentType: "text/csv",
            headers: {
              "Content-Disposition":
                "attachment; filename=fallback.csv; filename*=UTF-8''%E7%94%A8%E9%87%8F.csv",
            },
            body: "key,label\r\nprj_web,Web\r\n",
          },
    );
  });
  await page.goto("./t/acme/usage");
  await expect(page.getByRole("row", { name: /Web prj_web/ })).toBeVisible();
  const downloaded = page.waitForEvent("download");
  await page.getByRole("button", { name: "导出 CSV" }).click();
  expect((await downloaded).suggestedFilename()).toBe("用量.csv");
  expect(exports).toBe(2);
});

test("usage page is translated in English", async ({ page }) => {
  await mockApi(page, { persona: "tenantAdmin" });
  await page.addInitScript(() => localStorage.setItem("opengent:locale", "en-US"));
  await page.goto("./t/acme/usage");
  await expect(page.getByRole("heading", { name: "Usage", exact: true })).toBeVisible();
  await expect(page.getByRole("button", { name: "Export CSV" })).toBeVisible();
  await expect(page.getByRole("region", { name: "Usage totals" })).toBeVisible();
  await page.getByRole("combobox", { name: "Group by" }).click();
  await expect(page.getByRole("option")).toHaveText([
    "Project",
    "Member",
    "Instance",
    "Machine",
    "Instance class",
    "Machine ownership",
    "Custom image",
  ]);
});

test("tenant admin opens the LLM request log, filters it and pages with the cursor in the URL", async ({
  page,
}) => {
  await mockApi(page, { persona: "tenantAdmin" });
  const gw = await mockModelGateway(page, { persona: "tenantAdmin" });
  await page.goto("./t/acme/usage?view=llm&from=2026-10-22&to=2026-10-23&tz=Asia%2FShanghai");
  await page.getByRole("tab", { name: "请求明细" }).click();
  await expect(page).toHaveURL(/llm_view=requests/);
  await expect(page.getByRole("button", { name: "导出 CSV" })).toHaveCount(0);
  const alice = page.getByRole("row", { name: /Alice Zhang/ });
  await expect(alice.getByRole("cell")).toHaveText([
    "Web",
    "Alice Zhang <alice@example.com>",
    "2026/10/23 10:15:04",
    "Claude Code",
    "sonnet实际：claude-sonnet-4-5",
    "1,200",
    "640",
    "48,000",
    /US\$0\.0276|\$0\.0276/,
    "71.1 tokens/s",
    /820/,
    /9\.82/,
    "成功",
  ]);
  await expect
    .poll(() => gw.llmRequests.find((r) => r.path === "/usage/llm/requests")?.params)
    .toEqual({ from: "2026-10-22", to: "2026-10-23", tz: "Asia/Shanghai", page_size: "50" });

  await page.getByRole("button", { name: "下一页" }).click();
  await expect(page).toHaveURL(/req_cursor=req_p2/);
  const bob = page.getByRole("row", { name: /Bob Li/ });
  await expect(bob.getByText("上游错误 · 502")).toBeVisible();
  await expect(bob.getByRole("cell", { name: "—" })).toHaveCount(6);

  await page.getByRole("combobox", { name: "状态筛选" }).click();
  await page.getByRole("option", { name: "失败" }).click();
  await expect(page).toHaveURL(/llm_status=failed/);
  await expect(page).not.toHaveURL(/req_cursor=/);
  await expect(page.getByRole("row", { name: /Alice Zhang/ })).toHaveCount(0);
  await expect(page.getByRole("row", { name: /Bob Li/ })).toBeVisible();
  for (const body of gw.responses) {
    expect(body).not.toContain("mga_");
  }
});
