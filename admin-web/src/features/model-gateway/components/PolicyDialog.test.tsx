import { fireEvent, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { GatewayPolicy } from "~/features/model-gateway/api";
import { PolicyDialog } from "~/features/model-gateway/components/PolicyDialog";
import {
  formatUtcHourInTimeZone,
  isPolicyDraftDirty,
  type PolicyDraftSnapshot,
} from "~/features/model-gateway/components/PolicyDialogBody";
import { i18n } from "~/i18n";
import { fillInput, renderWithQueryClient } from "~/test/render";

const renderCounts = vi.hoisted(() => ({ optionSelect: 0 }));

vi.mock("~/features/config/components/OptionSelect", async (importOriginal) => {
  const actual = await importOriginal<typeof import("~/features/config/components/OptionSelect")>();
  return {
    ...actual,
    OptionSelect: (props: Parameters<typeof actual.OptionSelect>[0]) => {
      renderCounts.optionSelect += 1;
      return actual.OptionSelect(props);
    },
  };
});

afterEach(() => vi.restoreAllMocks());

const POLICY: GatewayPolicy = {
  id: "mgpol_01j9example0000000000000001",
  tenant_id: "tnt_acme",
  name: "Cap overnight tokens",
  description: "Limit output tokens overnight",
  enabled: true,
  priority: 50,
  mode: "enforce",
  conditions: { model_slugs: ["claude-*"] },
  actions: { cap_max_tokens: 4096 },
  created_at: "2026-12-07T00:00:00Z",
  updated_at: "2026-12-07T00:00:00Z",
};

function setup(count = 0) {
  vi.spyOn(api.tenants, "get").mockResolvedValue({
    id: "tnt_acme",
    slug: "acme",
    name: "Acme",
    security_policy: {},
  } as never);
  const update = vi.spyOn(api.modelGatewayPolicies, "update").mockResolvedValue(POLICY);
  const onClose = vi.fn();
  const refs = Array.from({ length: count }, (_, i) => ({
    id: "ref_" + i,
    name: "Reference " + i,
    model_slug: "slug_" + i,
  }));
  renderWithQueryClient(
    <PolicyDialog
      tenant="acme"
      policy={POLICY}
      projects={refs as never[]}
      providers={refs as never[]}
      routeGroups={refs as never[]}
      onClose={onClose}
    />,
  );
  return { update, onClose };
}

describe("PolicyDialog unsaved draft guard", () => {
  it("closes an untouched policy right away", async () => {
    const user = userEvent.setup();
    const { onClose } = setup();
    await screen.findByLabelText("策略名称");
    await user.click(screen.getByRole("button", { name: "取消" }));
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("asks before discarding edits and saves without prompting", async () => {
    const user = userEvent.setup();
    const { update, onClose } = setup();
    await fillInput(user, await screen.findByLabelText("策略名称"), " v2");
    await user.click(screen.getByRole("button", { name: "取消" }));
    expect(await screen.findByText("放弃未保存的修改？")).toBeInTheDocument();
    await user.click(screen.getAllByRole("button", { name: "取消" }).at(-1)!);
    await waitFor(() => expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument());
    expect(onClose).not.toHaveBeenCalled();

    await user.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(update).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1));
    expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument();
  });
});

it("bounds large policy lists and saves a project from the last search result", async () => {
  const { update } = setup(5000);
  const input = await screen.findByRole("textbox", { name: /限定项目/ });
  expect(input).toHaveAttribute("placeholder", "输入关键词搜索…");
  expect(screen.getAllByRole("button").length).toBeLessThan(220);
  expect(screen.queryByText("Reference 4999")).toBeNull();
  fireEvent.change(input, { target: { value: "ref_4999" } });
  const user = userEvent.setup();
  await user.click(screen.getByRole("button", { name: "Reference 4999" }));
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() => expect(update).toHaveBeenCalled());
  expect(update.mock.calls[0]?.[0].body.conditions?.project_ids).toEqual(["ref_4999"]);
});

