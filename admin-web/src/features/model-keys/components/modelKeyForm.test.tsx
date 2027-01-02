import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { useForm } from "react-hook-form";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api } from "~/api/client";
import type { ModelVirtualKey } from "~/features/model-keys/api";
import { CreateModelKeyDialog } from "~/features/model-keys/components/CreateModelKeyDialog";
import { EditModelKeyDialog } from "~/features/model-keys/components/EditModelKeyDialog";
import { ModelKeyPolicyBanner } from "~/features/model-keys/components/ModelKeyPolicyBanner";
import {
  collectModelAndRouteGroupOptions,
  compileModelPatternMatcher,
  filterBindableInstances,
  matchModelPattern,
  MAX_ROUTE_GROUPS,
  ModelKeyFormFields,
  type ModelKeySharedFormValues,
  type ModelOption,
  parseNonNegativeFloat,
  parseNonNegativeInt,
  parseOptionalPositiveFloat,
  parseOptionalPositiveInt,
  type RouteGroupOption,
  toggleStringItem,
} from "~/features/model-keys/components/modelKeyForm";
import { i18n } from "~/i18n";

afterEach(() => vi.restoreAllMocks());

function makeClient() {
  return new QueryClient({ defaultOptions: { queries: { retry: false } } });
}

function makeModels(count: number) {
  return Array.from({ length: count }, (_, idx) => ({
    protocol: "anthropic" as const,
    slug: `model-${idx + 1}`,
    name: `Model ${idx + 1}`,
    route_group_id: `mrg_${idx + 1}`,
  }));
}

function makeModelKey(overrides: Partial<ModelVirtualKey> = {}): ModelVirtualKey {
  return {
    id: "mvk_1",
    name: "dev-key",
    last4: "abcd",
    project_id: "prj_1",
    project_name: "Project Alpha",
    user_id: "usr_1",
    user_email: "dev@acme.test",
    model_patterns: [],
    route_group_ids: [],
    status: "active",
    created_at: "2026-01-01T00:00:00Z",
    expires_at: "2026-04-01T00:00:00Z",
    ...overrides,
  } as ModelVirtualKey;
}

describe("modelKeyForm helpers", () => {
  it("parses non-negative and optional positive floats consistently", () => {
    expect(parseNonNegativeFloat("", 100)).toBe(0);
    expect(parseNonNegativeFloat("0", 100)).toBe(0);
    expect(parseNonNegativeFloat("0.0001", 100)).toBe(0.0001);
    expect(parseNonNegativeFloat("0.00001", 100)).toBeNull();
    expect(parseNonNegativeFloat("-1", 100)).toBeNull();
    expect(parseNonNegativeFloat("101", 100)).toBeNull();
    expect(parseNonNegativeFloat("abc", 100)).toBeNull();

    expect(parseOptionalPositiveFloat("", 100)).toBeUndefined();
    expect(parseOptionalPositiveFloat("0", 100)).toBeUndefined();
    expect(parseOptionalPositiveFloat("12.5", 100)).toBe(12.5);
    expect(parseOptionalPositiveFloat("-1", 100)).toBeNull();
  });

  it("parses non-negative and optional positive ints consistently", () => {
    expect(parseNonNegativeInt("", 1000)).toBe(0);
    expect(parseNonNegativeInt("0", 1000)).toBe(0);
    expect(parseNonNegativeInt("42", 1000)).toBe(42);
    expect(parseNonNegativeInt("1.5", 1000)).toBeNull();
    expect(parseNonNegativeInt("-2", 1000)).toBeNull();
    expect(parseNonNegativeInt("1001", 1000)).toBeNull();

    expect(parseOptionalPositiveInt("", 1000)).toBeUndefined();
    expect(parseOptionalPositiveInt("0", 1000)).toBeUndefined();
    expect(parseOptionalPositiveInt("8", 1000)).toBe(8);
    expect(parseOptionalPositiveInt("1.5", 1000)).toBeNull();
  });

  it("deduplicates models, preserves extra route group ids, filters inactive instances, and toggles items", () => {
    expect(
      collectModelAndRouteGroupOptions(
        [
          { slug: "claude-sonnet", name: "Claude Sonnet", route_group_id: "mrg_1" },
          { slug: "claude-sonnet", name: "Claude Sonnet", route_group_id: "mrg_1" },
          { slug: "gpt-5", route_group_id: "mrg_2" },
        ],
        ["mrg_legacy"],
      ),
    ).toEqual({
      availableModels: [
        { slug: "claude-sonnet", name: "Claude Sonnet" },
        { slug: "gpt-5", name: undefined },
      ],
      availableRouteGroups: [
        { id: "mrg_1", slug: "claude-sonnet", name: "Claude Sonnet" },
        { id: "mrg_2", slug: "gpt-5", name: undefined },
        { id: "mrg_legacy", slug: "mrg_legacy" },
      ],
    });

    expect(
      filterBindableInstances([
        { id: "ins_1", name: "active", state: "running" },
        { id: "ins_2", name: "old", state: "archived" },
        { id: "ins_3", name: "gone", state: "purged" },
        { id: "ins_4", name: "del", state: "deleting" },
      ]),
    ).toEqual([{ id: "ins_1", name: "active", state: "running" }]);

    expect(toggleStringItem(["a", "b"], "b")).toEqual(["a"]);
    expect(toggleStringItem(["a"], "b")).toEqual(["a", "b"]);
  });
});

