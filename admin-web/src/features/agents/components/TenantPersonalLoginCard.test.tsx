import { OpenGentApiError, type components } from "@opengent/sdk";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { TenantPersonalLoginCard } from "~/features/agents/components/TenantPersonalLoginCard";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

type Tenant = components["schemas"]["Tenant"];
type TenantProvider = components["schemas"]["TenantProvider"];
type TenantSecurityPolicy = components["schemas"]["TenantSecurityPolicy"];
type ProviderDriverKind = components["schemas"]["ProviderDriverKind"];

function makeTenant(policyOverrides: Partial<TenantSecurityPolicy> = {}): Tenant {
  return {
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
      allow_mcp_endpoint: true,
      allow_personal_provider_login: false,
      personal_login_drivers: [],
      allow_member_provider_requests: true,
      ...policyOverrides,
    },
    quota_overrides: {},
    quotas: {},
    branding: {},
    created_at: "2026-10-01T00:00:00Z",
  } as Tenant;
}

const PROVIDERS: TenantProvider[] = [
  {
    driver: "claudeAgent",
    agent_key: "claude-code",
    display_name: "Claude Code",
    category: "gateway",
    preinstalled_by_default: true,
    default_enabled: true,
    enabled: true,
    configured: false,
    supported_protocols: ["anthropic"],
    default_protocol: "anthropic",
    effective_protocol: "anthropic",
    available_protocols: ["anthropic"],
    provider_available: true,
    supports_personal_login: true,
    personal_login_allowed: false,
    personal_login_egress_domains: ["api.anthropic.com", "claude.ai"],
    lock_fields: [],
  },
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
    personal_login_egress_domains: ["oauth2.googleapis.com", "cloudcode-pa.googleapis.com"],
    lock_fields: [],
  },
  {
    driver: "cursor",
    display_name: "Cursor",
    category: "account_only",
    preinstalled_by_default: false,
    default_enabled: false,
    enabled: false,
    configured: false,
    supported_protocols: [],
    available_protocols: [],
    provider_available: false,
    supports_personal_login: true,
    personal_login_allowed: false,
    personal_login_egress_domains: ["api2.cursor.sh"],
    lock_fields: [],
  },
];

afterEach(() => {
  vi.restoreAllMocks();
});