describe("PolicyDialog thin-shell lazy split, structural dirty parity, and render isolation", () => {
  const BASE_POLICY_DRAFT: PolicyDraftSnapshot = {
    name: "Cap overnight tokens",
    description: "Limit output tokens",
    priority: "50",
    mode: "enforce",
    enabled: true,
    callerKinds: ["instance"],
    protocols: ["anthropic"],
    modelSlugsRaw: "claude-*",
    projectIds: ["prj_1"],
    routeGroupIds: ["mrg_1"],
    stream: "any",
    requestBytesGt: "",
    startHour: "22",
    endHour: "6",
    hasTools: "any",
    hasImages: "no",
    minChars: "",
    maxChars: "",
    promptRegexesRaw: "",
    actionKind: "guardrail",
    capMaxTokens: "4096",
    effort: "",
    preferProviderIds: ["mgw_1"],
    requirePii: false,
    sysPromptMode: "",
    sysPromptContent: "",
  };

  it.each([
    [
      "identical clone",
      {
        ...BASE_POLICY_DRAFT,
        callerKinds: [...BASE_POLICY_DRAFT.callerKinds],
        protocols: [...BASE_POLICY_DRAFT.protocols],
        projectIds: [...BASE_POLICY_DRAFT.projectIds],
        routeGroupIds: [...BASE_POLICY_DRAFT.routeGroupIds],
        preferProviderIds: [...BASE_POLICY_DRAFT.preferProviderIds],
      },
      false,
    ],
    ["name modified", { ...BASE_POLICY_DRAFT, name: "Updated" }, true],
    ["enabled toggled", { ...BASE_POLICY_DRAFT, enabled: false }, true],
    ["projectIds added", { ...BASE_POLICY_DRAFT, projectIds: ["prj_1", "prj_2"] }, true],
    ["preferProviderIds reordered", { ...BASE_POLICY_DRAFT, preferProviderIds: ["mgw_2"] }, true],
    ["actionKind switched", { ...BASE_POLICY_DRAFT, actionKind: "deny" as const }, true],
  ] as [string, PolicyDraftSnapshot, boolean][])(
    "isPolicyDraftDirty: %s -> %s",
    (_name, candidate, dirty) => {
      expect(isPolicyDraftDirty(candidate, BASE_POLICY_DRAFT)).toBe(dirty);
    },
  );

  it("renders null when closed (open=false), then opens lazy body and submits cleanly", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      id: "tnt_acme",
      slug: "acme",
      name: "Acme",
      security_policy: {},
    } as never);
    const createSpy = vi.spyOn(api.modelGatewayPolicies, "create").mockResolvedValue(POLICY);
    const onClose = vi.fn();

    const { container, rerender } = renderWithQueryClient(
      <PolicyDialog
        open={false}
        tenant="acme"
        policy={null}
        projects={[]}
        providers={[]}
        routeGroups={[]}
        onClose={onClose}
      />,
    );
    expect(container.firstChild).toBeNull();

    rerender(
      <PolicyDialog
        open
        tenant="acme"
        policy={null}
        projects={[]}
        providers={[]}
        routeGroups={[]}
        onClose={onClose}
      />,
    );
    await fillInput(user, await screen.findByLabelText("策略名称"), "Block risky prompts");
    await user.click(
      screen.getByRole("button", { name: i18n.t("modelGateway:policies.dialog.actionDeny") }),
    );
    await user.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(createSpy).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1));
  });

  it("tracks dirty -> revert -> clean and triggers 0 OptionSelect re-renders or JSON.stringify calls on name keystrokes", async () => {
    renderCounts.optionSelect = 0;
    const user = userEvent.setup();
    const { onClose } = setup(300);

    const nameInput = await screen.findByLabelText("策略名称");
    const optionSelectAfterMount = renderCounts.optionSelect;
    const stringifySpy = vi.spyOn(JSON, "stringify");

    let val = POLICY.name;
    for (const ch of " v2-extra") {
      val += ch;
      fireEvent.change(nameInput, { target: { value: val } });
    }
    expect(renderCounts.optionSelect).toBe(optionSelectAfterMount);
    expect(
      stringifySpy.mock.calls.filter(([arg]) => Array.isArray(arg) && arg.length > 10),
    ).toEqual([]);

    await user.click(screen.getByRole("button", { name: "取消" }));
    expect(await screen.findByText("放弃未保存的修改？")).toBeVisible();
    await user.click(screen.getAllByRole("button", { name: "取消" }).at(-1)!);
    await waitFor(() => expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument());

    fireEvent.change(nameInput, { target: { value: POLICY.name } });
    await user.click(screen.getByRole("button", { name: "取消" }));
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("gates locked D-129 and content fields, converts KiB to wire bytes, previews UTC window, reorders preferred providers, and renders inline field errors", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      id: "tnt_acme",
      slug: "acme",
      name: "Acme",
      security_policy: {
        model_gateway_content_routing: false,
      },
    } as never);
    const createSpy = vi.spyOn(api.modelGatewayPolicies, "create").mockResolvedValue(POLICY);
    const providers = [
      { id: "mgw_a", name: "Provider Alpha" },
      { id: "mgw_b", name: "Provider Beta" },
    ];
    renderWithQueryClient(
      <PolicyDialog
        open
        tenant="acme"
        policy={null}
        projects={[]}
        providers={providers as never[]}
        routeGroups={[]}
        onClose={vi.fn()}
      />,
    );

    const nameInput = await screen.findByLabelText("策略名称");
    await user.click(screen.getByRole("button", { name: "保存" }));
    expect(nameInput).toHaveAttribute("aria-invalid", "true");
    expect(screen.getAllByText("请输入有效的策略名称（1–80 个可打印字符）。")).toHaveLength(1);
    expect(screen.getByText("请至少选择一项拒绝或护栏/路由动作。")).toBeVisible();

    await fillInput(user, nameInput, "Order and KiB Policy");
    expect(await screen.findByTestId("policy-sys-prompt-locked")).toBeVisible();
    expect(screen.queryByLabelText("系统提示词正文")).toBeNull();

    await user.click(screen.getByRole("button", { name: /更多条件/ }));
    expect(await screen.findByTestId("policy-content-routing-locked")).toBeVisible();
    expect(screen.getByTestId("policy-regex-locked")).toBeVisible();
    expect(screen.queryByLabelText(/提示词正则条件/)).toBeNull();

    await fillInput(user, screen.getByLabelText("请求体大于（KiB，可选）"), "64");
    await fillInput(user, screen.getByLabelText("开始小时（UTC）"), "22");
    await fillInput(user, screen.getByLabelText("结束小时（UTC）"), "6");
    expect(screen.getByTestId("policy-local-window-preview")).toBeVisible();

    await user.click(screen.getByRole("combobox", { name: "添加优先连接" }));
    await user.click(await screen.findByRole("option", { name: "Provider Alpha" }));
    await user.click(screen.getByRole("combobox", { name: "添加优先连接" }));
    await user.click(await screen.findByRole("option", { name: "Provider Beta" }));
    await user.click(screen.getByRole("button", { name: "上移优先连接 Provider Beta" }));

    await user.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(createSpy).toHaveBeenCalledTimes(1));
    expect(createSpy.mock.calls[0]?.[0].body).toMatchObject({
      name: "Order and KiB Policy",
      conditions: {
        request_bytes_gt: 65536,
        time_window_utc: { start_hour: 22, end_hour: 6 },
      },
      actions: {
        prefer_provider_ids: ["mgw_b", "mgw_a"],
      },
    });
  });

  it.each([
    { label: "sub-KiB 100 bytes", initialBytes: 100, wantBytes: 100 },
    { label: "non-multiple 1500 bytes", initialBytes: 1500, wantBytes: 1500 },
    { label: "exact 1024 bytes", initialBytes: 1024, wantBytes: 1024 },
    { label: "unset bytes", initialBytes: undefined, wantBytes: undefined },
  ])(
    "preserves untouched request_bytes_gt on unrelated policy edit ($label)",
    async ({ initialBytes, wantBytes }) => {
      const user = userEvent.setup();
      vi.spyOn(api.tenants, "get").mockResolvedValue({
        id: "tnt_acme",
        slug: "acme",
        name: "Acme",
        status: "active",
        plan_id: "pln_free",
        quota_overrides: {},
        quotas: {},
        default_locale: "zh-CN",
        default_timezone: "Asia/Shanghai",
        branding: {},
        security_policy: { min_sandbox_level: "standard", allow_member_capabilities: false },
        created_at: "2026-12-01T00:00:00Z",
      });
      const updateSpy = vi.spyOn(api.modelGatewayPolicies, "update").mockResolvedValue({} as never);

      renderWithQueryClient(
        <PolicyDialog
          open
          tenant="acme"
          policy={{
            id: "mgp_1",
            tenant_id: "tnt_acme",
            name: "Original Name",
            description: "",
            enabled: true,
            priority: 100,
            mode: "enforce",
            conditions: initialBytes !== undefined ? { request_bytes_gt: initialBytes } : {},
            actions: { deny: true },
            created_at: "2026-12-01T00:00:00Z",
            updated_at: "2026-12-01T00:00:00Z",
          }}
          projects={[]}
          providers={[]}
          routeGroups={[]}
          onClose={vi.fn()}
        />,
      );

      const nameInput = await screen.findByLabelText("策略名称");
      await fillInput(user, nameInput, " v2");
      await user.click(screen.getByRole("button", { name: "保存" }));

      await waitFor(() => expect(updateSpy).toHaveBeenCalledTimes(1));
      expect(updateSpy.mock.calls[0]?.[0].body.conditions?.request_bytes_gt).toBe(wantBytes);
    },
  );

  it("shows exact bytes hint for non-KiB initial value and keeps dirty when editing 1500 -> 2 KiB -> 1 KiB (1024)", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      id: "tnt_acme",
      slug: "acme",
      name: "Acme",
      status: "active",
      plan_id: "pln_free",
      quota_overrides: {},
      quotas: {},
      default_locale: "zh-CN",
      default_timezone: "Asia/Shanghai",
      branding: {},
      security_policy: { min_sandbox_level: "standard", allow_member_capabilities: false },
      created_at: "2026-12-01T00:00:00Z",
    });
    const updateSpy = vi.spyOn(api.modelGatewayPolicies, "update").mockResolvedValue({} as never);

    renderWithQueryClient(
      <PolicyDialog
        open
        tenant="acme"
        policy={{
          id: "mgp_1",
          tenant_id: "tnt_acme",
          name: "Exact Bytes",
          description: "",
          enabled: true,
          priority: 100,
          mode: "enforce",
          conditions: { request_bytes_gt: 1500 },
          actions: { deny: true },
          created_at: "2026-12-01T00:00:00Z",
          updated_at: "2026-12-01T00:00:00Z",
        }}
        projects={[]}
        providers={[]}
        routeGroups={[]}
        onClose={vi.fn()}
      />,
    );

    expect(await screen.findByText(/1500/)).toBeVisible();
    const kibInput = screen.getByLabelText("请求体大于（KiB，可选）");
    await user.clear(kibInput);
    await fillInput(user, kibInput, "2");
    await user.clear(kibInput);
    await fillInput(user, kibInput, "1");

    await user.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() => expect(updateSpy).toHaveBeenCalledTimes(1));
    expect(updateSpy.mock.calls[0]?.[0].body.conditions?.request_bytes_gt).toBe(1024);
  });

  it("caches Intl.DateTimeFormat instances in formatUtcHourInTimeZone and falls back on invalid time zones", () => {
    const dtfSpy = vi.spyOn(Intl, "DateTimeFormat");
    const first = formatUtcHourInTimeZone(0, "en-US", "Pacific/Auckland");
    const second = formatUtcHourInTimeZone(12, "en-US", "Pacific/Auckland");
    const third = formatUtcHourInTimeZone(23, "en-US", "Pacific/Auckland");
    expect(first).toMatch(/^\d{2}:\d{2}$/);
    expect(second).toMatch(/^\d{2}:\d{2}$/);
    expect(third).toMatch(/^\d{2}:\d{2}$/);
    expect(dtfSpy).toHaveBeenCalledTimes(1);

    expect(formatUtcHourInTimeZone(7, "en-US", "Invalid/TimeZone_Test")).toBe("07:00");
  });
});