describe("CreateModelKeyDialog", () => {
  it("shows routeGroupsMax error when more than 20 route groups are selected and blocks submit until reduced", async () => {
    const user = userEvent.setup();
    const onCreate = vi.fn().mockResolvedValue({
      token: "ogvk.test",
      endpoints: {
        anthropic: "https://gw.example.com/m/anthropic",
        responses: "https://gw.example.com/m/responses",
        chat: "https://gw.example.com/m/chat",
      },
    });
    vi.spyOn(api.me, "get").mockResolvedValue({ user: { id: "usr_1" } } as never);
    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [{ id: "prj_1", name: "Project Alpha", status: "active" }],
    } as never);
    vi.spyOn(api.modelVirtualKeys, "listMyModelKeyModels").mockResolvedValue({
      items: makeModels(MAX_ROUTE_GROUPS + 1),
    } as never);
    vi.spyOn(api.instances, "list").mockResolvedValue({ items: [] } as never);

    render(
      <QueryClientProvider client={makeClient()}>
        <CreateModelKeyDialog
          tenant="acme"
          defaultTTLDays={30}
          maxTTLDays={90}
          onCreate={onCreate}
          onClose={() => {}}
        />
      </QueryClientProvider>,
    );

    await user.click(await screen.findByRole("combobox", { name: "项目" }));
    await user.click(await screen.findByRole("option", { name: "Project Alpha" }));

    await screen.findByText(`mrg_${MAX_ROUTE_GROUPS + 1}`);
    const checkboxes = screen.getAllByRole("checkbox");
    expect(checkboxes).toHaveLength(MAX_ROUTE_GROUPS + 1);
    const extraCheckbox = checkboxes[MAX_ROUTE_GROUPS];
    if (!extraCheckbox) throw new Error("expected extra route group checkbox");
    for (const checkbox of checkboxes.slice(0, MAX_ROUTE_GROUPS)) {
      fireEvent.click(checkbox);
    }
    await user.click(extraCheckbox);

    const errorMessage = await screen.findByText(`最多只能选择 ${MAX_ROUTE_GROUPS} 个路由组。`);
    expect(errorMessage).toBeVisible();
    expect(errorMessage.closest("[data-invalid='true']")).not.toBeNull();
    expect(screen.getByLabelText("最大并发数")).toHaveAttribute("min", "0");

    await user.click(screen.getByRole("button", { name: "创建" }));
    expect(onCreate).not.toHaveBeenCalled();

    await user.click(extraCheckbox);
    await waitFor(() =>
      expect(screen.queryByText(`最多只能选择 ${MAX_ROUTE_GROUPS} 个路由组。`)).toBeNull(),
    );

    await user.click(screen.getByRole("button", { name: "创建" }));
    await waitFor(() => expect(onCreate).toHaveBeenCalledTimes(1));
    expect(onCreate.mock.calls[0]?.[0]?.route_group_ids).toHaveLength(MAX_ROUTE_GROUPS);
  });

  it("defers projects and instances fetches until their pickers open and avoids cold meQuery double-fetch", async () => {
    const user = userEvent.setup();
    let resolveMe!: (val: unknown) => void;
    vi.spyOn(api.me, "get").mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveMe = resolve;
        }) as never,
    );
    const listProjects = vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [{ id: "prj_1", name: "Project Alpha", status: "active" }],
    } as never);
    const listModels = vi.spyOn(api.modelVirtualKeys, "listMyModelKeyModels").mockResolvedValue({
      items: makeModels(2),
    } as never);
    const listInstances = vi.spyOn(api.instances, "list").mockResolvedValue({
      items: [{ id: "ins_123456", name: "dev-box", state: "running" }],
    } as never);

    render(
      <QueryClientProvider client={makeClient()}>
        <CreateModelKeyDialog
          tenant="acme"
          defaultTTLDays={30}
          maxTTLDays={90}
          onCreate={vi.fn()}
          onClose={() => {}}
        />
      </QueryClientProvider>,
    );

    const projectCombobox = await screen.findByRole("combobox", { name: "项目" });
    expect(listProjects).not.toHaveBeenCalled();
    expect(listModels).not.toHaveBeenCalled();
    expect(listInstances).not.toHaveBeenCalled();

    await user.click(projectCombobox);
    await waitFor(() => expect(listProjects).toHaveBeenCalledTimes(1));
    await user.click(await screen.findByRole("option", { name: "Project Alpha" }));

    expect(listModels).not.toHaveBeenCalled();
    expect(listInstances).not.toHaveBeenCalled();

    resolveMe({ user: { id: "usr_1" } });
    await waitFor(() => expect(listModels).toHaveBeenCalledTimes(1));
    expect(listInstances).not.toHaveBeenCalled();

    await user.click(screen.getByRole("combobox", { name: "绑定实例" }));
    await waitFor(() => expect(listInstances).toHaveBeenCalledTimes(1));
    expect(listInstances).toHaveBeenCalledWith(
      expect.objectContaining({
        query: expect.objectContaining({ project_id: "prj_1", scope: "mine" }),
      }),
    );
  });
});

