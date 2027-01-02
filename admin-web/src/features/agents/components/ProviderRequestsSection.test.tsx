import type { components } from "@opengent/sdk";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { tenantAgentKeys, tenantProviderKeys } from "~/features/agents/api";
import { ProviderRequestsSection } from "~/features/agents/components/ProviderRequestsSection";
import { tenantKeys } from "~/features/tenants/api";
import { i18n } from "~/i18n";
import { createTestQueryClient, fillInput, renderWithQueryClient } from "~/test/render";

type ProviderEnableRequest = components["schemas"]["ProviderEnableRequest"];

const PENDING_PERSONAL: ProviderEnableRequest = {
  id: "pvq_personal_1",
  project_id: "prj_1",
  requested_by: "usr_1",
  driver: "antigravity",
  requested_mode: "personal_login",
  reason: "Need Antigravity CLI for repo reviews",
  status: "pending",
  decision_reason: "",
  applied_egress_rule_ids: [],
  egress_preset_domains: ["oauth2.googleapis.com", "cloudcode-pa.googleapis.com"],
  created_at: "2026-12-08T08:00:00Z",
  updated_at: "2026-12-08T08:00:00Z",
};

const PENDING_PERSONAL_NO_PRESETS: ProviderEnableRequest = {
  ...PENDING_PERSONAL,
  id: "pvq_personal_no_preset",
  egress_preset_domains: [],
};

const PENDING_ACP: ProviderEnableRequest = {
  id: "pvq_acp_1",
  project_id: "prj_1",
  requested_by: "usr_1",
  driver: "acpRegistry",
  acp_key: "qwen-code",
  requested_mode: "gateway",
  reason: "Enable Qwen Code via gateway",
  status: "pending",
  decision_reason: "",
  applied_egress_rule_ids: [],
  created_at: "2026-12-08T08:05:00Z",
  updated_at: "2026-12-08T08:05:00Z",
};

const APPROVED_PERSONAL: ProviderEnableRequest = {
  ...PENDING_PERSONAL,
  id: "pvq_approved_1",
  status: "approved",
  decided_by: "usr_admin",
  decided_at: "2026-12-08T08:30:00Z",
  decision_reason: "Compliance reviewed",
  applied_egress_rule_ids: ["egr_1", "egr_2"],
};

const REJECTED_REQ: ProviderEnableRequest = {
  ...PENDING_ACP,
  id: "pvq_rejected_1",
  status: "rejected",
  decided_by: "usr_admin",
  decided_at: "2026-12-08T08:40:00Z",
  decision_reason: "Gateway only for now",
  applied_egress_rule_ids: [],
};

