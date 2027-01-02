import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import {
  CommandMenu,
  filterCommand,
  normalizeCommandSearch,
  parseCommandQuery,
  rankCommandEntries,
  scoreNormalizedCommand,
} from "~/features/shell/components/CommandMenu";
import { useShellStore } from "~/features/shell/store";
import enNav from "~/i18n/locales/en-US/nav.json";
import zhNav from "~/i18n/locales/zh-CN/nav.json";

const mocks = vi.hoisted(() => ({
  navigate: vi.fn(),
  locationCalls: vi.fn(),
  pathname: "/t/acme",
  access: null as TenantAccess | null,
  platform: false,
  tenants: [
    {
      id: "tnt_acme",
      slug: "acme",
      name: "Acme",
      status: "active" as const,
      role: "tenant_admin" as const,
      managed_project_ids: [] as string[],
    },
  ],
}));

vi.mock("@tanstack/react-router", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@tanstack/react-router")>()),
  useNavigate: () => mocks.navigate,
  useLocation: ({ select }: { select: (location: { pathname: string }) => string }) => {
    mocks.locationCalls();
    return select({ pathname: mocks.pathname });
  },
}));

vi.mock("~/features/shell/context", () => ({
  useMe: () => ({
    user: { id: "usr_1", email: "admin@acme.test", is_super_admin: true },
    tenants: mocks.tenants,
  }),
  useCurrentAccess: () => mocks.access,
  useCurrentTenant: () => ({
    id: "tnt_acme",
    slug: "acme",
    name: "Acme",
    status: "active",
    security_policy: {
      min_sandbox_level: "standard",
      allow_member_capabilities: true,
      instance_model_gateway: true,
    },
  }),
  useIsPlatformArea: () => mocks.platform,
}));

const TENANT_REF = { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" as const };
const ADMIN: TenantAccess = {
  tenant: TENANT_REF,
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};
const AUDITOR: TenantAccess = { ...ADMIN, tenantRole: "auditor" };

beforeAll(() => {
  if (typeof globalThis.ResizeObserver === "undefined") {
    globalThis.ResizeObserver = class {
      observe() {}
      unobserve() {}
      disconnect() {}
    };
  }
  if (!Element.prototype.scrollIntoView) {
    Element.prototype.scrollIntoView = () => {};
  }
});

beforeEach(() => {
  mocks.navigate.mockReset();
  mocks.locationCalls.mockReset();
  mocks.pathname = "/t/acme";
  mocks.access = ADMIN;
  mocks.platform = false;
  mocks.tenants = [
    {
      id: "tnt_acme",
      slug: "acme",
      name: "Acme",
      status: "active",
      role: "tenant_admin",
      managed_project_ids: [],
    },
  ];
  useShellStore.setState({ commandOpen: true, lastConsolePath: null });
});

afterEach(() => {
  useShellStore.setState({ commandOpen: false });
  vi.restoreAllMocks();
});

function renderMenu() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <CommandMenu />
    </QueryClientProvider>,
  );
}