describe("EditModelKeyDialog", () => {
  it("shows routeGroupsMax error when selecting 21st group and marks instance changes dirty", async () => {
    const user = userEvent.setup();
    const onSave = vi.fn().mockResolvedValue(undefined);
    const onClose = vi.fn();
    const existingIds = Array.from({ length: MAX_ROUTE_GROUPS }, (_, i) => `mrg_${i + 1}`);
    vi.spyOn(api.me, "get").mockResolvedValue({ user: { id: "usr_1" } } as never);
    vi.spyOn(api.modelVirtualKeys, "listMyModelKeyModels").mockResolvedValue({
      items: makeModels(MAX_ROUTE_GROUPS + 1),
    } as never);
    vi.spyOn(api.instances, "list").mockResolvedValue({
      items: [{ id: "ins_123456", name: "dev-box", state: "running" }],
    } as never);

    render(
      <QueryClientProvider client={makeClient()}>
        <EditModelKeyDialog
          tenant="acme"
          modelKey={makeModelKey({ route_group_ids: existingIds })}
          allowInstancePicker
          onSave={onSave}
          onClose={onClose}
        />
      </QueryClientProvider>,
    );

    await screen.findByText(`mrg_${MAX_ROUTE_GROUPS + 1}`);
    const checkboxes = screen.getAllByRole("checkbox");
    expect(checkboxes).toHaveLength(MAX_ROUTE_GROUPS + 1);
    const extraCheckbox = checkboxes[MAX_ROUTE_GROUPS];
    if (!extraCheckbox) throw new Error("expected extra route group checkbox");
    await user.click(extraCheckbox);

    const errorMessage = await screen.findByText(`最多只能选择 ${MAX_ROUTE_GROUPS} 个路由组。`);
    expect(errorMessage).toBeVisible();
    expect(errorMessage.closest("[data-invalid='true']")).not.toBeNull();

    await user.click(screen.getByRole("button", { name: "保存" }));
    expect(onSave).not.toHaveBeenCalled();

    await user.click(extraCheckbox);
    await waitFor(() =>
      expect(screen.queryByText(`最多只能选择 ${MAX_ROUTE_GROUPS} 个路由组。`)).toBeNull(),
    );

    await user.click(screen.getByRole("combobox", { name: "绑定实例" }));
    await user.click(await screen.findByRole("option", { name: "dev-box (123456)" }));

    await user.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(onSave).toHaveBeenCalledTimes(1));
    expect(onSave.mock.calls[0]?.[0]?.instance_id).toBe("ins_123456");
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("avoids cold meQuery double-fetch and lazy-loads instances and tenant route groups only on interaction", async () => {
    const user = userEvent.setup();
    let resolveMe!: (val: unknown) => void;
    vi.spyOn(api.me, "get").mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveMe = resolve;
        }) as never,
    );
    const listModels = vi.spyOn(api.modelVirtualKeys, "listMyModelKeyModels").mockResolvedValue({
      items: makeModels(2),
    } as never);
    const listInstances = vi.spyOn(api.instances, "list").mockResolvedValue({
      items: [{ id: "ins_123456", name: "dev-box", state: "running" }],
    } as never);
    const listRouteGroups = vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({
      items: [
        {
          id: "mrg_1",
          name: "Claude Sonnet",
          model_slug: "claude-sonnet",
          status: "published",
          allowed_project_ids: [],
        },
      ],
    } as never);

    const { unmount } = render(
      <QueryClientProvider client={makeClient()}>
        <EditModelKeyDialog
          tenant="acme"
          modelKey={makeModelKey({ instance_id: "ins_existing" })}
          allowInstancePicker
          onSave={vi.fn()}
          onClose={vi.fn()}
        />
      </QueryClientProvider>,
    );

    const instanceBox = await screen.findByRole("combobox", { name: "绑定实例" });
    expect(instanceBox).toHaveTextContent("ins_existing");
    expect(listModels).not.toHaveBeenCalled();
    expect(listInstances).not.toHaveBeenCalled();

    resolveMe({ user: { id: "usr_1" } });
    await waitFor(() => expect(listModels).toHaveBeenCalledTimes(1));
    expect(listInstances).not.toHaveBeenCalled();

    await user.click(instanceBox);
    await waitFor(() => expect(listInstances).toHaveBeenCalledTimes(1));
    expect(listInstances).toHaveBeenCalledWith(
      expect.objectContaining({
        query: expect.objectContaining({ project_id: "prj_1", scope: "mine" }),
      }),
    );
    unmount();

    render(
      <QueryClientProvider client={makeClient()}>
        <EditModelKeyDialog
          tenant="acme"
          scope="tenant"
          modelKey={makeModelKey({ route_group_ids: ["mrg_legacy"] })}
          onSave={vi.fn()}
          onClose={vi.fn()}
        />
      </QueryClientProvider>,
    );

    expect((await screen.findAllByText("mrg_legacy")).length).toBeGreaterThan(0);
    expect(listRouteGroups).not.toHaveBeenCalled();

    await user.click(screen.getByRole("button", { name: "路由组限制" }));
    await waitFor(() => expect(listRouteGroups).toHaveBeenCalledTimes(1));
    expect(await screen.findByText("mrg_1")).toBeInTheDocument();
  });
});