function mockSharedLookups() {
  vi.spyOn(api.tenants, "get").mockResolvedValue({
    id: "ten_1",
    name: "Acme",
    slug: "acme",
    plan_id: "pln_default",
    status: "active",
    default_locale: "zh-CN",
    default_timezone: "UTC",
    security_policy: {
      min_sandbox_level: "gvisor",
      allow_member_capabilities: true,
      allow_member_provider_requests: true,
    },
    quota_overrides: {},
    quotas: {},
    branding: {},
    created_at: "2026-10-01T00:00:00Z",
  } as components["schemas"]["Tenant"]);
  vi.spyOn(api.providers, "listTenant").mockResolvedValue({
    items: [
      {
        driver: "antigravity",
        agent_key: "antigravity",
        display_name: "Antigravity",
        category: "hybrid",
        preinstalled_by_default: true,
        default_enabled: false,
        enabled: false,
        configured: false,
        supported_protocols: [],
        available_protocols: [],
        provider_available: false,
        supports_personal_login: true,
        personal_login_allowed: false,
        lock_fields: [],
      },
      {
        driver: "acpRegistry",
        acp_key: "qwen-code",
        agent_key: "qwen-code",
        display_name: "Qwen Code",
        category: "acp",
        preinstalled_by_default: false,
        default_enabled: false,
        enabled: false,
        configured: false,
        supported_protocols: ["chat"],
        default_protocol: "chat",
        effective_protocol: "chat",
        available_protocols: ["chat"],
        provider_available: true,
        supports_personal_login: false,
        personal_login_allowed: false,
        lock_fields: [],
      },
    ],
  });
  vi.spyOn(api.projects, "list").mockResolvedValue({
    items: [
      {
        id: "prj_1",
        name: "Platform Core",
        slug: "platform-core",
        description: "",
        status: "active",
        my_role: "project_admin",
        member_count: 3,
        instance_count: 1,
        created_at: "2026-10-01T00:00:00Z",
      },
    ],
  });
  vi.spyOn(api.members, "listTenant").mockResolvedValue({
    items: [
      {
        user_id: "usr_1",
        name: "Alice",
        email: "alice@example.com",
        role: "member",
        status: "active",
        joined_at: "2026-10-01T00:00:00Z",
      },
    ],
  });
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("ProviderRequestsSection", () => {
  it("toggles allow_member_provider_requests from the requests section settings bar", async () => {
    const user = userEvent.setup();
    mockSharedLookups();
    vi.spyOn(api.providers, "listRequests").mockResolvedValue({ items: [] });
    const setPolicy = vi.spyOn(api.tenants, "setSecurityPolicy").mockResolvedValue({
      id: "ten_1",
      slug: "acme",
      security_policy: {
        min_sandbox_level: "gvisor",
        allow_member_capabilities: true,
        allow_member_provider_requests: false,
      },
    } as components["schemas"]["Tenant"]);

    renderWithQueryClient(<ProviderRequestsSection tenant="acme" />);

    const reqSwitch = await screen.findByRole("switch", {
      name: i18n.t("agents:providerRequests.allowMemberRequests"),
    });
    expect(reqSwitch).toBeChecked();
    await user.click(reqSwitch);

    await waitFor(() =>
      expect(setPolicy).toHaveBeenCalledWith({
        path: { tenant: "acme" },
        body: expect.objectContaining({
          min_sandbox_level: "gvisor",
          allow_member_capabilities: true,
          allow_member_provider_requests: false,
        }),
      }),
    );
  });

  it("filters by status and shows decided details including applied_egress_rule_ids count", async () => {
    const user = userEvent.setup();
    mockSharedLookups();
    const listRequests = vi
      .spyOn(api.providers, "listRequests")
      .mockImplementation(async (opts) => {
        const status = opts?.query?.status;
        if (status === "pending") return { items: [PENDING_PERSONAL] };
        if (status === "approved") return { items: [APPROVED_PERSONAL] };
        if (status === "rejected") return { items: [REJECTED_REQ] };
        return { items: [PENDING_PERSONAL, APPROVED_PERSONAL, REJECTED_REQ] };
      });

    renderWithQueryClient(<ProviderRequestsSection tenant="acme" />);

    expect(await screen.findByText("Need Antigravity CLI for repo reviews")).toBeVisible();
    expect(listRequests).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      query: { status: "pending", page_size: 50 },
      signal: expect.any(AbortSignal),
    });

    await user.click(
      screen.getByRole("button", { name: i18n.t("agents:providerRequests.statuses.approved") }),
    );
    expect(await screen.findByText("Compliance reviewed")).toBeVisible();
    expect(
      screen.getByText(i18n.t("agents:providerRequests.appliedEgressCount", { count: 2 })),
    ).toBeVisible();
    expect(
      screen.queryByRole("button", { name: i18n.t("agents:providerRequests.approve") }),
    ).toBeNull();

    await user.click(
      screen.getByRole("button", { name: i18n.t("agents:providerRequests.statuses.rejected") }),
    );
    expect(await screen.findByText("Gateway only for now")).toBeVisible();

    await user.click(
      screen.getByRole("button", { name: i18n.t("agents:providerRequests.statuses.all") }),
    );
    await waitFor(() =>
      expect(listRequests).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        query: { page_size: 50 },
        signal: expect.any(AbortSignal),
      }),
    );
  });

  it("defaults personal_login egress scope to project-only and lets admin switch to tenant-wide", async () => {
    const user = userEvent.setup();
    mockSharedLookups();
    vi.spyOn(api.providers, "listRequests").mockResolvedValue({ items: [PENDING_PERSONAL] });
    const approve = vi.spyOn(api.providers, "approveRequest").mockResolvedValue(APPROVED_PERSONAL);

    const client = createTestQueryClient();
    const invalidateSpy = vi.spyOn(client, "invalidateQueries");
    renderWithQueryClient(<ProviderRequestsSection tenant="acme" />, { client });

    await user.click(
      await screen.findByRole("button", { name: i18n.t("agents:providerRequests.approve") }),
    );

    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByTestId("approve-egress-preset-domains")).toHaveTextContent(
      "oauth2.googleapis.com",
    );
    expect(within(dialog).getByTestId("approve-egress-preset-domains")).toHaveTextContent(
      "cloudcode-pa.googleapis.com",
    );

    const applyPreset = within(dialog).getByRole("checkbox", {
      name: i18n.t("agents:providerRequests.approveDialog.applyEgressPreset"),
    });
    expect(applyPreset).toBeChecked();
    expect(
      within(dialog).getByText(
        i18n.t("agents:providerRequests.approveDialog.egressToTenantHelpOff", {
          project: "Platform Core",
        }),
      ),
    ).toBeVisible();

    await user.click(
      within(dialog).getByRole("button", {
        name: i18n.t("agents:providerRequests.approveDialog.egressScopeTenant"),
      }),
    );
    expect(
      within(dialog).getByText(
        i18n.t("agents:providerRequests.approveDialog.egressToTenantHelpOn"),
      ),
    ).toBeVisible();

    await user.click(
      within(dialog).getByRole("button", {
        name: i18n.t("agents:providerRequests.approveDialog.egressScopeProject"),
      }),
    );

    await fillInput(
      user,
      within(dialog).getByLabelText(i18n.t("agents:providerRequests.approveDialog.decisionReason")),
      "Scoped to project",
    );

    await user.click(
      within(dialog).getByRole("button", { name: i18n.t("agents:providerRequests.approve") }),
    );

    await waitFor(() =>
      expect(approve).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { provider_request: "pvq_personal_1" },
        body: {
          apply_egress_preset: true,
          egress_to_tenant: false,
          decision_reason: "Scoped to project",
        },
      }),
    );

    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: tenantProviderKeys.all("acme") });
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: tenantAgentKeys.all("acme") });
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: tenantKeys.detail("acme") });
  });

  it("hides egress scope control when applyEgressPreset is unchecked", async () => {
    const user = userEvent.setup();
    mockSharedLookups();
    vi.spyOn(api.providers, "listRequests").mockResolvedValue({ items: [PENDING_PERSONAL] });
    const approve = vi.spyOn(api.providers, "approveRequest").mockResolvedValue({
      ...APPROVED_PERSONAL,
      applied_egress_rule_ids: [],
    });

    renderWithQueryClient(<ProviderRequestsSection tenant="acme" />);

    await user.click(
      await screen.findByRole("button", { name: i18n.t("agents:providerRequests.approve") }),
    );

    const dialog = await screen.findByRole("dialog");
    const applyPreset = within(dialog).getByRole("checkbox", {
      name: i18n.t("agents:providerRequests.approveDialog.applyEgressPreset"),
    });

    await user.click(applyPreset);
    expect(applyPreset).not.toBeChecked();
    expect(
      within(dialog).queryByRole("button", {
        name: i18n.t("agents:providerRequests.approveDialog.egressScopeTenant"),
      }),
    ).toBeNull();

    await user.click(
      within(dialog).getByRole("button", { name: i18n.t("agents:providerRequests.approve") }),
    );

    await waitFor(() =>
      expect(approve).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { provider_request: "pvq_personal_1" },
        body: { apply_egress_preset: false },
      }),
    );
  });

  it("hides egress preset controls completely when personal_login request has no preset domains", async () => {
    const user = userEvent.setup();
    mockSharedLookups();
    vi.spyOn(api.providers, "listRequests").mockResolvedValue({
      items: [PENDING_PERSONAL_NO_PRESETS],
    });
    const approve = vi.spyOn(api.providers, "approveRequest").mockResolvedValue({
      ...APPROVED_PERSONAL,
      applied_egress_rule_ids: [],
    });

    renderWithQueryClient(<ProviderRequestsSection tenant="acme" />);

    await user.click(
      await screen.findByRole("button", { name: i18n.t("agents:providerRequests.approve") }),
    );

    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).queryByTestId("approve-egress-preset-domains")).toBeNull();
    expect(
      within(dialog).queryByRole("checkbox", {
        name: i18n.t("agents:providerRequests.approveDialog.applyEgressPreset"),
      }),
    ).toBeNull();

    await user.click(
      within(dialog).getByRole("button", { name: i18n.t("agents:providerRequests.approve") }),
    );

    await waitFor(() =>
      expect(approve).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { provider_request: "pvq_personal_no_preset" },
        body: {},
      }),
    );
  });

  it("displays acp_key for gateway ACP approval and omits egress preset options", async () => {
    const user = userEvent.setup();
    mockSharedLookups();
    vi.spyOn(api.providers, "listRequests").mockResolvedValue({ items: [PENDING_ACP] });
    const approve = vi.spyOn(api.providers, "approveRequest").mockResolvedValue({
      ...PENDING_ACP,
      status: "approved",
    });

    renderWithQueryClient(<ProviderRequestsSection tenant="acme" />);

    await user.click(
      await screen.findByRole("button", { name: i18n.t("agents:providerRequests.approve") }),
    );

    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText("qwen-code")).toBeVisible();
    expect(within(dialog).queryByTestId("approve-egress-preset-domains")).toBeNull();

    await user.click(
      within(dialog).getByRole("button", { name: i18n.t("agents:providerRequests.approve") }),
    );

    await waitFor(() =>
      expect(approve).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { provider_request: "pvq_acp_1" },
        body: {},
      }),
    );
  });

  it("shows inline error and requires a non-empty rejection reason before calling rejectProviderRequest", async () => {
    const user = userEvent.setup();
    mockSharedLookups();
    vi.spyOn(api.providers, "listRequests").mockResolvedValue({ items: [PENDING_PERSONAL] });
    const reject = vi.spyOn(api.providers, "rejectRequest").mockResolvedValue(REJECTED_REQ);

    renderWithQueryClient(<ProviderRequestsSection tenant="acme" />);

    await user.click(
      await screen.findByRole("button", { name: i18n.t("agents:providerRequests.reject") }),
    );

    const dialog = await screen.findByRole("dialog");
    const submitBtn = within(dialog).getByRole("button", {
      name: i18n.t("agents:providerRequests.reject"),
    });
    expect(submitBtn).toBeDisabled();

    const reasonInput = within(dialog).getByLabelText(
      new RegExp(i18n.t("agents:providerRequests.rejectDialog.reasonLabel")),
    );
    await fillInput(user, reasonInput, "   ");
    expect(
      within(dialog).getByText(i18n.t("agents:providerRequests.rejectDialog.reasonRequired")),
    ).toBeVisible();
    expect(submitBtn).toBeDisabled();

    await user.clear(reasonInput);
    await fillInput(user, reasonInput, "Only gateway providers are allowed");
    expect(submitBtn).toBeEnabled();

    await user.click(submitBtn);
    await waitFor(() =>
      expect(reject).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { provider_request: "pvq_personal_1" },
        body: { reason: "Only gateway providers are allowed" },
      }),
    );
  });

  it("defers tenantProjectsQuery and tenantProvidersQuery on empty queue until the project filter opens and stays open for >60 projects", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      id: "ten_1",
      name: "Acme",
      slug: "acme",
      plan_id: "pln_default",
      status: "active",
      default_locale: "zh-CN",
      default_timezone: "UTC",
      security_policy: {
        min_sandbox_level: "gvisor",
        allow_member_capabilities: true,
        allow_member_provider_requests: true,
      },
      quota_overrides: {},
      quotas: {},
      branding: {},
      created_at: "2026-10-01T00:00:00Z",
    } as components["schemas"]["Tenant"]);
    const listProviders = vi.spyOn(api.providers, "listTenant").mockResolvedValue({ items: [] });
    const listProjects = vi.spyOn(api.projects, "list").mockResolvedValue({
      items: Array.from({ length: 75 }, (_, i) => ({
        id: `prj_${i}`,
        name: `Project ${String(i).padStart(2, "0")}`,
        slug: `proj-${i}`,
        description: "",
        status: "active",
        my_role: "project_admin",
        member_count: 1,
        instance_count: 0,
        created_at: "2026-10-01T00:00:00Z",
      })),
    } as never);
    vi.spyOn(api.providers, "listRequests").mockResolvedValue({ items: [] });

    renderWithQueryClient(<ProviderRequestsSection tenant="acme" />);

    expect(await screen.findByText(i18n.t("agents:providerRequests.empty.pending"))).toBeVisible();
    expect(listProjects).not.toHaveBeenCalled();
    expect(listProviders).not.toHaveBeenCalled();

    const projectFilter = screen.getByRole("combobox", {
      name: i18n.t("agents:providerRequests.fields.projectFilter"),
    });
    await user.click(projectFilter);
    await waitFor(() => expect(listProjects).toHaveBeenCalledTimes(1));
    expect(await screen.findByRole("option", { name: "Project 00" })).toBeVisible();
  });
});