describe("CommandMenu merged sub-view aliases", () => {
  it("finds live diagnostics by health/cooldown keywords and navigates with view=health", async () => {
    const user = userEvent.setup();
    renderMenu();

    const input = await screen.findByRole("combobox");
    await fillInput(user, input, "健康");
    const item = await screen.findByRole("option", { name: "实时诊断" });
    await user.click(item);

    expect(mocks.navigate).toHaveBeenCalledWith({
      to: "/t/$tenantSlug/config/route-groups",
      params: { tenantSlug: "acme" },
      search: { view: "health" },
    });
  });

  it("navigates to PII masking and plugins drawer aliases via keyword-only terms with exact search params", async () => {
    const user = userEvent.setup();
    renderMenu();

    const input = await screen.findByRole("combobox");
    await fillInput(user, input, "敏感词");
    await user.click(await screen.findByRole("option", { name: "PII 脱敏" }));
    expect(mocks.navigate).toHaveBeenLastCalledWith({
      to: "/t/$tenantSlug/config/model-gateway-policies",
      params: { tenantSlug: "acme" },
      search: { tab: "pii" },
    });

    useShellStore.setState({ commandOpen: true });
    const input2 = await screen.findByRole("combobox");
    await user.clear(input2);
    await fillInput(user, input2, "外部连接器");
    await user.click(await screen.findByRole("option", { name: "模型网关插件" }));
    expect(mocks.navigate).toHaveBeenLastCalledWith({
      to: "/t/$tenantSlug/config/model-gateway",
      params: { tenantSlug: "acme" },
      search: { drawer: "plugins" },
    });
    useShellStore.setState({ commandOpen: true });
    const input3 = await screen.findByRole("combobox");
    await user.clear(input3);
    await fillInput(user, input3, "网关设置");
    await user.click(await screen.findByRole("option", { name: "模型网关设置" }));
    expect(mocks.navigate).toHaveBeenLastCalledWith({
      to: "/t/$tenantSlug/config/model-gateway",
      params: { tenantSlug: "acme" },
      search: { drawer: "settings" },
    });
  });

  it("hides admin-only gateway aliases from read-only auditors while keeping permitted pages", async () => {
    mocks.access = AUDITOR;
    renderMenu();

    await screen.findByRole("combobox");
    expect(await screen.findByRole("option", { name: "护栏策略" })).toBeVisible();
    expect(screen.queryByRole("option", { name: "实时诊断" })).toBeNull();
    expect(screen.queryByRole("option", { name: "PII 脱敏" })).toBeNull();
    expect(screen.queryByRole("option", { name: "模型网关插件" })).toBeNull();
    expect(screen.queryByRole("option", { name: "模型网关设置" })).toBeNull();
  });

  it("exposes platform gateway plugins alias via keyword-only search targeting /platform/settings?tab=gateway", async () => {
    const user = userEvent.setup();
    mocks.access = null;
    mocks.platform = true;
    renderMenu();

    const input = await screen.findByRole("combobox");
    await fillInput(user, input, "外部连接器");
    await user.click(await screen.findByRole("option", { name: "模型网关插件" }));

    expect(mocks.navigate).toHaveBeenCalledWith({
      to: "/platform/settings",
      search: { tab: "gateway" },
    });

    useShellStore.setState({ commandOpen: true });
    const input2 = await screen.findByRole("combobox");
    await user.clear(input2);
    await fillInput(user, input2, "热修");
    await user.click(await screen.findByRole("option", { name: "CLI 覆盖与紧急热修" }));
    expect(mocks.navigate).toHaveBeenLastCalledWith({
      to: "/platform/agents",
    });
  });

  it("finds tenant sub-tabs and regular leaves via bilingual keywords like sso and egress", async () => {
    const user = userEvent.setup();
    renderMenu();

    const input = await screen.findByRole("combobox");
    await fillInput(user, input, "sso");
    expect(screen.queryByRole("option", { name: "概览" })).toBeNull();
    await user.click(await screen.findByRole("option", { name: "企业单点登录（SSO）" }));
    expect(mocks.navigate).toHaveBeenLastCalledWith({
      to: "/t/$tenantSlug/settings",
      params: { tenantSlug: "acme" },
      search: { tab: "sso" },
    });

    useShellStore.setState({ commandOpen: true });
    const input2 = await screen.findByRole("combobox");
    await user.clear(input2);
    await fillInput(user, input2, "egress");
    await user.click(await screen.findByRole("option", { name: "出站放行审批" }));
    expect(mocks.navigate).toHaveBeenLastCalledWith({
      to: "/t/$tenantSlug/config/egress",
      params: { tenantSlug: "acme" },
      search: { tab: "requests", status: "pending" },
    });
  });

  it("hides customImagesPolicy from project admins who lack settings.view and preserves section on tenant switch", async () => {
    const user = userEvent.setup();
    mocks.access = {
      tenant: TENANT_REF,
      isSuperAdmin: false,
      tenantRole: "member",
      viaPlatform: false,
      managedProjectIds: ["prj_1"],
    };
    mocks.pathname = "/t/acme/projects";
    renderMenu();

    await screen.findByRole("combobox");
    expect(screen.queryByRole("option", { name: "镜像策略与默认镜像" })).toBeNull();

    await user.click(await screen.findByRole("option", { name: "Acme" }));
    expect(mocks.navigate).toHaveBeenCalledWith({
      to: "/t/$tenantSlug/projects",
      params: { tenantSlug: "acme" },
    });
  });

  it("shows Back to console in Pages group when opened from account pages", async () => {
    const user = userEvent.setup();
    mocks.access = null;
    mocks.platform = false;
    mocks.pathname = "/account/api-tokens";
    useShellStore.setState({ commandOpen: true, lastConsolePath: "/t/acme/users?q=alice" });
    renderMenu();

    const backOption = await screen.findByRole("option", { name: "返回控制台" });
    await user.click(backOption);
    expect(mocks.navigate).toHaveBeenCalledWith({
      to: "/t/acme/users",
      search: { q: "alice" },
    });
  });

  it("short-circuits closed state without calling useLocation and mounts on Cmd+K", async () => {
    const user = userEvent.setup();
    useShellStore.setState({ commandOpen: false });
    const { container } = renderMenu();

    expect(container.firstChild).toBeNull();
    expect(mocks.locationCalls).not.toHaveBeenCalled();

    await user.keyboard("{Meta>}k{/Meta}");
    expect(await screen.findByRole("combobox")).toBeVisible();
    expect(mocks.locationCalls).toHaveBeenCalled();
  });

  it("caps large tenant lists to 60 items while keeping deep matches searchable", async () => {
    const user = userEvent.setup();
    mocks.tenants = Array.from({ length: 150 }, (_, i) => ({
      id: `tnt_${i}`,
      slug: `tenant-${i}`,
      name: `Tenant Org ${i}`,
      status: "active",
      role: "tenant_admin",
      managed_project_ids: [],
    }));
    renderMenu();

    const input = await screen.findByRole("combobox");
    const tenantOptions = screen
      .getAllByRole("option")
      .filter((el) => el.textContent?.startsWith("Tenant Org "));
    expect(tenantOptions).toHaveLength(59);
    expect(screen.getByText(/60.*151/)).toBeVisible();

    await fillInput(user, input, "Tenant Org 142");
    const match = await screen.findByRole("option", { name: "Tenant Org 142" });
    await user.click(match);
    expect(mocks.navigate).toHaveBeenCalledWith({
      to: "/t/$tenantSlug",
      params: { tenantSlug: "tenant-142" },
    });
  });

  it("offers quick Create actions in tenant view and hides them from read-only auditors", async () => {
    const user = userEvent.setup();
    renderMenu();

    await screen.findByRole("combobox");
    await user.click(await screen.findByRole("option", { name: "新建实例" }));
    expect(mocks.navigate).toHaveBeenLastCalledWith({
      to: "/t/$tenantSlug/instances",
      params: { tenantSlug: "acme" },
      search: { create: true },
    });

    useShellStore.setState({ commandOpen: true });
    await user.click(await screen.findByRole("option", { name: "新建自定义镜像" }));
    expect(mocks.navigate).toHaveBeenLastCalledWith({
      to: "/t/$tenantSlug/config/custom-images/new",
      params: { tenantSlug: "acme" },
    });

    mocks.access = AUDITOR;
    useShellStore.setState({ commandOpen: true });
    await screen.findByRole("combobox");
    expect(screen.queryByRole("option", { name: "新建实例" })).toBeNull();
    expect(screen.queryByRole("option", { name: "新建自定义镜像" })).toBeNull();
  });

  it("hides New custom image while viaPlatform image build settings are pending or failed", async () => {
    mocks.access = {
      ...ADMIN,
      isSuperAdmin: true,
      tenantRole: null,
      viaPlatform: true,
    };
    vi.spyOn(api.platform, "getImageBuildSettings").mockImplementation(() => new Promise(() => {}));
    renderMenu();

    await screen.findByRole("combobox");
    expect(screen.queryByRole("option", { name: "新建自定义镜像" })).toBeNull();
  });
});

