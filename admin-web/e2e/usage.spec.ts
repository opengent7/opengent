import { readFile } from "node:fs/promises";

import { expect, test } from "@playwright/test";

import { mockApi } from "./mockApi";

test("tenant admin sees hours and totals, changes filters, and downloads the same report", async ({
  page,
}) => {
  const state = await mockApi(page, { persona: "tenantAdmin" });
  await page.goto("./t/acme/usage?from=2026-09-20&to=2026-10-19&tz=Asia%2FShanghai");
  await expect(page.getByRole("heading", { name: "用量", exact: true })).toBeVisible();
  const web = page.getByRole("row", { name: /Web prj_web/ });
  await expect(web.getByRole("cell")).toHaveText(["Webprj_web", "1.5", "3", "6", "12.5", "2", "3"]);
  const totals = page.getByRole("region", { name: "用量合计" });
  await expect(totals.locator("[data-slot=card-content]")).toHaveText([
    "3.75",
    "7.5",
    "15",
    "20",
    "3",
    "5",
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
  expect(exported).toMatchObject({
    path: "/usage/report/export",
    tenant: "tnt_acme",
    authorization: "Bearer at",
  });
  expect(exported.params).toEqual(lastReport.params);
  expect(exported.params).toEqual({
    group_by: "member",
    from: "2026-10-01",
    to: "2026-10-18",
    tz: "Asia/Shanghai",
    project_id: "prj_web",
  });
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
    .toEqual({ group_by: "project", from: "2026-09-19", to: "2026-10-18", tz: "Pacific/Honolulu" });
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
  await expect(page.getByRole("tablist", { name: "用量类型" })).toHaveCount(0);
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
  ).toHaveText(["0", "0", "0", "0", "0", "0"]);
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
  ]);
});