describe("ModelKeyPolicyBanner", () => {
  it("renders gateway unavailable alert, policy-off alert with action, and policy summary badges", () => {
    const { rerender } = render(
      <ModelKeyPolicyBanner
        policy={{
          enabled: true,
          gateway_available: false,
          default_ttl_days: 30,
          max_ttl_days: 90,
        }}
        policyOffMessage="Policy off"
      />,
    );
    expect(screen.getByText("平台未开放在实例外使用模型网关，请联系平台管理员。")).toBeVisible();

    rerender(
      <ModelKeyPolicyBanner
        policy={{
          enabled: false,
          gateway_available: true,
          default_ttl_days: 30,
          max_ttl_days: 90,
        }}
        policyOffMessage="Tenant policy off message"
        policyOffAction={<button type="button">Enable</button>}
      />,
    );
    expect(screen.getByText("Tenant policy off message")).toBeVisible();
    expect(screen.getByRole("button", { name: "Enable" })).toBeVisible();

    rerender(
      <ModelKeyPolicyBanner
        policy={{
          enabled: true,
          gateway_available: true,
          default_ttl_days: 30,
          max_ttl_days: 90,
          member_limit: 20,
          issuers: "all_members",
        }}
        policyOffMessage="Policy off"
      />,
    );
    expect(screen.getByText("允许全部成员签发")).toBeVisible();
    expect(screen.getByText("每人上限 20 个 Key")).toBeVisible();
    expect(screen.getByText("默认有效期 30 天（最长 90 天）")).toBeVisible();
  });
});

