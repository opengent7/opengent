import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { toast } from "~/components/ui/toast";
import { allRouteGroupsQuery } from "~/features/model-gateway/api";
import { AutoGroupsAndDefaultsCard } from "~/features/model-gateway/components/AutoGroupsAndDefaultsCard";
import "~/i18n";

const { getTenant, setSecurityPolicy, listRouteGroups, reconcileAuto } = vi.hoisted(() => ({
  getTenant: vi.fn(),
  setSecurityPolicy: vi.fn(),
  listRouteGroups: vi.fn(),
  reconcileAuto: vi.fn(),
}));

vi.mock("~/api/client", () => ({
  api: {
    tenants: {
      get: getTenant,
      setSecurityPolicy,
    },
    modelRouteGroups: {
      list: listRouteGroups,
      reconcileModelRouteAutoGroups: reconcileAuto,
    },
  },
}));

function renderCard(qc?: QueryClient) {
  const client =
    qc ??
    new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
  return {
    qc: client,
    ...render(
      <QueryClientProvider client={client}>
        <AutoGroupsAndDefaultsCard tenant="acme" />
      </QueryClientProvider>,
    ),
  };
}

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
  vi.clearAllMocks();
  getTenant.mockResolvedValue({
    id: "ten_1",
    slug: "acme",
    name: "Acme",
    security_policy: {
      min_sandbox_level: "standard",
      allow_member_capabilities: true,
      allow_direct_model_keys: true,
      break_glass_approval: "notify",
      model_gateway_auto_groups: true,
      model_gateway_auto_group_min_providers: 2,
      model_gateway_auto_group_strategy: "order",
      model_gateway_default_models: {
        claude_code: "claude-sonnet-4-5",
      },
    },
  });
  listRouteGroups.mockResolvedValue({
    items: [
      {
        id: "mrg_1",
        name: "Claude Sonnet 4.5",
        model_slug: "claude-sonnet-4-5",
        status: "published",
        managed_mode: "auto",
        allowed_project_ids: [],
        members: [],
      },
      {
        id: "mrg_2",
        name: "GPT 5.3 Codex",
        model_slug: "gpt-5.3-codex",
        status: "published",
        managed_mode: "manual",
        allowed_project_ids: [],
        members: [],
      },
    ],
  });
  reconcileAuto.mockResolvedValue({
    created: 1,
    updated: 2,
    disabled: 0,
    skipped_manual: 1,
    route_group_ids: ["mrg_1"],
  });
  setSecurityPolicy.mockResolvedValue({});
});

afterEach(cleanup);

