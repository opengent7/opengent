import { expect, type Page, test } from "@playwright/test";

import { mockApi } from "./mockApi";
import { catalogEntry, mockModelGateway, nativeProvider } from "./mockModelGateway";

const UPSTREAM_KEY = "sk-ant-api03-PLAINTEXT-never-shown-9f3c";
const INFERENCE_KEY = "cpa-inference-PLAINTEXT-k7q2";

async function expectNoPlaintext(page: Page, secret: string) {
  await expect(page.locator("body")).not.toContainText(secret);
  const values = await page
    .locator("input")
    .evaluateAll((els) => els.map((el) => (el as HTMLInputElement).value));
  expect(values).not.toContain(secret);
}

async function enablePlugin(page: Page, name: string) {
  await page.goto("./t/acme/config/model-gateway-plugins");
  const card = page.getByTestId(`plugin-${PLUGIN_KEYS[name]}`);
  await card.getByRole("button", { name: "启用" }).click();
  const confirm = page.getByRole("alertdialog");
  await expect(confirm).toContainText(`启用 ${name}？`);
  await confirm.getByRole("button", { name: "启用" }).click();
  await expect(card.getByText("已启用", { exact: true })).toBeVisible();
}

const PLUGIN_KEYS: Record<string, string> = {
  CLIProxyAPI: "cliproxyapi",
  "New API": "new-api",
  Sub2API: "sub2api",
};

function seedNewApiProviders(gw: Pick<Awaited<ReturnType<typeof mockModelGateway>>, "providers">) {
  const napi = (id: string, name: string, self: boolean) =>
    nativeProvider({
      id,
      plugin_key: "new-api",
      name,
      provider_kind: "external_connector",
      upstream_provider: "",
      inference_base_url: `https://${id}.example.com`,
      inference_key_last4: "k7q2",
      ...(self
        ? {
            management_base_url: `https://${id}.example.com`,
            management_key_last4: "mgmt",
            management_scope: "self" as const,
            management_result: "ok" as const,
            management_identity: "42",
            external_scope_ref: "42",
          }
        : {}),
    });
  gw.providers.push(
    napi("mgw_napi", "New API 研发", true),
    napi("mgw_napi_inf", "New API 推理", false),
  );
}

