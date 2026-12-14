import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { toast } from "~/components/ui/toast";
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

function renderCard() {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(
    <QueryClientProvider client={qc}>
      <AutoGroupsAndDefaultsCard tenant="acme" />
    </QueryClientProvider>,
  );
}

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
  it("renders auto-groups state and triggers reconcile on sync click", async () => {
    renderCard();
    const card = await screen.findByTestId("auto-groups-defaults-card");
    expect(card).toBeTruthy();

    const syncBtn = screen.getByRole("button", { name: /立即同步|Sync now/i });
    fireEvent.click(syncBtn);

    await waitFor(() => expect(reconcileAuto).toHaveBeenCalledTimes(1));
  });

  it("saves updated auto-groups toggle while preserving existing security policy fields", async () => {
    renderCard();
    await screen.findByTestId("auto-groups-defaults-card");

    const toggle = screen.getByRole("switch", { name: /启用自动路由组|Enable Auto-Groups/i });
    fireEvent.click(toggle);

    const saveBtn = screen.getByRole("button", { name: /保存|Save/i });
    fireEvent.click(saveBtn);

    await waitFor(() =>
      expect(setSecurityPolicy).toHaveBeenCalledWith(
        expect.objectContaining({
          path: { tenant: "acme" },
          body: expect.objectContaining({
            min_sandbox_level: "standard",
            model_gateway_auto_groups: false,
            model_gateway_auto_group_min_providers: 2,
            model_gateway_auto_group_strategy: "order",
            model_gateway_default_models: { claude_code: "claude-sonnet-4-5" },
          }),
        }),
      ),
    );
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

    // Modify only a default model so autoDirty stays false and Sync remains enabled.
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

    // Edit only default model so both Save and Sync are enabled before clicking Save.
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

    // Now start Sync and confirm Save becomes disabled while Sync is pending.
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