function makeIndexedModelOptions(count: number): ModelOption[] {
  return Array.from({ length: count }, (_, idx) => ({
    slug: `model-${idx + 1}`,
    name: `Display Model ${idx + 1}`,
  }));
}

function makeIndexedRouteGroupOptions(count: number): RouteGroupOption[] {
  return Array.from({ length: count }, (_, idx) => ({
    id: `mrg_${idx + 1}`,
    slug: `route-${idx + 1}`,
    name: `Route Display ${idx + 1}`,
  }));
}

function ModelKeyFieldsHarness({
  availableModels,
  availableRouteGroups,
  initialPatterns = [],
  initialRouteGroups = [],
  disabled = false,
  onToggleModelSlug,
  onToggleRouteGroup,
  onSubmit = () => {},
}: {
  availableModels: ModelOption[];
  availableRouteGroups: RouteGroupOption[];
  initialPatterns?: string[];
  initialRouteGroups?: string[];
  disabled?: boolean;
  onToggleModelSlug?: (slug: string) => void;
  onToggleRouteGroup?: (groupId: string) => void;
  onSubmit?: () => void;
}) {
  const [patterns, setPatterns] = useState(initialPatterns);
  const [routeGroups, setRouteGroups] = useState(initialRouteGroups);
  const form = useForm<ModelKeySharedFormValues>({
    defaultValues: {
      name: "",
      model_patterns: initialPatterns.join(", "),
      route_group_ids: initialRouteGroups,
      instance_id: "",
      budget_usd_daily: "",
      budget_usd_monthly: "",
      budget_tokens_daily: "",
      max_concurrency: "",
    },
  });
  return (
    <form
      onSubmit={(e) => {
        e.preventDefault();
        onSubmit();
      }}
    >
      <ModelKeyFormFields
        id="boundary"
        disabled={disabled}
        errors={form.formState.errors}
        register={(name) => form.register(name)}
        availableModels={availableModels}
        availableRouteGroups={availableRouteGroups}
        selectedPatterns={patterns}
        selectedRouteGroupIds={routeGroups}
        onToggleModelSlug={(slug) => {
          onToggleModelSlug?.(slug);
          setPatterns((prev) => toggleStringItem(prev, slug));
        }}
        onToggleRouteGroup={(groupId) => {
          onToggleRouteGroup?.(groupId);
          setRouteGroups((prev) => toggleStringItem(prev, groupId));
        }}
      />
    </form>
  );
}

