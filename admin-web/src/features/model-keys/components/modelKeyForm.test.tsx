import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { ModelVirtualKey } from "~/features/model-keys/api";
import { CreateModelKeyDialog } from "~/features/model-keys/components/CreateModelKeyDialog";
import { EditModelKeyDialog } from "~/features/model-keys/components/EditModelKeyDialog";
import { ModelKeyPolicyBanner } from "~/features/model-keys/components/ModelKeyPolicyBanner";
import {
  collectModelAndRouteGroupOptions,
  filterBindableInstances,
  MAX_ROUTE_GROUPS,
  parseNonNegativeFloat,
  parseNonNegativeInt,
  parseOptionalPositiveFloat,
  parseOptionalPositiveInt,
  toggleStringItem,
} from "~/features/model-keys/components/modelKeyForm";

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
    expect(screen.getByText("本平台未开放实例外的模型网关入口，请联系平台管理员。")).toBeVisible();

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