describe("AutoGroupsAndDefaultsCard", () => {
  it("defers allRouteGroupsQuery on initial render while displaying saved defaults, and keeps 0 fetches when saving auto-groups toggle", async () => {
    renderCard();
    await screen.findByTestId("auto-groups-defaults-card");

    expect(screen.getByRole("combobox", { name: /Claude Code/i })).toHaveTextContent(
      "claude-sonnet-4-5",
    );
    expect(screen.queryByRole("combobox", { name: /最少供应商数|Min providers/i })).toBeNull();
    expect(listRouteGroups).toHaveBeenCalledTimes(0);

    const toggle = screen.getByRole("switch", { name: /启用自动路由组|Enable Auto-Groups/i });
    fireEvent.click(toggle);

    const saveBtn = screen.getByRole("button", { name: /保存|Save/i });
    const addToast = vi.spyOn(toast, "add");
    fireEvent.click(saveBtn);

    await waitFor(() =>
      expect(setSecurityPolicy).toHaveBeenCalledWith(
        expect.objectContaining({
          path: { tenant: "acme" },
          body: expect.objectContaining({
            min_sandbox_level: "standard",
            model_gateway_auto_groups: false,
            model_gateway_auto_group_min_providers: 1,
            model_gateway_auto_group_strategy: "order",
            model_gateway_default_models: { claude_code: "claude-sonnet-4-5" },
          }),
        }),
      ),
    );
    expect(addToast).toHaveBeenCalledWith(
      expect.objectContaining({ title: "自动路由组与默认模型已保存" }),
    );
    expect(listRouteGroups).toHaveBeenCalledTimes(0);
  });

  it("filters default model options by route group member protocol with an opt-in translated toggle and expandable strategies", async () => {
    const user = userEvent.setup();
    listRouteGroups.mockResolvedValueOnce({
      items: [
        {
          id: "mrg_anth",
          name: "Claude Sonnet",
          model_slug: "claude-sonnet-4-5",
          status: "published",
          managed_mode: "auto",
          allowed_project_ids: [],
          members: [
            {
              id: "m1",
              provider_id: "p1",
              backend_model: "claude-sonnet-4-5",
              protocol: "anthropic",
              enabled: true,
            },
          ],
        },
        {
          id: "mrg_resp",
          name: "GPT Codex",
          model_slug: "gpt-5.3-codex",
          status: "published",
          managed_mode: "auto",
          allowed_project_ids: [],
          members: [
            {
              id: "m2",
              provider_id: "p2",
              backend_model: "gpt-5.3-codex",
              protocol: "responses",
              enabled: true,
            },
          ],
        },
        {
          id: "mrg_chat",
          name: "DeepSeek Chat",
          model_slug: "deepseek-v3",
          status: "published",
          managed_mode: "auto",
          allowed_project_ids: [],
          members: [
            {
              id: "m3",
              provider_id: "p3",
              backend_model: "deepseek-v3",
              protocol: "chat",
              enabled: true,
            },
          ],
        },
      ],
    });
    renderCard();
    await screen.findByTestId("auto-groups-defaults-card");

    await user.click(screen.getByRole("combobox", { name: "默认策略" }));
    expect(await screen.findByRole("option", { name: "按顺序" })).toBeVisible();
    expect(screen.queryByRole("option", { name: "速度优先" })).toBeNull();
    await user.keyboard("{Escape}");

    await user.click(screen.getByRole("button", { name: "显示更多策略" }));
    await user.click(screen.getByRole("combobox", { name: "默认策略" }));
    expect(await screen.findByRole("option", { name: "速度优先" })).toBeVisible();
    await user.keyboard("{Escape}");

    await user.click(screen.getByRole("combobox", { name: /Codex/i }));
    expect(await screen.findByRole("option", { name: "gpt-5.3-codex" })).toBeVisible();
    expect(screen.queryByRole("option", { name: "deepseek-v3" })).toBeNull();
    expect(screen.queryByRole("option", { name: "claude-sonnet-4-5" })).toBeNull();
    await user.keyboard("{Escape}");

    const includeTranslated = screen.getByRole("checkbox", { name: "包含经协议转换的模型" });
    await user.click(includeTranslated);
    await user.click(screen.getByRole("combobox", { name: /Codex/i }));
    expect(await screen.findByRole("option", { name: "deepseek-v3" })).toBeVisible();
    expect(screen.getByRole("option", { name: "claude-sonnet-4-5" })).toBeVisible();
  });

  it("loads allRouteGroupsQuery lazily on keyboard focus and shares the cache across selectors", async () => {
    const user = userEvent.setup();
    const { qc } = renderCard();
    await screen.findByTestId("auto-groups-defaults-card");

    expect(listRouteGroups).toHaveBeenCalledTimes(0);

    const codexSelect = screen.getByRole("combobox", { name: /Codex/i });
    fireEvent.focus(codexSelect);

    await waitFor(() => expect(listRouteGroups).toHaveBeenCalledTimes(1));
    expect(qc.getQueryData(allRouteGroupsQuery("acme").queryKey)).toHaveLength(2);

    await user.click(screen.getByRole("combobox", { name: /ACP/i }));
    expect(await screen.findByRole("option", { name: "gpt-5.3-codex" })).toBeVisible();
    expect(listRouteGroups).toHaveBeenCalledTimes(1);
  });

  it("shows loading state while first open is in flight, renders an error alert on failure, and recovers on retry", async () => {
    const user = userEvent.setup();
    let rejectFirst!: (err: unknown) => void;
    listRouteGroups.mockImplementationOnce(
      () =>
        new Promise((_resolve, reject) => {
          rejectFirst = reject;
        }),
    );

    renderCard();
    await screen.findByTestId("auto-groups-defaults-card");
    expect(listRouteGroups).toHaveBeenCalledTimes(0);

    await user.click(screen.getByRole("combobox", { name: /Codex/i }));
    expect(listRouteGroups).toHaveBeenCalledTimes(1);
    expect(await screen.findByRole("status", { name: /加载中|Loading/i })).toBeInTheDocument();

    rejectFirst(new OpenGentApiError(500, "INTERNAL", "groups load failed", {}, "req_groups_fail"));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("req_groups_fail");

    await user.click(screen.getByRole("button", { name: /重试|Retry/i }));
    await waitFor(() => expect(listRouteGroups).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());

    await user.click(screen.getByRole("combobox", { name: /Codex/i }));
    expect(await screen.findByRole("option", { name: "gpt-5.3-codex" })).toBeVisible();
  });

  it("keeps the picker open and preserves focus when a delayed load crosses 60+ published models", async () => {
    const user = userEvent.setup();
    let resolveGroups!: (val: unknown) => void;
    listRouteGroups.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveGroups = resolve;
        }),
    );

    renderCard();
    await screen.findByTestId("auto-groups-defaults-card");
    expect(listRouteGroups).toHaveBeenCalledTimes(0);

    const codexTrigger = screen.getByRole("combobox", { name: /Codex/i });
    codexTrigger.focus();
    await user.keyboard("{Enter}");
    expect(listRouteGroups).toHaveBeenCalledTimes(1);
    expect(codexTrigger).toHaveAttribute("aria-expanded", "true");

    const searchInput = await screen.findByPlaceholderText(/搜索|Search/i);
    searchInput.focus();
    expect(document.activeElement).toBe(searchInput);

    resolveGroups({
      items: Array.from({ length: 65 }, (_, i) => ({
        id: `mrg_${i}`,
        name: `Model ${i}`,
        model_slug: `model-${String(i).padStart(2, "0")}`,
        status: "published",
        managed_mode: "auto",
        allowed_project_ids: [],
        members: [],
      })),
    });

    await waitFor(() => expect(screen.queryByRole("status", { name: /Loading/i })).toBeNull());
    expect(codexTrigger).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByRole("listbox")).toBeVisible();
    expect(document.activeElement).toBe(searchInput);

    await fillInput(user, searchInput, "model-64");
    const targetOption = await screen.findByRole("option", { name: "model-64" });
    await user.click(targetOption);

    expect(codexTrigger).toHaveTextContent("model-64");
    expect(screen.getByRole("button", { name: /保存|Save/i })).toBeEnabled();
  });

  it("clears a prior save error when a subsequent sync fails so the sync error is not shadowed", async () => {
    const user = userEvent.setup();
    const addToast = vi.spyOn(toast, "add");
    setSecurityPolicy.mockRejectedValueOnce(
      new OpenGentApiError(500, "INTERNAL", "save failed", {}, "req_save_fail"),
    );
    reconcileAuto.mockRejectedValueOnce(
      new OpenGentApiError(500, "INTERNAL", "sync failed", {}, "req_reconcile_fail"),
    );
    renderCard();
    await screen.findByTestId("auto-groups-defaults-card");

    await user.click(screen.getByRole("combobox", { name: /Codex/i }));
    await user.click(await screen.findByRole("option", { name: "gpt-5.3-codex" }));
    await user.click(screen.getByRole("button", { name: /保存|Save/i }));

    expect(await screen.findByRole("alert")).toHaveTextContent("req_save_fail");

    await user.click(screen.getByRole("button", { name: /立即同步|Sync now/i }));

    await waitFor(() => {
      const alert = screen.getByRole("alert");
      expect(alert).toHaveTextContent("req_reconcile_fail");
      expect(alert).not.toHaveTextContent("req_save_fail");
    });
    expect(addToast).not.toHaveBeenCalled();
  });

  it("disables sync while save is in flight and disables save while sync is in flight so errors are never dropped", async () => {
    const user = userEvent.setup();
    let rejectSave!: (err: unknown) => void;
    setSecurityPolicy.mockImplementationOnce(
      () =>
        new Promise((_resolve, reject) => {
          rejectSave = reject;
        }),
    );
    let resolveReconcile!: (val: unknown) => void;
    reconcileAuto.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveReconcile = resolve;
        }),
    );

    renderCard();
    await screen.findByTestId("auto-groups-defaults-card");

    await user.click(screen.getByRole("combobox", { name: /Codex/i }));
    await user.click(await screen.findByRole("option", { name: "gpt-5.3-codex" }));
    const saveBtn = screen.getByRole("button", { name: /保存|Save/i });
    const syncBtn = screen.getByRole("button", { name: /立即同步|Sync now/i });
    expect(saveBtn).toBeEnabled();
    expect(syncBtn).toBeEnabled();

    await user.click(saveBtn);
    await waitFor(() => {
      expect(saveBtn).toBeDisabled();
      expect(syncBtn).toBeDisabled();
    });

    rejectSave(new OpenGentApiError(500, "INTERNAL", "save boom", {}, "req_inflight_save"));
    expect(await screen.findByRole("alert")).toHaveTextContent("req_inflight_save");
    await waitFor(() => expect(syncBtn).toBeEnabled());

    await user.click(syncBtn);
    await waitFor(() => {
      expect(syncBtn).toBeDisabled();
      expect(saveBtn).toBeDisabled();
    });

    resolveReconcile({
      created: 0,
      updated: 0,
      disabled: 0,
      skipped_manual: 0,
      route_group_ids: [],
    });
    await waitFor(() => expect(saveBtn).toBeEnabled());
  });
});
