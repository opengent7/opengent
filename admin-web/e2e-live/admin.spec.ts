import { readFileSync } from "node:fs";

import { expect, test, type Page } from "@playwright/test";

/** ogctl e2e-m1a prepare 写入的状态（含测试账号的密码，只在测试环境中存在）。 */
type E2EState = {
  super_email: string;
  super_password: string;
  tenant: string;
  admin_email: string;
  admin_password: string;
};

const statePath = process.env.OPENGENT_E2E_STATE;
const state = statePath ? (JSON.parse(readFileSync(statePath, "utf8")) as E2EState) : undefined;
test.skip(!state, "OPENGENT_E2E_STATE is not set");

/** 收集页面问题：CSP 违规、未捕获异常、控制面 5xx。 */
function watch(page: Page): string[] {
  const problems: string[] = [];
  page.on("console", (m) => {
    if (m.type() === "error" && m.text().includes("Content Security Policy"))
      problems.push(m.text());
  });
  page.on("pageerror", (e) => problems.push(`page error: ${e.message}`));
  page.on("response", (r) => {
    if (r.url().includes("/api/v1/") && r.status() >= 500)
      problems.push(`${r.status()} ${r.url()}`);
  });
  return problems;
}

async function login(page: Page, email: string, password: string) {
  await page.goto("./login");
  await page.locator("#login-email").fill(email);
  await page.locator("#login-password").fill(password);
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await expect(page).not.toHaveURL(/\/login/);
}

/** 依次打开页面：每页都渲染出标题，且没有错误提示。 */
async function visit(page: Page, paths: string[]) {
  for (const path of paths) {
    await page.goto(`./${path}`);
    await expect(page.locator("h1").first(), path).toBeVisible();
    await expect(page.locator("[data-api-error]"), path).toHaveCount(0);
  }
}

test("tenant admin walks through the tenant area", async ({ page }) => {
  const problems = watch(page);
  await login(page, state!.admin_email, state!.admin_password);
  const t = `t/${state!.tenant}`;
  await visit(page, [
    t,
    `${t}/projects`,
    `${t}/users`,
    `${t}/targets`,
    `${t}/nodes`,
    `${t}/instances`,
    `${t}/config/instance-classes`,
    `${t}/config/lifecycle`,
    `${t}/config/quotas`,
    `${t}/config/model-providers`,
    `${t}/config/egress`,
    `${t}/capabilities`,
    `${t}/agents`,
    `${t}/audit`,
    `${t}/settings`,
  ]);
  // 列表中有 prepare 创建的项目与机器。
  await page.goto(`./${t}/projects`);
  await expect(page.getByRole("link", { name: "Payments" })).toBeVisible();
  await page.goto(`./${t}/targets`);
  await expect(page.getByRole("link", { name: "local-docker" })).toBeVisible();
  expect(problems).toEqual([]);
});

test("super admin walks through the platform area", async ({ page }) => {
  const problems = watch(page);
  await login(page, state!.super_email, state!.super_password);
  await visit(page, [
    "platform",
    "platform/tenants",
    "platform/projects",
    "platform/users",
    "platform/plans",
    "platform/agents",
    "platform/runtimes",
    "platform/audit",
    "platform/settings",
  ]);
  await page.goto("./platform/tenants");
  await expect(page.getByRole("row", { name: new RegExp(state!.tenant) })).toBeVisible();
  expect(problems).toEqual([]);
});
