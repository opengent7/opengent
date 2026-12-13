import AxeBuilder from "@axe-core/playwright";
import { expect, type Page, test } from "@playwright/test";

import { mockAgentEval } from "./mockAgentEval";
import { mockApi, type Persona } from "./mockApi";
import { mockModelGateway, nativeProvider } from "./mockModelGateway";

const WCAG_AA = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"];

const PAGES: {
  name: string;
  persona: Persona;
  path: string;
  loggedIn?: boolean;
  ready?: string;
  modelGateway?: boolean;
  agentEval?: boolean;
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
  {
    name: "agent eval",
    persona: "tenantAdmin",
    path: "./t/acme/eval",
    agentEval: true,
  },
  { name: "usage", persona: "tenantAdmin", path: "./t/acme/usage" },
  { name: "audit log", persona: "tenantAdmin", path: "./t/acme/audit" },
  { name: "tenant settings", persona: "tenantAdmin", path: "./t/acme/settings" },
  { name: "platform overview", persona: "superAdmin", path: "./platform" },
  { name: "platform tenants", persona: "superAdmin", path: "./platform/tenants" },
  { name: "platform settings", persona: "superAdmin", path: "./platform/settings" },
  { name: "account sessions", persona: "tenantAdmin", path: "./account/sessions" },
];

// 排除头像缩写：axe 误判其为可见标签触发 WCAG 2.5.3，实际按钮名称为“用户菜单”。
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
    for (const { name, persona, path, loggedIn, ready, modelGateway, agentEval } of PAGES) {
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
        if (agentEval) {
          await mockAgentEval(page);
        }
        await page.goto(path);
        await expect(
          ready ? page.getByText(ready) : page.getByRole("heading", { level: 1 }),
        ).toBeVisible();
        await expect(page.locator("[data-slot=skeleton]")).toHaveCount(0);
        // 接口没有被 mock 时页面只剩加载失败的提示，检查会在几乎空白的页面上通过。
        await expect(page.getByText("加载失败", { exact: true })).toHaveCount(0);
        expect(await violations(page)).toEqual([]);
      });
    }
  });
}
