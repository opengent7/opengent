import { expect, type Page, test } from "@playwright/test";

import { mockApi } from "./mockApi";
import { catalogEntry, mockModelGateway, nativeProvider } from "./mockModelGateway";

const UPSTREAM_KEY = "sk-ant-api03-PLAINTEXT-never-shown-9f3c";
const INFERENCE_KEY = "cpa-inference-PLAINTEXT-k7q2";

/** 凭据明文不出现在页面文本与任何输入框的值中。 */
async function expectNoPlaintext(page: Page, secret: string) {
  await expect(page.locator("body")).not.toContainText(secret);
  const values = await page
    .locator("input")
    .evaluateAll((els) => els.map((el) => (el as HTMLInputElement).value));
  expect(values).not.toContain(secret);
}

test.describe("model gateway administration", () => {
  test("creates a native provider, an API-key account that is never shown again, and a priced catalog entry", async ({
    page,
  }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    const gw = await mockModelGateway(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/config/model-gateway");
    await expect(page.getByText("还没有供应商配置或外部连接", { exact: true })).toBeVisible();

    await page.getByRole("button", { name: "添加供应商或连接" }).click();
    const dialog = page.getByRole("dialog");
    await expect(dialog.getByRole("combobox", { name: "类型" })).toContainText("OpenGent 内置");
    await dialog.getByLabel("名称").fill("Anthropic 自有");
    await expect(dialog.getByRole("combobox", { name: "上游供应商" })).toContainText("Anthropic");
    await dialog.getByRole("button", { name: "保存" }).click();
    await expect(page).toHaveURL(/\/config\/model-gateway\/mgw_\d+$/);
    await expect(page.getByRole("heading", { name: "Anthropic 自有" })).toBeVisible();
    expect(gw.writes.find((w) => w.key === "POST /model-gateway/providers")?.body).toMatchObject({
      plugin_key: "opengent",
      name: "Anthropic 自有",
      upstream_provider: "anthropic",
    });

    // 账户：API Key 只写不读，保存后只显示末 4 位。
    await page.getByRole("button", { name: "添加账户" }).click();
    const account = page.getByRole("dialog");
    await account.getByLabel("名称").fill("主账户");
    await account.getByLabel("API Key").fill(UPSTREAM_KEY);
    await account.getByRole("button", { name: "保存" }).click();
    await expect(page.getByText("已保存，凭据末 4 位为 9f3c")).toBeVisible();
    const row = page.getByRole("row", { name: /主账户/ });
    await expect(row).toContainText("••••9f3c");
    await expect(row).toContainText("API Key");
    expect(gw.writes.find((w) => w.key.endsWith("/accounts"))?.body.api_key).toBe(UPSTREAM_KEY);
    expect(gw.responses.some((r) => r.includes(UPSTREAM_KEY))).toBe(false);
    await expectNoPlaintext(page, UPSTREAM_KEY);

    // 轮换对话框不回显旧 Key，只提示末 4 位。
    await row.getByRole("button", { name: "轮换 Key" }).click();
    const rotate = page.getByRole("dialog");
    await expect(rotate.getByLabel("API Key")).toHaveValue("");
    await expect(rotate.getByLabel("API Key")).toHaveAttribute("placeholder", /9f3c/);
    await rotate.getByRole("button", { name: "取消" }).click();
    await page.reload();
    await expect(page.getByRole("row", { name: /主账户/ })).toContainText("••••9f3c");
    await expectNoPlaintext(page, UPSTREAM_KEY);

    // 模型目录：带价格的条目。
    await page.getByRole("tab", { name: "模型目录" }).click();
    await page.getByRole("button", { name: "添加模型" }).first().click();
    const model = page.getByRole("dialog");
    await model.getByLabel("后端模型").fill("claude-sonnet-4-5");
    await model.getByLabel("对外模型名").fill("sonnet");
    await expect(model.getByRole("checkbox", { name: "Anthropic Messages" })).toBeChecked();
    await model.getByRole("switch", { name: "设置价格" }).click();
    await expect(model.getByLabel("币种")).toHaveValue("USD");
    await model.getByLabel("输入", { exact: true }).fill("3");
    await model.getByLabel("输出", { exact: true }).fill("15");
    await model.getByLabel("缓存读").fill("0.3");
    await model.getByRole("button", { name: "保存" }).click();
    await expect(page.getByRole("row", { name: /sonnet/ })).toContainText("claude-sonnet-4-5");
    expect(gw.writes.find((w) => w.key.endsWith("/models"))?.body).toMatchObject({
      backend_model: "claude-sonnet-4-5",
      model_slug: "sonnet",
      protocols: ["anthropic"],
      price: {
        currency: "USD",
        input_per_mtok: "3",
        output_per_mtok: "15",
        cache_read_per_mtok: "0.3",
      },
    });
    await page
      .getByRole("row", { name: /sonnet/ })
      .getByRole("button", { name: "编辑" })
      .click();
    await expect(page.getByRole("dialog").getByLabel("输出", { exact: true })).toHaveValue("15");
  });

  test("adds an external connection, builds a mixed route group, publishes and shows the revision", async ({
    page,
  }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    const gw = await mockModelGateway(page, { persona: "tenantAdmin" });
    gw.providers.push(nativeProvider());
    gw.models.mgw_native = [catalogEntry({ provider_id: "mgw_native" })];

    // 外部连接（CLIProxyAPI）：推理凭据同样只显示末 4 位，账户由外部平台管理。
    await page.goto("./t/acme/config/model-gateway");
    await page.getByRole("button", { name: "添加供应商或连接" }).click();
    const dialog = page.getByRole("dialog");
    await dialog.getByRole("combobox", { name: "类型" }).click();
    await page.getByRole("option", { name: "CLIProxyAPI" }).click();
    await dialog.getByLabel("名称").fill("CLIProxy 备用");
    await dialog.getByLabel("推理地址").fill("https://cpa.example.com");
    await dialog.getByLabel("推理凭据").fill(INFERENCE_KEY);
    await dialog.getByRole("button", { name: "保存" }).click();
    await expect(page.getByRole("heading", { name: "CLIProxy 备用" })).toBeVisible();
    await expect(page.getByText("外部连接", { exact: true })).toBeVisible();
    await expect(page.getByText("••••k7q2")).toBeVisible();
    await expect(page.getByRole("button", { name: "添加账户" })).toHaveCount(0);
    await expect(page.getByText(/外部连接的账户从外部平台同步/).first()).toBeVisible();
    await expectNoPlaintext(page, INFERENCE_KEY);
    expect(gw.responses.some((r) => r.includes(INFERENCE_KEY))).toBe(false);

    await page.getByRole("tab", { name: "模型目录" }).click();
    await page.getByRole("button", { name: "添加模型" }).first().click();
    const model = page.getByRole("dialog");
    await model.getByLabel("后端模型").fill("claude-sonnet-4-5-cpa");
    await model.getByLabel("对外模型名").fill("sonnet-cpa");
    await model.getByRole("checkbox", { name: "Chat Completions" }).click();
    await model.getByRole("checkbox", { name: "Anthropic Messages" }).click();
    await model.getByRole("button", { name: "保存" }).click();
    await expect(page.getByRole("row", { name: /sonnet-cpa/ })).toBeVisible();

    // 路由组：新建 → 添加自有与外部两个成员 → 保存草稿 → 发布。
    await page.goto("./t/acme/config/route-groups");
    await page.getByRole("button", { name: "新建路由组" }).first().click();
    const create = page.getByRole("dialog", { name: "新建路由组" });
    await create.getByLabel("名称").fill("Claude 主路由");
    await create.getByLabel("对外模型名").fill("claude-sonnet");
    await create.getByRole("button", { name: "保存" }).click();
    await expect(page.getByRole("heading", { name: "Claude 主路由" })).toBeVisible();

    for (const [provider, backend] of [
      ["Anthropic 自有 · 自有", "claude-sonnet-4-5"],
      ["CLIProxy 备用 · 外部连接", "claude-sonnet-4-5-cpa"],
    ] as const) {
      await page.getByRole("button", { name: "添加成员" }).first().click();
      const add = page.getByRole("dialog", { name: "添加成员" });
      await add.getByRole("combobox", { name: "供应商 / 连接" }).click();
      await page.getByRole("option", { name: provider }).click();
      await add.getByRole("combobox", { name: "后端模型" }).click();
      await page.getByRole("option", { name: backend, exact: true }).click();
      await expect(add.getByRole("combobox", { name: "协议" })).toContainText("Anthropic Messages");
      await add.getByRole("button", { name: "添加" }).click();
      await expect(add).toHaveCount(0);
    }
    await expect(page.getByText("有未保存的修改。保存草稿后才能发布。")).toBeVisible();
    await expect(page.getByRole("button", { name: "发布" })).toBeDisabled();
    await page.getByRole("button", { name: "保存草稿" }).click();
    await expect(page.getByText("v2")).toBeVisible();
    const draft = gw.writes.find((w) => w.key.startsWith("PATCH /model-route-groups/"))!.body;
    expect(draft).toMatchObject({
      expected_version: 1,
      members: [
        { provider_id: "mgw_native", backend_model: "claude-sonnet-4-5", protocol: "anthropic" },
        { provider_id: "mgw_1", backend_model: "claude-sonnet-4-5-cpa", protocol: "anthropic" },
      ],
    });

    await page.getByRole("button", { name: "发布" }).click();
    const confirm = page.getByRole("alertdialog");
    await expect(confirm).toContainText("2 个成员");
    await confirm.getByRole("button", { name: "发布" }).click();
    await expect(page.getByText("已发布版本 #1")).toBeVisible();
    await expect(page.getByText("已发布", { exact: true }).first()).toBeVisible();
    expect(gw.writes.find((w) => w.key.endsWith(":publish"))?.body).toEqual({
      expected_version: 2,
    });

    await page.getByRole("tab", { name: "发布版本" }).click();
    const revision = page.getByRole("row", { name: /#1/ });
    await expect(revision).toContainText("当前");
    await expect(revision.getByRole("cell").nth(1)).toHaveText("2");
    await revision.getByRole("button", { name: "查看" }).click();
    const sheet = page.getByRole("dialog", { name: "Claude 主路由 · 版本 #1" });
    await expect(sheet).toContainText("claude-sonnet-4-5-cpa");
    await expect(sheet).toContainText("CLIProxy 备用");
  });

  test("enables the instance_model_gateway tenant policy", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/settings?tab=security");
    const toggle = page.getByRole("switch", { name: "实例经模型网关使用模型" });
    await expect(toggle).not.toBeChecked();
    await toggle.click();
    await page.getByRole("button", { name: "保存", exact: true }).click();
    await expect
      .poll(() => state.writes.find((w) => w.key === "PUT /tenants/acme/security-policy")?.body)
      .toMatchObject({ instance_model_gateway: true });
    await page.reload();
    await expect(page.getByRole("switch", { name: "实例经模型网关使用模型" })).toBeChecked();
  });

  test("non-admins cannot open model gateway pages", async ({ page }) => {
    await mockApi(page, { persona: "auditor" });
    const gw = await mockModelGateway(page, { persona: "auditor" });
    await page.goto("./t/acme/config/model-gateway");
    await expect(page).not.toHaveURL(/model-gateway/);
    expect(gw.writes).toEqual([]);
  });
});

test.describe("model usage", () => {
  const URL = "./t/acme/usage?view=llm&from=2026-10-20&to=2026-10-21&tz=Asia%2FShanghai";

  test("tenant admins see estimated cost per currency", async ({ page }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    const gw = await mockModelGateway(page, { persona: "tenantAdmin" });
    await page.goto(URL);
    await expect(page.getByRole("heading", { name: "模型用量", exact: true })).toBeVisible();
    await expect(page.getByRole("tab", { name: "资源用量" })).toBeVisible();
    await expect(page.getByRole("tab", { name: "模型用量" })).toHaveAttribute(
      "aria-selected",
      "true",
    );
    const totals = page.getByRole("region", { name: "模型用量合计" });
    await expect(totals.locator("[data-slot=card-description]")).toHaveText([
      "请求数",
      "失败数",
      "Token 合计",
      "估算费用（EUR）内部估算",
      "估算费用（USD）内部估算",
      "未计价请求",
    ]);
    await expect(totals.locator("[data-slot=card-content]")).toHaveText([
      "150",
      "5",
      "420,000",
      /€0\.25/,
      /US\$2\.10?|\$2\.10?/,
      "7",
    ]);
    await expect(page.getByText(/不用于结算/)).toBeVisible();
    await expect(page.getByRole("columnheader", { name: "估算费用（USD）" })).toBeVisible();
    await expect(page.getByRole("columnheader", { name: "估算费用（EUR）" })).toBeVisible();
    const bob = page.getByRole("row", { name: /Bob Li/ });
    await expect(bob.getByRole("cell").nth(6)).toHaveText("—"); // Bob 没有 EUR 费用，不按 0 显示
    await expect
      .poll(() => gw.llmRequests.find((r) => r.path === "/usage/llm/report")?.params)
      .toEqual({ from: "2026-10-20", to: "2026-10-21", tz: "Asia/Shanghai", group_by: "member" });
  });

  test("auditors see model usage without cost and without the resource tab", async ({ page }) => {
    const state = await mockApi(page, { persona: "auditor" });
    const gw = await mockModelGateway(page, { persona: "auditor" });
    await page.goto("./t/acme/usage");
    await expect(page.getByRole("heading", { name: "模型用量", exact: true })).toBeVisible();
    await expect(page.getByRole("tablist", { name: "用量类型" })).toHaveCount(0);
    await expect(page.getByRole("row", { name: /Alice Zhang/ })).toBeVisible();
    const totals = page.getByRole("region", { name: "模型用量合计" });
    await expect(totals.locator("[data-slot=card-description]")).toHaveText([
      "请求数",
      "失败数",
      "Token 合计",
    ]);
    await expect(page.getByRole("columnheader", { name: /估算费用/ })).toHaveCount(0);
    await expect(page.getByText("未计价请求")).toHaveCount(0);
    await expect(page.getByText("内部估算", { exact: true })).toHaveCount(0);
    expect(gw.llmRequests.length).toBeGreaterThan(0);
    expect(state.usageRequests).toEqual([]);
  });
});
