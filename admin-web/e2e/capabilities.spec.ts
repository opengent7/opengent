import { expect, test } from "@playwright/test";

import { mockApi } from "./mockApi";

const ZIP = new URL("./fixtures/empty.zip", import.meta.url).pathname;

test.describe("skills, MCP and plugins", () => {
  test("creates a skill and uploads its zip package", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/capabilities");
    await page.getByRole("button", { name: "新建 Skill" }).first().click();
    const dialog = page.getByRole("dialog");
    await dialog.getByRole("tab", { name: "手动新建" }).click();
    await dialog.getByLabel("名称").fill("code-review");
    await dialog.getByRole("checkbox", { name: "Claude Code" }).click();
    await dialog.getByRole("button", { name: "保存" }).click();

    await expect(page.getByRole("row", { name: /code-review/ }).getByText("v1")).toBeVisible();
    await page.getByLabel("code-review 的操作").click();
    await page.getByRole("menuitem", { name: "上传新版本" }).click();
    const versionDialog = page.getByRole("dialog");
    await expect(versionDialog.getByText("上传 code-review 的新版本")).toBeVisible();
    await versionDialog.getByLabel("选择 zip 文件").setInputFiles(ZIP);
    await versionDialog.getByRole("button", { name: "上传", exact: true }).click();
    await expect(page.getByRole("row", { name: /code-review/ }).getByText("v2")).toBeVisible();
    expect(state.uploads[0]).toMatchObject({
      path: "/skills/skl_code-review/versions",
      contentType: "application/zip",
    });

    await page.getByLabel("code-review 的下发方式").click();
    await page.getByRole("option", { name: "可选" }).click();
    await expect.poll(() => state.skills[0]?.mode).toBe("optional");
  });

  test("a remote MCP server asks to confirm its domain", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    state.secrets.push({
      id: "sec_jira",
      scope: "tenant",
      name: "jira-token",
      type: "env",
      env_name: "JIRA_TOKEN",
      file_name: "",
      description: "",
      allowed_project_ids: [],
      last4: "1234",
      created_by: "usr_1",
      created_at: "",
      updated_at: "",
    });
    await page.goto("./t/acme/capabilities?tab=mcp");
    await page.getByRole("button", { name: "新建 MCP Server" }).first().click();
    const dialog = page.getByRole("dialog");
    await dialog.getByLabel("名称").fill("t3-code-direct");
    await expect(dialog.getByText(/T3.*48.*t3-code-direct/)).toBeVisible();
    await dialog.getByLabel("名称").fill("jira");
    await expect(dialog.getByText(/T3.*48.*t3-code-direct/)).toHaveCount(0);
    await dialog.getByRole("button", { name: "远程" }).click();
    await dialog.getByRole("button", { name: "实例直连" }).click();
    await dialog.getByLabel("地址").fill("https://jira.example.com/mcp");
    await dialog.getByRole("button", { name: "添加" }).click();
    await dialog.getByLabel("请求头第 1 行的名称").fill("Authorization");
    await dialog.getByLabel("请求头第 1 行的来源").click();
    await page.getByRole("option", { name: "密钥：jira-token" }).click();
    await dialog.getByLabel("请求头第 1 行的前缀").fill("Bearer ");
    await dialog.getByRole("button", { name: "保存" }).click();

    await expect(page.getByText("jira 的远程域名")).toBeVisible();
    expect(state.writes.find((w) => w.key === "POST /mcp-servers")?.body).toMatchObject({
      remote: { headers: [{ name: "Authorization", secret_id: "sec_jira", prefix: "Bearer " }] },
    });
    await page.getByRole("button", { name: "确认放行 1 个" }).click();
    await expect(page.getByRole("row", { name: /jira/ }).getByText(/未放行/)).toHaveCount(0);
  });

  test("gateway-proxied remote MCP skips egress prompt, runs connectivity test, and shows metadata audit", async ({
    page,
  }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    state.secrets.push({
      id: "sec_linear",
      scope: "tenant",
      name: "linear-key",
      type: "env",
      env_name: "LINEAR_KEY",
      file_name: "",
      description: "",
      allowed_project_ids: [],
      last4: "9876",
      created_by: "usr_1",
      created_at: "",
      updated_at: "",
    });
    state.mcpProxyRequests.push({
      id: "mrq_1",
      project_id: "prj_web",
      user_id: "usr_1",
      instance_id: "ins_demo1",
      mcp_server_id: "mcp_linear",
      mcp_server_name: "linear",
      transport: "streamable_http",
      method: "POST",
      status: "ok",
      status_code: 200,
      latency_ms: 68,
      bytes_in: 256,
      bytes_out: 1024,
      occurred_at: "2026-12-06T08:00:00Z",
    });

    await page.goto("./t/acme/capabilities?tab=mcp");
    await page.getByRole("button", { name: "新建 MCP Server" }).first().click();
    const dialog = page.getByRole("dialog");
    await dialog.getByLabel("名称").fill("linear");
    await dialog.getByRole("button", { name: "远程" }).click();
    await dialog.getByLabel("地址").fill("https://mcp.linear.app/mcp");
    await dialog.getByRole("button", { name: "Gateway 代理（推荐）" }).click();
    await dialog.getByRole("button", { name: "添加" }).click();
    await dialog.getByLabel("请求头第 1 行的名称").fill("Authorization");
    await dialog.getByLabel("请求头第 1 行的来源").click();
    await page.getByRole("option", { name: "密钥：linear-key" }).click();
    await dialog.getByLabel("请求头第 1 行的前缀").fill("Bearer ");
    await dialog.getByRole("button", { name: "保存" }).click();

    await expect(page.getByText("linear 的远程域名")).toHaveCount(0);
    const row = page.getByRole("row", { name: /linear/ });
    await expect(row.getByText("Gateway 代理")).toBeVisible();
    expect(state.writes.find((w) => w.key === "POST /mcp-proxy/servers")?.body).toMatchObject({
      remote: {
        url: "https://mcp.linear.app/mcp",
        headers: [{ name: "Authorization", secret_id: "sec_linear", prefix: "Bearer " }],
      },
    });

    await row.getByLabel("linear 的操作").click();
    await page.getByRole("menuitem", { name: "测试连通性" }).click();
    await expect(page.getByText("Gateway 可访问 linear（42 ms）")).toBeVisible();

    await row.getByLabel("linear 的操作").click();
    await page.getByRole("menuitem", { name: "代理审计" }).click();
    const sheet = page.getByRole("dialog");
    await expect(sheet.getByText("linear 的代理请求审计")).toBeVisible();
    await expect(sheet.getByText("ins_demo1")).toBeVisible();
    await expect(sheet.getByText("68 ms")).toBeVisible();
  });

  test("plugins are reviewed before they are published", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    state.secrets.push({
      id: "sec_jira",
      scope: "tenant",
      name: "jira-token",
      type: "env",
      env_name: "JIRA_TOKEN",
      file_name: "",
      description: "",
      allowed_project_ids: [],
      last4: "1234",
      created_by: "usr_1",
      created_at: "",
      updated_at: "",
    });
    await page.goto("./t/acme/capabilities?tab=plugins");
    await page.getByRole("button", { name: "新建插件" }).first().click();
    const dialog = page.getByRole("dialog");
    await dialog.getByLabel("名称").fill("jira");
    await dialog.getByRole("button", { name: "创建" }).click();
    await dialog.getByRole("tab", { name: "Git 仓库" }).click();
    await dialog.getByLabel("仓库地址").fill("https://github.com/acme/plugins.git");
    await dialog.getByLabel("插件名（市场仓库）").fill("jira");
    await dialog.getByRole("button", { name: "上传", exact: true }).click();

    await expect(dialog.getByText("审查 jira v1")).toBeVisible();
    await expect(dialog.getByText(/插件带有钩子/)).toBeVisible();
    await expect(dialog.getByText("./hooks/log.sh")).toBeVisible();
    await expect(
      dialog.getByRole("button", { name: "还有 1 个环境变量未选择密钥" }),
    ).toBeDisabled();
    await dialog.getByLabel("JIRA_TOKEN 使用的密钥").click();
    await page.getByRole("option", { name: "jira-token" }).click();
    await dialog.getByRole("button", { name: "确认并发布" }).click();
    await expect(page.getByRole("row", { name: /jira/ }).getByText("v1")).toBeVisible();
    expect(state.writes.find((w) => w.key.endsWith(":approve"))?.body).toEqual({
      allow_domains: ["jira.example.com"],
    });
    expect(state.plugins[0]?.secret_refs).toEqual([
      { env_name: "JIRA_TOKEN", secret_id: "sec_jira" },
    ]);
  });

  test("projects override the delivery of tenant entries", async ({ page }) => {
    const state = await mockApi(page, { persona: "projectAdmin" });
    state.skills.push({
      id: "skl_review",
      scope: "tenant",
      name: "review",
      description: "",
      applicable_agents: [],
      status: "active",
      mode: "default",
      current_version: 1,
    });
    await page.goto("./t/acme/projects/prj_web?tab=capabilities");
    await page.getByLabel("review 的下发方式").click();
    await page.getByRole("option", { name: "本项目停用" }).click();
    await expect
      .poll(() => state.assignments.at(-1))
      .toEqual({
        capability_type: "skill",
        capability_id: "skl_review",
        mode: "disabled",
        project_id: "prj_web",
      });
  });

  test("pure tenant auditor reads MCP proxy audit from the tenant audit page", async ({ page }) => {
    const state = await mockApi(page, { persona: "auditor" });
    state.mcpProxyRequests.push({
      id: "mrq_auditor_1",
      project_id: "prj_web",
      user_id: "usr_2",
      instance_id: "ins_auditor_view",
      mcp_server_id: "mcp_linear",
      mcp_server_name: "linear",
      transport: "streamable_http",
      method: "POST",
      status: "ok",
      status_code: 200,
      latency_ms: 51,
      bytes_in: 128,
      bytes_out: 512,
      occurred_at: "2026-12-06T01:00:00Z",
    });
    await page.goto("./t/acme/audit");
    await page.getByRole("tab", { name: "MCP 代理审计" }).click();
    await expect(page.getByText("ins_auditor_view")).toBeVisible();
    await expect(page.getByText("linear", { exact: true })).toBeVisible();
    await expect(page.getByText("51 ms")).toBeVisible();
  });
});