describe("model pattern matcher boundary matrix", () => {
  it.each([
    ["exact match", "gpt-5", "gpt-5", true],
    ["exact mismatch", "gpt-5", "gpt-5-mini", false],
    ["exact case sensitive", "GPT-5", "gpt-5", false],
    ["prefix wildcard", "claude-*", "claude-sonnet", true],
    ["prefix wildcard case sensitive", "Claude-*", "claude-sonnet", false],
    ["scoped wildcard", "openai/*", "openai/gpt-4o", true],
    ["scoped wildcard empty suffix", "openai/*", "openai/", true],
    ["scoped wildcard rejects nested slash", "openai/*", "openai/sub/gpt-4o", false],
    ["bare star matches flat slug", "*", "gpt-5", true],
    ["bare star rejects slash", "*", "openai/gpt-4o", false],
    ["bare star rejects lone slash", "*", "/", false],
    ["suffix wildcard flat", "*-mini", "gpt-5-mini", true],
    ["suffix wildcard rejects slash", "*-mini", "openai/gpt-5-mini", false],
    ["leading star with slash", "*/gpt-5", "openai/gpt-5", true],
    ["leading star with extra slash", "*/gpt-5", "a/b/gpt-5", false],
    ["character class match", "gpt-[45]*", "gpt-5-mini", true],
    ["character class mismatch", "gpt-[45]*", "gpt-3.5", false],
    ["character class explicit slash", "[a/c]", "/", true],
    ["character class range containing slash", "[.-0]", "/", true],
    ["character class non-slash range excludes slash", "[a-z]", "/", false],
    ["negated class match", "[^a-c]x", "dx", true],
    ["negated class excludes range", "[^a-c]x", "bx", false],
    ["negated class matches lone slash", "[^a-c]", "/", true],
    ["negated class matches slash", "[^a-c]x", "/x", true],
    ["negated slash class excludes slash", "[^/]", "/", false],
    ["negated slash class matches non-slash", "[^/]", "a", true],
    ["wildcard before slash class matches across slash", "*[a/c]*", "x/y", true],
    ["wildcard before slash class greedy chunk parity", "*[a/c]*", "a/b", false],
    ["wildcard before negated class greedy chunk parity", "*[^a]*b", "x/yb", false],
    ["single char wildcard", "gpt-?", "gpt-5", true],
    ["single char wildcard rejects slash", "gpt-?", "gpt-/", false],
    ["bare question rejects slash", "?", "/", false],
    ["escaped metacharacter", "a\\*b", "a*b", true],
    ["escaped metacharacter literal only", "a\\*b", "axb", false],
    ["escaped slash", "a\\/b", "a/b", true],
    ["escaped closing bracket in class", "[\\]]", "]", true],
    ["escaped hyphen in class", "[a\\-]", "-", true],
    ["escaped backslash in class", "[\\\\]", "\\", true],
    ["literal open bracket in class", "a[[]", "a[", true],
    ["literal caret mid-class", "[a^b]", "^", true],
    ["negated caret class", "[^^]", "^", false],
    ["literal star in class", "[*]", "*", true],
    ["literal star in class rejects non-star", "[*]", "a", false],
    ["reversed range empty match", "[z-a]", "m", false],
    ["negated reversed range matches slash", "[^z-a]", "/", true],
    ["double star matches flat segment", "a**b", "axb", true],
    ["double star rejects slash", "a**b", "a/b", false],
    ["multi star", "a*b*c", "a1b2b3c", true],
    ["multi star rejects slash", "a*b*c", "a1b/2c", false],
    ["non-ASCII unicode question wildcard with surrogate pair", "模型-?", "模型-😀", true],
    ["non-ASCII unicode range match", "[α-ω]", "β", true],
    ["surrogate pair emoji range match", "[😀-😅]", "😄", true],
    ["surrogate pair emoji range mismatch", "[😀-😅]", "😎", false],
    ["empty class returns false", "[]", "a", false],
    ["empty negated class returns false", "[^]", "a", false],
    ["dangling range start returns false", "[-a]", "a", false],
    ["dangling range end returns false", "[a-]", "a", false],
    ["chained range returns false", "[a-b-c]", "b", false],
    ["malformed bracket returns false", "claude-[", "claude-[", false],
    ["trailing escape returns false", "claude\\", "claude\\", false],
  ])("%s: %s vs %s -> %s", (_label, pattern, slug, expected) => {
    expect(matchModelPattern(pattern, slug)).toBe(expected);
  });

  it("indexes exact patterns in O(1) literalSet and compiles only unique wildcards", () => {
    const exactOnly = compileModelPatternMatcher(["gpt-5", "gpt-5", "claude-sonnet"]);
    expect(exactOnly.hasWildcards).toBe(false);
    expect(exactOnly.wildcardCount).toBe(0);
    expect(exactOnly.literalSet.has("gpt-5")).toBe(true);
    expect(exactOnly.literalSet.has("GPT-5")).toBe(false);
    expect(exactOnly.matchesWildcard("gpt-5")).toBe(false);

    const mixed = compileModelPatternMatcher([
      "gpt-5",
      "gpt-5",
      "openai/*",
      "openai/*",
      "claude-*",
      "",
    ]);
    expect(mixed.hasWildcards).toBe(true);
    expect(mixed.wildcardCount).toBe(2);
    expect(mixed.literalSet.size).toBe(3);
    expect(mixed.matchesWildcard("openai/gpt-4o")).toBe(true);
    expect(mixed.matchesWildcard("claude-haiku")).toBe(true);
    expect(mixed.matchesWildcard("OpenAI/gpt-4o")).toBe(false);
  });
});

