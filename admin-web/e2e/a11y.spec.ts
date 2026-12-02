import AxeBuilder from "@axe-core/playwright";
import { expect, type Page, test } from "@playwright/test";

import { mockApi, type Persona } from "./mockApi";
import { mockModelGateway, nativeProvider } from "./mockModelGateway";

// AGENTS.md §4.3 要求对比度与可访问性达到 WCAG AA。lint 的 jsx-a11y 只能检查写法，这里用 axe 检查渲染结果：
// 对比度、控件的可访问名称、ARIA 属性与关系。每个页面在浅色与深色下各检查一次，两套令牌的对比度互相独立。
const WCAG_AA = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"];

// ready：页面渲染完成的标志，默认是页面标题（PageHeader 的 h1）；登录页没有 PageHeader。
// modelGateway：模型网关的接口不在 mockApi 里，要另外挂 mockModelGateway，否则检查到的是加载失败的提示。
const PAGES: {
  name: string;
  persona: Persona;
  path: string;
  loggedIn?: boolean;
  ready?: string;
  modelGateway?: boolean;
}[] = [
  {
    name: "login",
    persona: "tenantAdmin",
    path: "./login",
    loggedIn: false,
    ready: "登录 OpenGent 管理控制台",
  },
  { name: "dashboard", persona: "tenantAdmin", path: "./t/acme" },
  { name: "projects", persona: "tenantAdmin", path: "./t/acme/projects" },
  { name: "project detail", persona: "tenantAdmin", path: "./t/acme/projects/prj_web" },
  { name: "users", persona: "tenantAdmin", path: "./t/acme/users" },
  { name: "service accounts", persona: "tenantAdmin", path: "./t/acme/service-accounts" },
  { name: "targets", persona: "tenantAdmin", path: "./t/acme/targets" },
  { name: "target detail", persona: "tenantAdmin", path: "./t/acme/targets/tgt_main" },
  { name: "instances", persona: "tenantAdmin", path: "./t/acme/instances" },
  { name: "instance detail", persona: "tenantAdmin", path: "./t/acme/instances/ins_bob-dev" },
  { name: "egress policy", persona: "tenantAdmin", path: "./t/acme/config/egress" },
  {
    name: "model gateway",
    persona: "tenantAdmin",
    path: "./t/acme/config/model-gateway",
    modelGateway: true,
    ready: "Anthropic 自有",
  },
  { name: "usage", persona: "tenantAdmin", path: "./t/acme/usage" },
  { name: "audit log", persona: "tenantAdmin", path: "./t/acme/audit" },
  { name: "tenant settings", persona: "tenantAdmin", path: "./t/acme/settings" },
  { name: "platform overview", persona: "superAdmin", path: "./platform" },
  { name: "platform tenants", persona: "superAdmin", path: "./platform/tenants" },
  { name: "platform settings", persona: "superAdmin", path: "./platform/settings" },
];

// 用户菜单按钮上的姓名缩写是头像图案（相当于头像图片），不是按钮的文字标签；按钮名称是“用户菜单”。axe 把缩写当作
// 可见标签并要求它出现在可访问名称里（WCAG 2.5.3），这里不适用。
const INITIALS_AVATAR = "[data-slot=avatar-fallback]";

async function violations(page: Page): Promise<string[]> {
  const result = await new AxeBuilder({ page }).withTags(WCAG_AA).analyze();
  const found: string[] = [];
  for (const v of result.violations) {
    for (const n of v.nodes) {
      const target = n.target.join(" ");
      if (
        v.id === "label-content-name-mismatch" &&
        (await page.locator(target).locator(INITIALS_AVATAR).count()) > 0
      ) {
        continue;
      }
      found.push(`${v.id}: ${target} — ${n.failureSummary ?? v.help}`);
    }
  }
  return found;
}

for (const mode of ["light", "dark"] as const) {
  test.describe(`WCAG AA (${mode})`, () => {
    for (const { name, persona, path, loggedIn, ready, modelGateway } of PAGES) {
      test(name, async ({ page }) => {
        await page.addInitScript(
          (mode) => localStorage.setItem("opengent:theme", JSON.stringify({ mode, color: "zinc" })),
          mode,
        );
        await mockApi(page, { persona, loggedIn });
        if (modelGateway) {
          const gateway = await mockModelGateway(page, { persona });
          gateway.providers.push(nativeProvider());
        }
        await page.goto(path);
        await expect(
          ready ? page.getByText(ready) : page.getByRole("heading", { level: 1 }),
        ).toBeVisible();
        // 等数据加载完再检查：骨架屏不是页面的最终内容。
        await expect(page.locator("[data-slot=skeleton]")).toHaveCount(0);
        // 接口没有被 mock 时页面只剩加载失败的提示，检查会在几乎空白的页面上通过。
        await expect(page.getByText("加载失败", { exact: true })).toHaveCount(0);
        expect(await violations(page)).toEqual([]);
      });
    }
  });
}