describe("CommandMenu legacy nav label search regression", () => {
  const LEGACY_ZH_LEAVES: Array<[keyof typeof zhNav.items, string]> = [
    ["dashboard", "概览"],
    ["projects", "项目"],
    ["users", "用户"],
    ["serviceAccounts", "服务账号"],
    ["targets", "机器"],
    ["nodes", "节点"],
    ["instances", "实例"],
    ["agents", "Agent 与接入策略"],
    ["agentEval", "Agent 评测（Eval）"],
    ["capabilities", "Skill、MCP 与插件"],
    ["secrets", "环境密钥"],
    ["customImages", "自定义镜像"],
    ["instanceClasses", "实例规格"],
    ["lifecycle", "生命周期策略"],
    ["egress", "网络出站策略"],
    ["usage", "用量"],
    ["quotas", "套餐与配额"],
    ["audit", "审计日志"],
    ["settings", "租户设置"],
    ["modelGateway", "供应商"],
    ["routeGroups", "路由组"],
    ["modelGatewayPolicies", "策略与防护"],
    ["modelVirtualKeys", "模型 API Key"],
    ["modelProviders", "兼容模式供应商"],
    ["overview", "平台概览"],
    ["tenants", "租户管理"],
    ["signupRequests", "注册申请"],
    ["allProjects", "全部项目"],
    ["allUsers", "全部用户"],
    ["plans", "套餐定义"],
    ["pool", "资源池"],
    ["agentCatalog", "Agent 目录"],
    ["runtimes", "Runtime 版本"],
    ["imageBuild", "镜像构建"],
    ["platformAudit", "跨租户审计"],
    ["systemSettings", "系统设置"],
  ];

  const LEGACY_EN_LEAVES: Array<[keyof typeof enNav.items, string]> = [
    ["dashboard", "Overview"],
    ["projects", "Projects"],
    ["users", "Users"],
    ["serviceAccounts", "Service accounts"],
    ["targets", "Machines"],
    ["nodes", "Nodes"],
    ["instances", "Instances"],
    ["agents", "Agents & Access Policy"],
    ["agentEval", "Agent Eval"],
    ["capabilities", "Skills, MCP & plugins"],
    ["secrets", "Environment secrets"],
    ["customImages", "Custom images"],
    ["instanceClasses", "Instance classes"],
    ["lifecycle", "Lifecycle policies"],
    ["egress", "Egress policy"],
    ["usage", "Usage"],
    ["quotas", "Plans & quotas"],
    ["audit", "Audit log"],
    ["settings", "Tenant settings"],
    ["modelGateway", "Providers"],
    ["routeGroups", "Route groups"],
    ["modelGatewayPolicies", "Policies & guardrails"],
    ["modelVirtualKeys", "Model API keys"],
    ["modelProviders", "Legacy providers"],
    ["overview", "Platform overview"],
    ["tenants", "Tenants"],
    ["signupRequests", "Signup requests"],
    ["allProjects", "All projects"],
    ["allUsers", "All users"],
    ["plans", "Plans"],
    ["pool", "Resource pool"],
    ["agentCatalog", "Agent catalog"],
    ["runtimes", "Runtime versions"],
    ["imageBuild", "Image builds"],
    ["platformAudit", "Cross-tenant audit"],
    ["systemSettings", "System settings"],
  ];

  it.each(LEGACY_ZH_LEAVES)("matches legacy zh-CN leaf %s (%s)", (key, legacyLabel) => {
    const title = zhNav.items[key];
    const keywords = (zhNav.commandKeywords as Record<string, string | undefined>)[key]
      ?.split(/\s+/)
      .filter(Boolean);
    expect(filterCommand(`page ${title}`, legacyLabel, keywords)).toBeGreaterThan(0);
  });

  it.each(LEGACY_EN_LEAVES)("matches legacy en-US leaf %s (%s)", (key, legacyLabel) => {
    const title = enNav.items[key];
    const keywords = (enNav.commandKeywords as Record<string, string | undefined>)[key]
      ?.split(/\s+/)
      .filter(Boolean);
    expect(filterCommand(`page ${title}`, legacyLabel, keywords)).toBeGreaterThan(0);
  });
});