describe("ModelKeyFormFields boundary matrix", () => {
  it.each([0, 1, 60, 61, 1000, 5000])(
    "bounds rendered models and route groups for N=%i and paginates with Show more",
    async (count) => {
      const user = userEvent.setup();
      render(
        <ModelKeyFieldsHarness
          availableModels={makeIndexedModelOptions(count)}
          availableRouteGroups={makeIndexedRouteGroupOptions(count)}
        />,
      );

      const expectedInitial = Math.min(count, 60);
      const modelChips = screen.queryAllByRole("button", { name: /^model-\d+$/ });
      const groupCheckboxes = screen.queryAllByRole("checkbox");
      expect(modelChips).toHaveLength(expectedInitial);
      expect(groupCheckboxes).toHaveLength(expectedInitial);

      const showMoreButtons = screen.queryAllByRole("button", {
        name: i18n.t("common:actions.showMore"),
      });
      if (count <= 60) {
        expect(showMoreButtons).toHaveLength(0);
      } else {
        expect(showMoreButtons).toHaveLength(2);
        await user.click(showMoreButtons[0]!);
        expect(screen.getAllByRole("button", { name: /^model-\d+$/ })).toHaveLength(
          Math.min(count, 120),
        );
        await user.click(showMoreButtons[1]!);
        expect(screen.getAllByRole("checkbox")).toHaveLength(Math.min(count, 120));
        if (count === 61) {
          expect(
            screen.queryAllByRole("button", { name: i18n.t("common:actions.showMore") }),
          ).toHaveLength(0);
        }
      }
    },
  );

  it("handles exact, wildcard, duplicate/mixed, and case-sensitive patterns without exceeding the cap", () => {
    const models: ModelOption[] = [
      { slug: "openai/gpt-4o", name: "GPT-4o" },
      { slug: "OpenAI/gpt-4o", name: "Upper GPT-4o" },
      { slug: "gpt-5", name: "GPT 5" },
      { slug: "claude-sonnet", name: "Claude Sonnet" },
      ...makeIndexedModelOptions(500),
    ];

    const { rerender } = render(
      <ModelKeyFieldsHarness
        availableModels={models}
        availableRouteGroups={[]}
        initialPatterns={["gpt-5", "gpt-5", "openai/*", "openai/*"]}
      />,
    );

    const exactBtn = screen.getByRole("button", { name: "gpt-5" });
    expect(exactBtn).toHaveAttribute("aria-pressed", "true");
    expect(exactBtn).not.toHaveAttribute("data-pattern-matched");

    const wildcardBtn = screen.getByRole("button", { name: "openai/gpt-4o" });
    expect(wildcardBtn).toHaveAttribute("aria-pressed", "false");
    expect(wildcardBtn).toHaveAttribute("data-pattern-matched", "true");

    const wrongCaseBtn = screen.getByRole("button", { name: "OpenAI/gpt-4o" });
    expect(wrongCaseBtn).toHaveAttribute("aria-pressed", "false");
    expect(wrongCaseBtn).not.toHaveAttribute("data-pattern-matched");

    const unmatchedBtn = screen.getByRole("button", { name: "claude-sonnet" });
    expect(unmatchedBtn).toHaveAttribute("aria-pressed", "false");
    expect(unmatchedBtn).not.toHaveAttribute("data-pattern-matched");

    rerender(
      <ModelKeyFieldsHarness
        key="star-pattern"
        availableModels={makeIndexedModelOptions(5000)}
        availableRouteGroups={[]}
        initialPatterns={["*"]}
      />,
    );
    const starChips = screen.getAllByRole("button", { name: /^model-\d+$/ });
    expect(starChips).toHaveLength(60);
    expect(starChips[0]).toHaveAttribute("data-pattern-matched", "true");
    expect(starChips[0]).toHaveAttribute("aria-pressed", "false");
  });

  it("pins and toggles selected model slugs and route groups located beyond the 60-item cap", async () => {
    const user = userEvent.setup();
    const onToggleModelSlug = vi.fn();
    const onToggleRouteGroup = vi.fn();

    render(
      <ModelKeyFieldsHarness
        availableModels={makeIndexedModelOptions(5000)}
        availableRouteGroups={makeIndexedRouteGroupOptions(5000)}
        initialPatterns={["model-4999"]}
        initialRouteGroups={["mrg_4999"]}
        onToggleModelSlug={onToggleModelSlug}
        onToggleRouteGroup={onToggleRouteGroup}
      />,
    );

    const pinnedModel = screen.getByRole("button", { name: "model-4999" });
    expect(pinnedModel).toHaveAttribute("aria-pressed", "true");
    expect(screen.getAllByRole("button", { name: /^model-\d+$/ })).toHaveLength(60);

    await user.click(pinnedModel);
    expect(onToggleModelSlug).toHaveBeenCalledWith("model-4999");
    expect(screen.queryByRole("button", { name: "model-4999" })).toBeNull();

    const pinnedGroupLabel = screen.getByText("mrg_4999").closest("label");
    if (!pinnedGroupLabel) throw new Error("expected pinned route group label");
    const pinnedCheckbox = pinnedGroupLabel.querySelector("[role='checkbox']") as HTMLElement;
    expect(pinnedCheckbox).toHaveAttribute("aria-checked", "true");
    expect(screen.getAllByRole("checkbox")).toHaveLength(60);

    await user.click(pinnedCheckbox);
    expect(onToggleRouteGroup).toHaveBeenCalledWith("mrg_4999");
    expect(screen.queryByText("mrg_4999")).toBeNull();
  });

  it("filters models and route groups, clears filters, blocks Enter form submit, and preserves search input when list shrinks", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn();
    const models = makeIndexedModelOptions(120);
    const routeGroups = makeIndexedRouteGroupOptions(120);

    const { rerender } = render(
      <ModelKeyFieldsHarness
        availableModels={models}
        availableRouteGroups={routeGroups}
        onSubmit={onSubmit}
      />,
    );

    const modelSearch = screen.getByRole("textbox", {
      name: i18n.t("common:errors.fields.models"),
    });
    await user.type(modelSearch, "model-119{Enter}");
    expect(onSubmit).not.toHaveBeenCalled();
    expect(screen.getAllByRole("button", { name: /^model-\d+$/ })).toHaveLength(1);
    expect(screen.getByRole("button", { name: "model-119" })).toBeVisible();

    await user.clear(modelSearch);
    await fillInput(user, modelSearch, "no-such-model");
    expect(screen.getByText(i18n.t("common:table.noMatch"))).toBeVisible();

    rerender(
      <ModelKeyFieldsHarness
        availableModels={makeIndexedModelOptions(2)}
        availableRouteGroups={routeGroups}
        onSubmit={onSubmit}
      />,
    );
    expect(
      screen.getByRole("textbox", { name: i18n.t("common:errors.fields.models") }),
    ).toBeVisible();

    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.clear") }));
    expect(screen.getAllByRole("button", { name: /^model-\d+$/ })).toHaveLength(2);

    const groupSearch = screen.getByRole("textbox", {
      name: i18n.t("common:errors.fields.route_group_ids"),
    });
    await user.type(groupSearch, "mrg_118{Enter}");
    expect(onSubmit).not.toHaveBeenCalled();
    expect(screen.getAllByRole("checkbox")).toHaveLength(1);
    expect(screen.getByText("mrg_118")).toBeVisible();

    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.clear") }));
    expect(screen.getAllByRole("checkbox")).toHaveLength(60);
  });
});