test.describe("model gateway administration", () => {
  test("creates a native provider, an API-key account that is never shown again, and a priced catalog entry", async ({
    page,
  }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    const gw = await mockModelGateway(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/config/model-gateway");
    await expect(page.getByText("还没有供应商或外部连接", { exact: true })).toBeVisible();

    await page.getByRole("button", { name: "添加供应商或连接" }).click();
    const sheet = page.getByRole("dialog");
    await sheet.getByLabel("名称", { exact: true }).fill("Anthropic 自有");
    await sheet.getByRole("button", { name: "Anthropic 兼容" }).click();
    await sheet.getByLabel("Base URL").fill("https://api.anthropic.com");
    await sheet.getByRole("button", { name: "添加", exact: true }).last().click();
    const providerRow = page.getByRole("row", { name: /Anthropic 自有/ });
    await providerRow.getByRole("button", { name: "Anthropic 自有 的操作" }).click();
    await page.getByRole("menuitem", { name: "详情" }).click();
    await expect(page).toHaveURL(/\/config\/model-gateway\/mgw_\d+$/);
    await expect(page.getByRole("heading", { name: "Anthropic 自有" })).toBeVisible();
    expect(gw.writes.find((w) => w.key === "POST /model-gateway/providers")?.body).toMatchObject({
      plugin_key: "opengent",
      name: "Anthropic 自有",
      base_api: "anthropic",
      anthropic_base_url: "https://api.anthropic.com",
    });

    await page.getByRole("button", { name: "添加账户" }).click();
    const account = page.getByRole("dialog");
    await account.getByLabel("名称").fill("主账户");
    await account.getByLabel("API Key").fill(UPSTREAM_KEY);
    await account.getByRole("button", { name: "保存" }).click();
    await expect(page.getByText("已保存，凭据末 4 位为 9f3c")).toBeVisible();
    const row = page.getByRole("row", { name: /主账户/ });
    await expect(row).toContainText("****9f3c");
    await expect(row).toContainText("API Key");
    expect(gw.writes.find((w) => w.key.endsWith("/accounts"))?.body.api_key).toBe(UPSTREAM_KEY);
    expect(gw.responses.some((r) => r.includes(UPSTREAM_KEY))).toBe(false);
    await expectNoPlaintext(page, UPSTREAM_KEY);

    await row.getByRole("button", { name: "轮换 Key" }).click();
    const rotate = page.getByRole("dialog");
    await expect(rotate.getByLabel("API Key")).toHaveValue("");
    await expect(rotate.getByLabel("API Key")).toHaveAttribute("placeholder", /9f3c/);
    await rotate.getByRole("button", { name: "取消" }).click();
    await page.reload();
    await expect(page.getByRole("row", { name: /主账户/ })).toContainText("****9f3c");
    await expectNoPlaintext(page, UPSTREAM_KEY);

    await page.getByRole("tab", { name: "模型目录" }).click();
    await page.getByRole("button", { name: "添加模型" }).first().click();
    const model = page.getByRole("dialog");
    await model.getByLabel("后端模型").fill("claude-sonnet-4-5");
    await model.getByLabel("对外模型名").fill("sonnet");
    await expect(model.getByRole("checkbox", { name: "Anthropic Messages" })).toBeChecked();
    await model.getByRole("switch", { name: "设置价格" }).click();
    await expect(model.getByText("美元（USD）", { exact: true })).toBeVisible();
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

    await enablePlugin(page, "CLIProxyAPI");
    expect(gw.plugins.cliproxyapi.status).toBe("enabled");

    await page.goto("./t/acme/config/model-gateway");
    await page.getByRole("button", { name: "添加供应商或连接" }).click();
    await page.getByRole("dialog").getByRole("button", { name: "外部连接" }).click();
    const dialog = page.getByRole("dialog");
    await dialog.getByRole("combobox", { name: "类型" }).click();
    await page.getByRole("option", { name: "CLIProxyAPI" }).click();
    await expect(dialog.getByTestId("connector-known-issues")).toContainText(
      "CLIProxyAPI 中没有配置的模型返回 400 model_not_found",
    );
    await dialog.getByLabel("名称").fill("CLIProxy 备用");
    await dialog.getByLabel("推理地址").fill("https://cpa.example.com");
    await dialog.getByLabel("推理凭据").fill(INFERENCE_KEY);
    await dialog.getByRole("button", { name: "保存" }).click();
    await expect(page.getByRole("heading", { name: "CLIProxy 备用" })).toBeVisible();
    await expect(page.getByText("外部连接", { exact: true })).toBeVisible();
    await expect(page.getByText("****k7q2")).toBeVisible();
    await expect(page.getByRole("button", { name: "添加账户" })).toHaveCount(0);
    await expect(page.getByRole("tab", { name: "账户", exact: true })).toHaveCount(0);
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

    await page.goto("./t/acme/config/route-groups");
    await page.getByRole("button", { name: "新建路由组" }).first().click();
    const create = page.getByRole("dialog", { name: "新建路由组" });
    await create.getByLabel("名称").fill("Claude 主路由");
    await create.getByLabel("对外模型名").fill("claude-sonnet");
    await create.getByRole("button", { name: "仅保存草稿" }).click();
    await page.getByRole("link", { name: "Claude 主路由" }).click();
    await expect(page.getByRole("heading", { name: "Claude 主路由" })).toBeVisible();

    await page.getByRole("button", { name: "编辑成员与策略" }).first().click();
    const editor = page.getByRole("dialog", { name: "编辑 Claude 主路由" });
    await editor.getByRole("button", { name: "添加成员" }).click();
    await page
      .getByRole("button", { name: /claude-sonnet-4-5\s+Anthropic 自有/ })
      .first()
      .click();
    await page
      .getByRole("button", { name: /claude-sonnet-4-5-cpa\s+CLIProxy 备用/ })
      .first()
      .click();
    await page.getByRole("button", { name: "完成", exact: true }).click();
    await editor.getByRole("button", { name: "仅保存草稿" }).click();
    await expect(editor).toHaveCount(0);
    await expect(page.getByText("v2")).toBeVisible();
    const draft = gw.writes.find((w) => w.key.startsWith("PATCH /model-route-groups/"))!.body;
    expect(draft).toMatchObject({
      expected_version: 1,
      members: [
        { provider_id: "mgw_native", backend_model: "claude-sonnet-4-5", protocol: "anthropic" },
        { provider_id: "mgw_1", backend_model: "claude-sonnet-4-5-cpa", protocol: "anthropic" },
      ],
    });

    await page.getByRole("button", { name: "发布", exact: true }).click();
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
    const sheet = page.getByRole("dialog", { name: "Claude 主路由 / 版本 #1" });
    await expect(sheet).toContainText("claude-sonnet-4-5-cpa");
    await expect(sheet).toContainText("CLIProxy 备用");
  });

  test("shows backend-reported quota and usage for an external connection, not for settlement", async ({
    page,
  }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    const gw = await mockModelGateway(page, { persona: "tenantAdmin" });
    const external = (id: string, plugin_key: "sub2api" | "cliproxyapi", name: string) =>
      nativeProvider({
        id,
        plugin_key,
        name,
        provider_kind: "external_connector",
        upstream_provider: "",
        inference_base_url: `https://${id}.example.com`,
        inference_key_last4: "k7q2",
      });
    gw.providers.push(
      external("mgw_s2a", "sub2api", "Sub2API 共享"),
      external("mgw_cpa", "cliproxyapi", "CLIProxy 备用"),
    );

    await page.goto("./t/acme/config/model-gateway/mgw_s2a");
    await expect(page.getByTestId("connector-known-issues")).toContainText(
      "allow_messages_dispatch",
    );
    await page.getByRole("tab", { name: "实时用量与额度" }).click();
    const card = page.getByTestId("external-usage-card");
    await expect(card.getByText("额度与用量（后端上报，不用于结算）")).toBeVisible();
    await expect(card.getByTestId("external-quota")).toContainText("37.5 美元");
    await expect(card.getByTestId("external-usage")).toContainText(
      "标准费用 10.5 美元, 实际扣除 5.25 美元",
    );
    await expect(card.getByTestId("external-pricing")).toContainText("× 1.2");
    const badges = card.getByRole("list", { name: "管理能力" });
    await expect(badges.getByText("外部账户")).toHaveAttribute("title", /需要：专属后端/);
    expect(gw.externalReads.sort()).toEqual(["mgw_s2a pricing", "mgw_s2a quota", "mgw_s2a usage"]);

    await page.goto("./t/acme/config/model-gateway/mgw_cpa");
    await page.getByRole("tab", { name: "实时用量与额度" }).click();
    await expect(page.getByTestId("external-usage-empty")).toBeVisible();
    expect(gw.externalReads.filter((r) => r.startsWith("mgw_cpa"))).toEqual([]);
  });

  test("asks for the single-user management level of a New API connection and shows the scope check", async ({
    page,
  }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    const gw = await mockModelGateway(page, { persona: "tenantAdmin" });
    await enablePlugin(page, "New API");

    await page.goto("./t/acme/config/model-gateway");
    await page.getByRole("button", { name: "添加供应商或连接" }).click();
    await page.getByRole("dialog").getByRole("button", { name: "外部连接" }).click();
    const dialog = page.getByRole("dialog");
    await dialog.getByRole("combobox", { name: "类型" }).click();
    await page.getByRole("option", { name: "New API" }).click();
    await dialog.getByLabel("名称").fill("New API 研发");
    await dialog.getByLabel("推理地址").fill("https://napi.example.com");
    await dialog.getByLabel("推理凭据").fill(INFERENCE_KEY);
    await dialog.getByRole("combobox", { name: "管理级别" }).click();
    await expect(page.getByRole("option", { name: "专属后端" })).toHaveAttribute(
      "aria-disabled",
      "true",
    );
    await page.getByRole("option", { name: "单用户凭据（New API 普通用户 PAT）" }).click();
    await dialog.getByLabel("管理地址").fill("https://napi.example.com");
    await dialog.getByLabel("管理凭据").fill("nap_personal-token-SECRET");
    await dialog.getByLabel("隔离范围").fill("43");
    await dialog.getByRole("button", { name: "保存" }).click();
    await expect(page.getByRole("heading", { name: "New API 研发" })).toBeVisible();
    await expect(page.getByText("身份不一致")).toBeVisible();
    await expect(page.getByText(/令牌属于另一个用户（42）/)).toBeVisible();
    const created = gw.providers.find((p) => p.name === "New API 研发")!;
    expect(created.management_scope).toBe("self");

    created.external_scope_ref = "42";
    await page.getByRole("button", { name: "重新核对" }).click();
    await expect(page.getByText("已确认")).toBeVisible();
    await expect(page.getByText(/后端身份：用户 42/)).toBeVisible();

    await page.getByRole("tab", { name: "实时用量与额度" }).click();
    const card = page.getByTestId("external-usage-card");
    await expect(card.getByTestId("external-wallet")).toContainText("900 额度点数");
    const requests = card.getByTestId("external-requests");
    await expect(requests).toContainText("20261025NAPIREQ1");
    await expect(requests).toContainText("20261025NAPIREQ2");
    await requests.getByLabel("按请求 ID 筛选").fill("20261025NAPIREQ2");
    await requests.getByRole("button", { name: "筛选" }).click();
    await expect(requests.getByText("20261025NAPIREQ1")).toHaveCount(0);
    await expect(requests).toContainText("20261025NAPIREQ2");
    expect(gw.externalReads).toContain(`${created.id} usage 20261025NAPIREQ2`);
    await expect(card.getByTestId("external-pricing")).toContainText("分组倍率（vip）");
    await expect(card.getByTestId("external-routes")).toContainText("claude-sonnet-5");
    await expectNoPlaintext(page, "nap_personal-token-SECRET");
    expect(gw.responses.some((r) => r.includes("nap_personal-token-SECRET"))).toBe(false);
  });

  test("generates a reconciliation report on demand for a New API connection", async ({ page }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    const gw = await mockModelGateway(page, { persona: "tenantAdmin" });
    seedNewApiProviders(gw);

    await page.goto("./t/acme/config/model-gateway/mgw_napi");
    await page.getByRole("tab", { name: "对账" }).click();
    await expect(page).toHaveURL(/tab=reconciliation/);
    const card = page.getByTestId("reconciliation-card");
    await expect(card).toContainText("对账报告");
    await expect(card.getByTestId("reconciliation-hint")).toBeVisible();
    expect(gw.externalReads.filter((r) => r.includes("reconciliation"))).toEqual([]);

    await card.getByRole("button", { name: "生成报告" }).click();
    const counts = card.getByLabel("对账计数");
    await expect(counts).toContainText("Token 不一致1");
    const diagnostics = card.getByTestId("reconciliation-diagnostics");
    await diagnostics.getByRole("button", { name: "诊断计数（5 项）" }).click();
    await expect(diagnostics).toContainText("OpenGent 尝试4");
    await expect(diagnostics).toContainText("后端记录3");
    await expect(card).toContainText("未比较费用：后端金额单位是 额度点数，不是美元。");
    const table = card.getByRole("table", { name: "差异" });
    await expect(table.getByRole("row")).toHaveCount(4);
    const row = table.getByRole("row", { name: /20261025NAPIREQ1/ });
    await expect(row).toContainText("Token 不一致");
    await expect(row).toContainText("req_napi_1");
    await expect(row).toContainText("输入 700，输出 290");
    await expect(row).toContainText("实际扣除 100 额度点数");
    const today = new Date().toISOString().slice(0, 10);
    const reconciliations = () => gw.externalReads.filter((r) => r.includes("reconciliation"));
    expect(reconciliations()).toEqual([`mgw_napi reconciliation ${today} ${today}`]);

    await card.getByRole("combobox", { name: "按差异类型筛选" }).click();
    await page.getByRole("option", { name: "OpenGent 缺失" }).click();
    await expect(table.getByRole("row")).toHaveCount(2);
    await card.getByRole("button", { name: "生成报告" }).click();
    await expect.poll(() => reconciliations().length).toBe(2);

    const weekAgo = new Date(Date.parse(today) - 7 * 86_400_000).toISOString().slice(0, 10);
    await card.getByLabel("起始日期（UTC）").fill(weekAgo);
    await expect(card).toContainText("范围最多 7 天");
    await expect(card.getByRole("button", { name: "生成报告" })).toBeDisabled();

    await page.goto("./t/acme/config/model-gateway/mgw_napi_inf?tab=reconciliation");
    await expect(page.getByTestId("reconciliation-unavailable")).toContainText(
      "连接未达到需要的管理级别",
    );
    await expect(page.getByRole("button", { name: "生成报告" })).toHaveCount(0);
    expect(reconciliations().filter((r) => r.startsWith("mgw_napi_inf"))).toEqual([]);
  });

  test("rotates the managed inference key of a New API connection", async ({ page }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    const gw = await mockModelGateway(page, { persona: "tenantAdmin" });
    seedNewApiProviders(gw);

    await page.goto("./t/acme/config/model-gateway/mgw_napi");
    await page.getByRole("tab", { name: "外部账户" }).click();
    const card = page.getByTestId("key-rotation-card");
    await expect(card.getByTestId("key-rotation-empty")).toBeVisible();
    await expect(page.getByText("****k7q2")).toBeVisible();
    await card.getByRole("button", { name: "轮换推理 Key" }).click();
    const dialog = page.getByRole("alertdialog");
    await expect(dialog).toContainText("轮换 New API 研发 的推理 Key？");
    await expect(dialog).toContainText("删除旧 Key");
    await dialog.getByRole("button", { name: "轮换推理 Key" }).click();
    await expect(page.getByText("已开始轮换 New API 研发 的推理 Key")).toBeVisible();

    const latest = card.getByTestId("key-rotation-latest");
    await expect(latest).toContainText("成功", { timeout: 10_000 });
    await expect(latest).toContainText("新 Key 已生效");
    await expect(page.getByText("****rot1")).toBeVisible();
    expect(gw.writes.filter((w) => w.key.endsWith(":rotate-inference-key"))).toHaveLength(1);

    await page.goto("./t/acme/config/model-gateway/mgw_napi_inf");
    await page.getByRole("tab", { name: "外部账户" }).click();
    const other = page.getByTestId("key-rotation-card");
    await expect(other.getByTestId("key-rotation-unavailable")).toContainText(
      "连接未达到需要的管理级别",
    );
    await expect(other.getByRole("button", { name: "轮换推理 Key" })).toBeDisabled();
    expect(gw.operations.filter((o) => o.provider_id === "mgw_napi_inf")).toEqual([]);
  });

  test("creates a dedicated CLIProxyAPI connection after typing its name and lists its external accounts", async ({
    page,
  }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    const gw = await mockModelGateway(page, { persona: "tenantAdmin" });
    gw.plugins.cliproxyapi.allow_dedicated_management = true;
    await enablePlugin(page, "CLIProxyAPI");

    await page.goto("./t/acme/config/model-gateway");
    await page.getByRole("button", { name: "添加供应商或连接" }).click();
    await page.getByRole("dialog").getByRole("button", { name: "外部连接" }).click();
    const dialog = page.getByRole("dialog");
    await dialog.getByRole("combobox", { name: "类型" }).click();
    await page.getByRole("option", { name: "CLIProxyAPI" }).click();
    await dialog.getByLabel("名称").fill("cpa-dedicated");
    await dialog.getByLabel("推理地址").fill("https://cpa.example.com");
    await dialog.getByLabel("推理凭据").fill(INFERENCE_KEY);
    await dialog.getByRole("combobox", { name: "管理级别" }).click();
    await page.getByRole("option", { name: "专属后端" }).click();
    await expect(dialog.getByTestId("dedicated-warning")).toContainText(
      "全局管理凭据可控制整个后端",
    );
    await dialog.getByLabel("管理地址").fill("https://cpa.example.com");
    await dialog.getByLabel("管理凭据").fill("cpa-management-SECRET");
    const save = dialog.getByRole("button", { name: "保存" });
    await expect(save).toBeDisabled();
    await dialog.getByLabel("输入连接名确认").fill("cpa-dedicated");
    await expect(save).toBeEnabled();
    await save.click();

    await expect(page.getByRole("heading", { name: "cpa-dedicated" })).toBeVisible();
    const created = gw.providers.find((p) => p.name === "cpa-dedicated")!;
    expect(created.management_scope).toBe("dedicated");
    expect(
      gw.writes.find((w) => w.key === "POST /model-gateway/providers")?.body.dedicated_attestation,
    ).toBe("cpa-dedicated");
    await expect(page.getByTestId("dedicated-attestation")).toContainText("usr_admin");
    await page.getByRole("tab", { name: "实时用量与额度" }).click();
    const card = page.getByTestId("external-usage-card");
    await expect(card.getByTestId("external-account-quotas")).toContainText(
      "x-codex-primary-used-percent=45",
    );
    await expect(card.getByTestId("external-usage")).toContainText("9 次请求，其中失败 2 次");

    await page.getByRole("tab", { name: "外部账户" }).click();
    const accounts = page.getByTestId("external-accounts-card");
    const table = accounts.getByRole("table", { name: "外部账户（后端上报）" });
    await expect(table).toContainText("d***@e***.com");
    await expect(table).toContainText("codex");
    await expect(table).toContainText("暂不可用");
    await expect(table).not.toContainText("3f2a9c0d1e4b5a67");
    await expect(table).not.toContainText("api_key");
    expect(gw.externalReads).toContain(`${created.id} accounts`);
    await expectNoPlaintext(page, "cpa-management-SECRET");
    expect(gw.responses.some((r) => r.includes("cpa-management-SECRET"))).toBe(false);
  });

  test("super admins allow dedicated management per plugin and confirm turning it off", async ({
    page,
  }) => {
    await mockApi(page, { persona: "superAdmin" });
    const gw = await mockModelGateway(page, { persona: "superAdmin" });
    await page.goto("./platform/model-gateway-plugins");
    await expect(
      page.getByTestId("plugin-opengent").getByRole("switch", { name: "允许专属管理" }),
    ).toHaveCount(0);
    const cpa = page.getByTestId("plugin-cliproxyapi");
    const toggle = cpa.getByRole("switch", { name: "允许专属管理" });
    await expect(toggle).not.toBeChecked();
    await toggle.click();
    await expect(toggle).toBeChecked();
    expect(gw.plugins.cliproxyapi.allow_dedicated_management).toBe(true);
    await toggle.click();
    const confirm = page.getByRole("alertdialog");
    await expect(confirm).toContainText("关闭 CLIProxyAPI 的专属后端管理？");
    await confirm.getByRole("button", { name: "关闭" }).click();
    await expect(toggle).not.toBeChecked();
    expect(gw.plugins.cliproxyapi.allow_dedicated_management).toBe(false);
  });

  test("shows the plugin catalog and disables a plugin while keeping its connections", async ({
    page,
  }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    const gw = await mockModelGateway(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/config/model-gateway-plugins");
    await expect(page.getByRole("heading", { name: "模型网关插件" })).toBeVisible();
    const native = page.getByTestId("plugin-opengent");
    const cpa = page.getByTestId("plugin-cliproxyapi");
    await expect(native).toContainText("内置");
    await expect(native).toContainText("已启用");
    await expect(cpa).toContainText("外部服务");
    await expect(cpa).toContainText("未启用");
    await expect(cpa).toContainText("v8.0.36");
    await cpa.getByRole("button", { name: "技术信息" }).click();
    await expect(cpa.getByTestId("plugin-digest-cliproxyapi")).toHaveText(/^sha256:[0-9a-f]{64}$/);
    await expect(cpa).toContainText(/不支持（尚未验证）：.*OAuth 登录/);
    await expect(cpa).toContainText(/不支持（本租户未启用）：.*inference/);
    await expect(cpa).toContainText(/CLIProxyAPI 会把错误内容写到标准输出/);
    await expect(cpa).toContainText(/没有配置的模型返回 400/);

    await page.goto("./t/acme/config/model-gateway");
    await page.getByRole("button", { name: "添加供应商或连接" }).click();
    await page.getByRole("dialog").getByRole("button", { name: "外部连接" }).click();
    const dialog = page.getByRole("dialog");
    await dialog.getByRole("combobox", { name: "类型" }).click();
    await page.getByRole("option", { name: "New API" }).click();
    await dialog.getByLabel("名称").fill("New API 研发");
    await dialog.getByLabel("推理地址").fill("https://newapi.example.com");
    await dialog.getByLabel("推理凭据").fill("sk-newapi-PLAINTEXT-x1y2");
    await expect(dialog.getByText("该插件未在本租户启用")).toBeVisible();
    await expect(dialog.getByRole("button", { name: "保存" })).toBeDisabled();
    expect(gw.providers).toHaveLength(0);

    await dialog.getByRole("button", { name: "启用插件" }).click();
    await expect(dialog.getByText("该插件未在本租户启用")).toHaveCount(0);
    await dialog.getByRole("button", { name: "保存" }).click();
    await expect(page.getByRole("heading", { name: "New API 研发" })).toBeVisible();

    await page.goto("./t/acme/config/model-gateway-plugins");
    const nap = page.getByTestId("plugin-new-api");
    await expect(nap).toContainText("1 个连接");
    await nap.getByRole("button", { name: "停用" }).click();
    const confirm = page.getByRole("alertdialog");
    await expect(confirm).toContainText("新请求不再经过 New API（1 个连接）");
    await expect(confirm).toContainText("连接、路由组与用量历史都保留");
    await confirm.getByRole("button", { name: "停用" }).click();
    await expect(nap.getByText("未启用", { exact: true })).toBeVisible();
    await expect(nap).toContainText("1 个连接");
    expect(gw.plugins["new-api"]).toMatchObject({ status: "disabled", status_source: "tenant" });
    expect(gw.providers).toHaveLength(1);
    expect(gw.writes.map((w) => w.key)).toEqual(
      expect.arrayContaining([
        "POST /model-gateway/plugins/mgp_00000000000000000000000003:enable",
        "POST /model-gateway/plugins/mgp_00000000000000000000000003:disable",
      ]),
    );
  });

  test("applies a built-in vendor preset with plan switching and creates the provider", async ({
    page,
  }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    const gw = await mockModelGateway(page, { persona: "tenantAdmin" });

    await page.goto("./t/acme/config/model-gateway");
    await page.getByRole("button", { name: "添加供应商或连接" }).click();
    const sheet = page.getByRole("dialog");
    await expect(sheet.getByTestId("provider-preset-picker")).toBeVisible();

    await sheet.getByRole("button", { name: /火山方舟/ }).click();
    await expect(sheet.getByLabel("名称", { exact: true })).toHaveValue("Volcengine Ark");
    await expect(sheet.getByLabel("Base URL")).toHaveValue(
      "https://ark.cn-beijing.volces.com/api/coding/v3",
    );
    await expect(sheet.getByText(/已填入 2 个该套餐推荐的模型/)).toBeVisible();

    await sheet.getByRole("button", { name: "Pay as you go" }).click();
    await expect(sheet.getByLabel("Base URL")).toHaveValue(
      "https://ark.cn-beijing.volces.com/api/v3",
    );

    await sheet.getByRole("button", { name: "Coding Plan" }).click();
    await sheet.getByLabel("API Key 1").fill("sk-volc-e2e-secret-9999");
    await sheet.getByRole("button", { name: "添加", exact: true }).click();

    await expect(page.getByTestId("provider-preset-picker")).not.toBeVisible();
    await expect(page.getByRole("button", { name: "Volcengine Ark", exact: true })).toBeVisible();
    expect(gw.providers).toHaveLength(1);
    expect(gw.providers[0]?.fetch_models).toBe(false);
  });

  test("inspects live route group member health and resets an active cooldown", async ({
    page,
  }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    const gw = await mockModelGateway(page, { persona: "tenantAdmin" });

    gw.providers.push({
      id: "mgw_live",
      plugin_key: "opengent",
      conversion: "opengent",
      provider_kind: "native",
      plugin_version: "",
      name: "Anthropic Live",
      upstream_provider: "anthropic",
      upstream_base_url: "https://api.anthropic.com",
      backend_version: "",
      inference_base_url: "",
      inference_key_last4: "",
      management_base_url: "",
      management_key_last4: "",
      external_scope_ref: "",
      management_scope: "none",
      management_identity: "",
      management_result: "",
      status: "active",
      allowed_project_ids: [],
      model_sync: "off",
      fetch_models: true,
      auto_disable_missing: false,
      disable_on_empty_list: false,
      notify_email: false,
      created_at: "2026-12-05T08:00:00Z",
      updated_at: "2026-12-05T08:00:00Z",
    });
    gw.accounts["mgw_live"] = [
      {
        id: "mga_cool",
        provider_id: "mgw_live",
        account_label: "Key Alpha",
        auth_kind: "api_key",
        credential_last4: "aaaa",
        external_account_ref: "",
        status: "active",
        limits: {},
        created_at: "2026-12-05T08:00:00Z",
        updated_at: "2026-12-05T08:00:00Z",
      },
      {
        id: "mga_ok",
        provider_id: "mgw_live",
        account_label: "Key Beta",
        auth_kind: "api_key",
        credential_last4: "bbbb",
        external_account_ref: "",
        status: "active",
        limits: {},
        created_at: "2026-12-05T08:00:00Z",
        updated_at: "2026-12-05T08:00:00Z",
      },
    ];
    gw.groups.push({
      id: "mrg_live",
      name: "Claude Live Group",
      model_slug: "claude-live",
      description: "",
      strategy: "order",
      status: "published",
      draft_version: 2,
      published_revision_id: "mrr_live",
      published_at: "2026-12-05T08:05:00Z",
      members: [
        {
          id: "mrm_live",
          provider_id: "mgw_live",
          backend_model: "claude-sonnet-5",
          backend_route_ref: "",
          protocol: "anthropic",
          priority: 0,
          weight: 1,
          enabled: true,
        },
      ],
      allowed_project_ids: [],
      created_at: "2026-12-05T08:00:00Z",
      updated_at: "2026-12-05T08:05:00Z",
    });
    gw.revisions["mrg_live"] = [
      {
        id: "mrr_live",
        route_group_id: "mrg_live",
        revision_no: 1,
        strategy: "order",
        members: [
          {
            id: "mrm_live",
            provider_id: "mgw_live",
            plugin_key: "opengent",
            backend_model: "claude-sonnet-5",
            backend_route_ref: "",
            protocol: "anthropic",
            priority: 0,
            weight: 1,
            enabled: true,
          },
        ],
        published_by: "usr_1",
        published_at: "2026-12-05T08:05:00Z",
      },
    ];
    gw.routeCooldowns["mga_cool"] = {
      reason: "rate_limited",
      scope: "model",
      remainingSeconds: 95,
      sunk: true,
    };

    await page.goto("./t/acme/config/route-groups/mrg_live?tab=health");
    const panel = page.getByTestId("route-group-health-panel");
    await expect(panel).toBeVisible();
    await expect(panel).toContainText("模型网关在线");
    await expect(panel).toContainText("部分降级");
    await expect(panel).toContainText("触发限流");
    await expect(panel).toContainText("限流后移");

    await panel
      .getByRole("row", { name: /Key Alpha/ })
      .getByRole("button", { name: "重置冷却" })
      .click();
    await expect(page.getByText(/已清除 1 条冷却/)).toBeVisible();
    await expect(panel).not.toContainText("触发限流");
    await expect(panel.getByTestId("route-member-health-0")).toContainText("健康");
  });

  test("super admins deny a plugin on the platform after typing its key", async ({ page }) => {
    await mockApi(page, { persona: "superAdmin" });
    const gw = await mockModelGateway(page, { persona: "superAdmin" });
    gw.providers.push(
      nativeProvider({
        id: "mgw_s2a",
        plugin_key: "sub2api",
        name: "Sub2API 共享",
        provider_kind: "external_connector",
        upstream_provider: "",
        inference_base_url: "https://s2a.example.com",
        inference_key_last4: "k7q2",
      }),
    );
    await page.goto("./platform/model-gateway-plugins");
    await expect(page.getByRole("heading", { name: "模型网关插件" })).toBeVisible();
    const sub = page.getByTestId("plugin-sub2api");
    await expect(sub).toContainText("平台允许");
    await expect(sub).toContainText("0.2.16");
    await expect(sub).toContainText("1 个租户有连接");
    await sub.getByRole("button", { name: "禁止" }).click();
    const confirm = page.getByRole("alertdialog");
    await expect(confirm.getByRole("button", { name: "禁止" })).toBeDisabled();
    await confirm.getByRole("textbox").fill("sub2api");
    await confirm.getByRole("button", { name: "禁止" }).click();
    await expect(sub.getByText("平台禁止", { exact: true })).toBeVisible();
    expect(gw.plugins.sub2api.platform_status).toBe("denied");
    await sub.getByRole("button", { name: "允许" }).click();
    await page.getByRole("alertdialog").getByRole("button", { name: "允许" }).click();
    await expect(sub.getByText("平台允许", { exact: true })).toBeVisible();

    const litellm = page.getByTestId("plugin-litellm");
    await litellm.getByRole("button", { name: "禁止" }).click();
    const noConnConfirm = page.getByRole("alertdialog");
    await expect(noConnConfirm.getByRole("textbox")).toHaveCount(0);
    await expect(noConnConfirm.getByRole("button", { name: "禁止" })).toBeEnabled();
    await noConnConfirm.getByRole("button", { name: "禁止" }).click();
    await expect(litellm.getByText("平台禁止", { exact: true })).toBeVisible();
    expect(gw.plugins.litellm.platform_status).toBe("denied");
  });

  test("tenants cannot enable a plugin denied by the platform", async ({ page }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    const gw = await mockModelGateway(page, { persona: "tenantAdmin" });
    gw.plugins.sub2api.platform_status = "denied";
    await page.goto("./t/acme/config/model-gateway-plugins");
    const sub = page.getByTestId("plugin-sub2api");
    await expect(sub).toContainText("平台禁止");
    await expect(sub.getByRole("button", { name: "启用" })).toBeDisabled();
    await expect(sub).toContainText(/平台禁止了该插件，不能启用/);
  });

  test("defaults instance_model_gateway on and lets tenant admins toggle it", async ({ page }) => {
    const state = await mockApi(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/config/model-gateway?drawer=settings");
    const drawer = page.getByRole("dialog");
    const toggle = drawer.getByRole("switch", { name: "实例经模型网关使用模型" });
    await expect(toggle).toBeChecked();
    await toggle.click();
    await drawer.getByRole("button", { name: "保存", exact: true }).click();
    await expect
      .poll(() => state.writes.find((w) => w.key === "PUT /tenants/acme/security-policy")?.body)
      .toMatchObject({ instance_model_gateway: false });
    await expect(toggle).toHaveCount(0);
    await page.reload();
    await page.getByRole("button", { name: "模型网关设置", exact: true }).click();
    await expect(
      page.getByRole("dialog").getByRole("switch", { name: "实例经模型网关使用模型" }),
    ).not.toBeChecked();
  });

  test("non-admins cannot open model gateway pages", async ({ page }) => {
    await mockApi(page, { persona: "auditor" });
    const gw = await mockModelGateway(page, { persona: "auditor" });
    await page.goto("./t/acme/config/model-gateway");
    await expect(page).not.toHaveURL(/model-gateway/);
    await page.goto("./t/acme/config/model-gateway-plugins");
    await expect(page).not.toHaveURL(/model-gateway-plugins/);
    expect(gw.writes).toEqual([]);
  });
});

test.describe("model usage", () => {
  const URL = "./t/acme/usage?view=llm&from=2026-10-20&to=2026-10-21&tz=Asia%2FShanghai";

  test("tenant admins see estimated USD cost", async ({ page }) => {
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
      "缓存命中率",
      "平均耗时",
      "估算费用（USD）",
      "未计价请求",
    ]);
    await expect(totals.locator("[data-slot=card-content]")).toHaveText([
      "150",
      "5失败率 3.3%",
      "420,000",
      /.+/,
      /.+/,
      /US\$2\.10?|\$2\.10?/,
      "7",
    ]);
    await totals.getByRole("button", { name: "查看说明" }).click();
    await expect(page.getByText(/不用于结算/)).toBeVisible();
    await expect(page.getByRole("columnheader", { name: "估算费用（USD）" })).toBeVisible();
    await expect
      .poll(() => gw.llmRequests.find((r) => r.path === "/usage/llm/report")?.params)
      .toEqual({
        from: "2026-10-20",
        to: "2026-10-21",
        tz: "Asia/Shanghai",
        group_by: "member",
        page_size: "50",
      });
  });

  test("auditors see model usage with cost and without the resource tab", async ({ page }) => {
    const state = await mockApi(page, { persona: "auditor" });
    const gw = await mockModelGateway(page, { persona: "auditor" });
    await page.goto("./t/acme/usage");
    await expect(page.getByRole("heading", { name: "模型用量", exact: true })).toBeVisible();
    await expect(page.getByRole("tab", { name: "资源用量" })).toHaveCount(0);
    await expect(page.getByRole("tab", { name: "模型用量" })).toBeVisible();
    await expect(page.getByRole("tab", { name: "请求明细" })).toBeVisible();
    await expect(page.getByRole("row", { name: /Alice Zhang/ })).toBeVisible();
    const totals = page.getByRole("region", { name: "模型用量合计" });
    await expect(totals.locator("[data-slot=card-description]")).toHaveText([
      "请求数",
      "失败数",
      "Token 合计",
      "缓存命中率",
      "平均耗时",
      "估算费用（USD）",
      "未计价请求",
    ]);
    await expect(page.getByRole("columnheader", { name: /估算费用/ })).toBeVisible();
    await expect(totals.getByText("未计价请求", { exact: true })).toBeVisible();
    await expect(totals.getByRole("button", { name: "查看说明" })).toBeVisible();
    expect(gw.llmRequests.length).toBeGreaterThan(0);
    expect(state.usageRequests).toEqual([]);
  });

  test("D-150: allows same-origin path edits without rebind prompt and requires rebind keys on cross-host edits", async ({
    page,
  }) => {
    await mockApi(page, { persona: "tenantAdmin" });
    const gw = await mockModelGateway(page, { persona: "tenantAdmin" });
    await page.goto("./t/acme/config/model-gateway");

    await page.getByRole("button", { name: "添加供应商或连接" }).click();
    const createSheet = page.getByRole("dialog");
    await createSheet.getByLabel("名称", { exact: true }).fill("Relay One");
    await createSheet.getByLabel("Base URL").fill("https://relay-one.example.com/v1");
    await createSheet.getByPlaceholder(/输入 API Key/).fill("sk-relay-orig-1111");
    await createSheet.getByRole("button", { name: "添加", exact: true }).last().click();

    const row = page.getByRole("row", { name: /Relay One/ });
    await expect(row).toBeVisible();
    await row.getByRole("button", { name: "编辑" }).click();

    const editSheet = page.getByRole("dialog", { name: "Relay One" });
    const urlInput = editSheet.getByLabel("Base URL");
    await urlInput.fill("https://relay-one.example.com/v1beta");
    await expect(editSheet.getByPlaceholder(/输入新 API Key.*1111/)).toHaveCount(0);

    await urlInput.fill("https://relay-two.example.com/v1");
    const inlineKeyInput = editSheet.getByPlaceholder(/输入新 API Key.*1111/);
    await expect(inlineKeyInput).toBeVisible();

    await inlineKeyInput.fill("sk-relay-new-2222");
    await editSheet.getByRole("button", { name: "保存" }).click();
    await expect(editSheet).toHaveCount(0);
    await expect(row).toContainText("https://relay-two.example.com/v1");
    await expectNoPlaintext(page, "sk-relay-new-2222");

    const patchCall = gw.writes.find((w) => w.key.startsWith("PATCH /model-gateway/providers/"));
    expect(patchCall?.body).toMatchObject({
      chat_base_url: "https://relay-two.example.com/v1",
      account_keys: [expect.objectContaining({ api_key: "sk-relay-new-2222" })],
    });
  });
});