describe("CommandMenu pre-normalized query & bucketed ranking boundaries", () => {
  const SCORE_CASES: Array<{
    name: string;
    value: string;
    keywords?: string[];
    search: string;
    expected: number;
  }> = [
    { name: "empty query", value: "page Overview", keywords: ["home"], search: "   ", expected: 1 },
    {
      name: "exact title",
      value: "page Overview",
      keywords: ["home"],
      search: "overview",
      expected: 1,
    },
    {
      name: "title prefix",
      value: "tenant Tenant Org 42",
      keywords: ["tenant-42"],
      search: "tenant org",
      expected: 0.95,
    },
    {
      name: "title substring",
      value: "tenant Acme Cloud Corp",
      keywords: ["acme-cloud"],
      search: "cloud",
      expected: 0.9,
    },
    {
      name: "exact keyword",
      value: "page Guardrails",
      keywords: ["policies", "pii masking"],
      search: "policies",
      expected: 0.85,
    },
    {
      name: "multi-token keyword prefixes",
      value: "page Guardrails",
      keywords: ["model gateway", "policies", "redaction"],
      search: "mod pol",
      expected: 0.75,
    },
    {
      name: "multi-token out-of-order title",
      value: "tenant Alpha Beta Gamma",
      keywords: ["slug-1"],
      search: "gamma alpha",
      expected: 0.7,
    },
    {
      name: "mixed title and keyword tokens",
      value: "tenant Alpha Corp",
      keywords: ["enterprise", "租户"],
      search: "alpha ent",
      expected: 0.5,
    },
    {
      name: "single-token keyword substring",
      value: "page Guardrails",
      keywords: ["redaction"],
      search: "dact",
      expected: 0.5,
    },
    {
      name: "no match",
      value: "tenant Alpha Corp",
      keywords: ["alpha-corp"],
      search: "alpha missing",
      expected: 0,
    },
  ];

  it.each(SCORE_CASES)(
    "scores $name consistently between filterCommand and pre-normalized pipeline",
    ({ value, keywords, search, expected }) => {
      const normalized = normalizeCommandSearch(value, keywords);
      const parsed = parseCommandQuery(search);
      expect(scoreNormalizedCommand(normalized, parsed)).toBe(expected);
      expect(filterCommand(value, search, keywords)).toBe(expected);
    },
  );

  it.each([
    { count: 0, expectedVisible: 0 },
    { count: 60, expectedVisible: 60 },
    { count: 61, expectedVisible: 60 },
    { count: 1000, expectedVisible: 60 },
  ])(
    "caps empty-search rankCommandEntries for $count items at $expectedVisible",
    ({ count, expectedVisible }) => {
      const entries = Array.from({ length: count }, (_, i) => ({
        id: `tnt_${i}`,
        search: normalizeCommandSearch(`tenant Tenant Org ${i}`, [`tenant-${i}`, "tenant"]),
      }));
      const res = rankCommandEntries(entries, parseCommandQuery(""));
      expect(res.visible).toHaveLength(expectedVisible);
      expect(res.total).toBe(count);
    },
  );

  it.each([
    { label: "limit=0", limit: 0, expectedVisible: 0 },
    { label: "limit=-3", limit: -3, expectedVisible: 0 },
    { label: "limit=-Infinity", limit: Number.NEGATIVE_INFINITY, expectedVisible: 0 },
    { label: "limit=0.5", limit: 0.5, expectedVisible: 0 },
    { label: "limit=NaN (fallback)", limit: Number.NaN, expectedVisible: 60 },
    { label: "limit=undefined (fallback)", limit: undefined, expectedVisible: 60 },
    { label: "limit=Infinity (uncapped)", limit: Number.POSITIVE_INFINITY, expectedVisible: 65 },
  ])(
    "handles $label in rankCommandEntries for both empty and matching queries",
    ({ limit, expectedVisible }) => {
      const entries = Array.from({ length: 65 }, (_, i) => ({
        id: `tnt_${i}`,
        search: normalizeCommandSearch(`tenant Tenant Org ${i}`, [`tenant-${i}`, "tenant"]),
      }));

      const emptyRes = rankCommandEntries(entries, parseCommandQuery(""), limit);
      expect(emptyRes.visible).toHaveLength(expectedVisible);
      expect(emptyRes.total).toBe(65);

      const queryRes = rankCommandEntries(entries, parseCommandQuery("tenant"), limit);
      expect(queryRes.visible).toHaveLength(expectedVisible);
      expect(queryRes.total).toBe(65);
    },
  );

  it("matches full sort ordering across all score tiers and preserves stable tie-breaking", () => {
    const raw = [
      { id: "mix_1", value: "tenant Beta Corp", keywords: ["alpha-tag"] },
      { id: "title_tokens", value: "tenant Corp Alpha Beta", keywords: ["x"] },
      { id: "kw_prefix", value: "tenant Unrelated", keywords: ["alpha-one", "beta-two"] },
      { id: "title_sub", value: "tenant Super Alpha Beta X", keywords: ["y"] },
      { id: "title_prefix", value: "tenant Alpha Beta Extra", keywords: ["z"] },
      { id: "exact_1", value: "tenant Alpha Beta", keywords: ["w"] },
      { id: "exact_2", value: "tenant Alpha Beta", keywords: ["w2"] },
      { id: "miss", value: "tenant Gamma", keywords: ["delta"] },
    ];
    const entries = raw.map((item) => ({
      ...item,
      search: normalizeCommandSearch(item.value, item.keywords),
    }));
    const query = "alpha beta";
    const ranked = rankCommandEntries(entries, parseCommandQuery(query), 60);
    const expectedOrder = raw
      .map((item, idx) => ({
        id: item.id,
        idx,
        score: filterCommand(item.value, query, item.keywords),
      }))
      .filter((x) => x.score > 0)
      .sort((a, b) => (b.score !== a.score ? b.score - a.score : a.idx - b.idx))
      .map((x) => x.id);
    expect(ranked.total).toBe(expectedOrder.length);
    expect(ranked.visible.map((e) => e.id)).toEqual(expectedOrder);
  });

  it("handles multi-token search across 1000 tenants in CommandMenu without losing deep matches", async () => {
    const user = userEvent.setup();
    mocks.tenants = Array.from({ length: 1000 }, (_, i) => ({
      id: `tnt_${i}`,
      slug: `org-slug-${i}`,
      name: `Tenant Org ${i}`,
      status: "active",
      role: "tenant_admin",
      managed_project_ids: [],
    }));
    renderMenu();

    const input = await screen.findByRole("combobox");
    await fillInput(user, input, "org 987");
    const match = await screen.findByRole("option", { name: "Tenant Org 987" });
    await user.click(match);
    expect(mocks.navigate).toHaveBeenCalledWith({
      to: "/t/$tenantSlug",
      params: { tenantSlug: "org-slug-987" },
    });
  });

  it("navigates across visible options with ArrowDown and selects via Enter cleanly", async () => {
    const user = userEvent.setup();
    mocks.tenants = Array.from({ length: 120 }, (_, i) => ({
      id: `tnt_${i}`,
      slug: `org-slug-${i}`,
      name: `Tenant Org ${i}`,
      status: "active",
      role: "tenant_admin",
      managed_project_ids: [],
    }));
    renderMenu();

    const input = await screen.findByRole("combobox");
    await fillInput(user, input, "Tenant Org 11");
    const options = await screen.findAllByRole("option");
    expect(options.length).toBeGreaterThanOrEqual(2);

    await user.keyboard("{ArrowDown}{Enter}");
    expect(mocks.navigate).toHaveBeenCalledTimes(1);
  });

  it("assigns distinct cmdk values to same-name tenants so ArrowDown + Enter selects the second tenant", async () => {
    const user = userEvent.setup();
    mocks.tenants = [
      {
        id: "tnt_same_1",
        slug: "same-first",
        name: "Same",
        status: "active",
        role: "tenant_admin",
        managed_project_ids: [],
      },
      {
        id: "tnt_same_2",
        slug: "same-second",
        name: "Same",
        status: "active",
        role: "tenant_admin",
        managed_project_ids: [],
      },
    ];
    renderMenu();

    const input = await screen.findByRole("combobox");
    await fillInput(user, input, "Same");
    const options = await screen.findAllByRole("option", { name: "Same" });
    expect(options).toHaveLength(2);
    expect(options[0]).toHaveAttribute("aria-selected", "true");
    expect(options[1]).toHaveAttribute("aria-selected", "false");

    await user.keyboard("{ArrowDown}");
    expect(options[0]).toHaveAttribute("aria-selected", "false");
    expect(options[1]).toHaveAttribute("aria-selected", "true");

    await user.keyboard("{Enter}");
    expect(mocks.navigate).toHaveBeenCalledWith({
      to: "/t/$tenantSlug",
      params: { tenantSlug: "same-second" },
    });
  });
});