describe("TenantPersonalLoginCard", () => {
  it("collapses to a compact status notice when platform and tenant are off, and still lets admin disable historically-on switch", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.tenants, "get").mockResolvedValue(
      makeTenant({
        allow_personal_provider_login: false,
        personal_login_drivers: [],
        allow_member_provider_requests: true,
      }),
    );
    vi.spyOn(api.providers, "listTenant").mockResolvedValue({
      items: PROVIDERS,
      platform_personal_login_enabled: false,
      platform_allowed_personal_login_drivers: ["antigravity"],
    });

    const { unmount } = renderWithQueryClient(<TenantPersonalLoginCard tenant="acme" />);

    expect(await screen.findByTestId("platform-personal-login-disabled-banner")).toBeVisible();
    expect(screen.queryByTestId("tenant-personal-login-compliance-notice")).toBeNull();
    expect(
      screen.queryByRole("switch", {
        name: i18n.t("agents:personalLogin.allowPersonalLogin"),
      }),
    ).toBeNull();
    expect(screen.queryByTestId("tenant-personal-login-driver-antigravity")).toBeNull();
    expect(screen.queryByRole("button", { name: i18n.t("common:actions.save") })).toBeNull();
    unmount();

    vi.restoreAllMocks();
    vi.spyOn(api.tenants, "get").mockResolvedValue(
      makeTenant({
        allow_personal_provider_login: true,
        personal_login_drivers: ["antigravity"],
        allow_member_provider_requests: true,
      }),
    );
    vi.spyOn(api.providers, "listTenant").mockResolvedValue({
      items: PROVIDERS,
      platform_personal_login_enabled: false,
      platform_allowed_personal_login_drivers: ["antigravity"],
    });
    const setPolicy = vi
      .spyOn(api.tenants, "setSecurityPolicy")
      .mockResolvedValue(makeTenant({ allow_personal_provider_login: false }));

    renderWithQueryClient(<TenantPersonalLoginCard tenant="acme" />);

    const historicalSwitch = await screen.findByRole("switch", {
      name: i18n.t("agents:personalLogin.allowPersonalLogin"),
    });
    expect(historicalSwitch).toBeChecked();
    expect(historicalSwitch).not.toHaveAttribute("aria-disabled", "true");
    expect(
      within(screen.getByTestId("tenant-personal-login-driver-antigravity")).getByRole("checkbox"),
    ).toHaveAttribute("aria-disabled", "true");

    await user.click(historicalSwitch);
    expect(screen.queryByTestId("tenant-personal-login-driver-antigravity")).toBeNull();
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));

    await waitFor(() =>
      expect(setPolicy).toHaveBeenCalledWith({
        path: { tenant: "acme" },
        body: expect.objectContaining({
          min_sandbox_level: "gvisor",
          allow_member_capabilities: true,
          allow_mcp_endpoint: true,
          allow_personal_provider_login: false,
          personal_login_drivers: [],
          allow_member_provider_requests: true,
        }),
      }),
    );
  });

  it("hides driver checkboxes until personal login is enabled, constrains to platform allowlist, and invalidates queries", async () => {
    const user = userEvent.setup();
    let currentTenant = makeTenant();
    const getTenant = vi.spyOn(api.tenants, "get").mockImplementation(async () => currentTenant);
    const listProviders = vi.spyOn(api.providers, "listTenant").mockResolvedValue({
      items: PROVIDERS,
      platform_personal_login_enabled: true,
      platform_allowed_personal_login_drivers: [
        "claudeAgent",
        "antigravity",
      ] as ProviderDriverKind[],
    });
    const setPolicy = vi.spyOn(api.tenants, "setSecurityPolicy").mockImplementation((async (opts: {
      body: TenantSecurityPolicy;
    }) => {
      currentTenant = makeTenant(opts.body);
      return currentTenant;
    }) as unknown as typeof api.tenants.setSecurityPolicy);

    renderWithQueryClient(<TenantPersonalLoginCard tenant="acme" />);

    expect(await screen.findByTestId("tenant-personal-login-compliance-notice")).toHaveTextContent(
      i18n.t("agents:personalLogin.complianceNotice"),
    );
    expect(screen.queryByTestId("platform-personal-login-disabled-banner")).toBeNull();
    expect(screen.queryByTestId("tenant-personal-login-driver-antigravity")).toBeNull();
    expect(
      screen.queryByRole("switch", {
        name: i18n.t("agents:personalLogin.allowMemberRequests"),
      }),
    ).toBeNull();

    await user.click(
      screen.getByRole("switch", { name: i18n.t("agents:personalLogin.allowPersonalLogin") }),
    );

    expect(await screen.findByTestId("tenant-personal-login-driver-antigravity")).toBeVisible();
    expect(screen.getByTestId("tenant-personal-login-driver-claudeAgent")).toBeVisible();
    expect(screen.queryByTestId("tenant-personal-login-driver-cursor")).toBeNull();

    const agyField = screen.getByTestId("tenant-personal-login-driver-antigravity");
    expect(agyField).toHaveTextContent("oauth2.googleapis.com, cloudcode-pa.googleapis.com");
    await user.click(within(agyField).getByRole("checkbox"));

    const tenantCallsBefore = getTenant.mock.calls.length;
    const providerCallsBefore = listProviders.mock.calls.length;

    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));

    await waitFor(() =>
      expect(setPolicy).toHaveBeenCalledWith({
        path: { tenant: "acme" },
        body: expect.objectContaining({
          min_sandbox_level: "gvisor",
          allow_member_capabilities: true,
          allow_mcp_endpoint: true,
          allow_personal_provider_login: true,
          personal_login_drivers: ["antigravity"],
          allow_member_provider_requests: true,
        }),
      }),
    );
    await waitFor(() => expect(getTenant.mock.calls.length).toBeGreaterThan(tenantCallsBefore));
    await waitFor(() =>
      expect(listProviders.mock.calls.length).toBeGreaterThan(providerCallsBefore),
    );
  });

  it("renders error alert when saving tenant security policy fails", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.tenants, "get").mockResolvedValue(makeTenant());
    vi.spyOn(api.providers, "listTenant").mockResolvedValue({
      items: PROVIDERS,
      platform_personal_login_enabled: true,
      platform_allowed_personal_login_drivers: ["antigravity"],
    });
    vi.spyOn(api.tenants, "setSecurityPolicy").mockRejectedValue(
      new OpenGentApiError(400, "INVALID_STATE", "policy update failed"),
    );

    renderWithQueryClient(<TenantPersonalLoginCard tenant="acme" />);

    await user.click(
      await screen.findByRole("switch", {
        name: i18n.t("agents:personalLogin.allowPersonalLogin"),
      }),
    );
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));

    expect(await screen.findByText(i18n.t("common:errors.codes.INVALID_STATE"))).toBeVisible();
  });
});
