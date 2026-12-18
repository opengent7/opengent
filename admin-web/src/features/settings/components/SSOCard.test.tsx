import "~/i18n";

import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api, ApiError } from "~/api/client";
import { SSOCard } from "~/features/settings/components/SSOCard";

type Tenant = components["schemas"]["Tenant"];

const TENANT: Tenant = {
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
};

function wrap(ui: React.ReactElement) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(<QueryClientProvider client={qc}>{ui}</QueryClientProvider>);
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("SSOCard", () => {
  it("shows precomputed callback URL before first save", async () => {
    vi.spyOn(api.tenants, "getSSO").mockRejectedValue(new ApiError(404, "NOT_FOUND", "not found"));

    wrap(<SSOCard tenant={TENANT} />);

    expect(await screen.findByText(/\/api\/v1\/auth\/oidc\/acme\/callback/)).toBeVisible();
    expect(screen.getByRole("button", { name: /测试连接|Test connection/ })).toBeDisabled();
  });

  it("disables testing while unsaved edits are pending", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.tenants, "getSSO").mockResolvedValue({
      protocol: "oidc",
      issuer: "https://idp.example.com",
      client_id: "client-1",
      client_secret_last4: "abcd",
      groups_claim: "groups",
      role_mappings: [],
      default_role: "member",
      enabled: true,
      callback_url: "https://app.example.com/api/v1/auth/oidc/acme/callback",
      login_url: "https://app.example.com/api/v1/auth/oidc/acme/authorize",
    });

    wrap(<SSOCard tenant={TENANT} />);

    const testBtn = await screen.findByRole("button", { name: /测试连接|Test connection/ });
    expect(testBtn).toBeEnabled();

    const issuer = screen.getByLabelText("Issuer");
    await user.type(issuer, "/v2");

    expect(testBtn).toBeDisabled();
    expect(screen.getByText(/请先保存更改再测试|Save changes before testing/)).toBeVisible();
  });

  it("requires re-entering client_secret when changing OIDC issuer", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.tenants, "getSSO").mockResolvedValue({
      protocol: "oidc",
      issuer: "https://idp.example.com",
      client_id: "client-1",
      client_secret_last4: "abcd",
      groups_claim: "groups",
      role_mappings: [],
      default_role: "member",
      enabled: true,
      callback_url: "https://app.example.com/api/v1/auth/oidc/acme/callback",
      login_url: "https://app.example.com/api/v1/auth/oidc/acme/authorize",
    });

    wrap(<SSOCard tenant={TENANT} />);

    const issuer = await screen.findByLabelText("Issuer");
    const saveBtn = screen.getByRole("button", { name: /保存|Save/ });
    expect(saveBtn).toBeEnabled();

    await user.type(issuer, "/v2");
    expect(saveBtn).toBeDisabled();

    const secretInput = screen.getByLabelText(/Client Secret|应用密钥/);
    await user.type(secretInput, "new-secret-value");
    expect(saveBtn).toBeEnabled();
  });

  it("clears the typed client_secret after a successful save", async () => {
    const user = userEvent.setup();
    const config = {
      protocol: "oidc" as const,
      issuer: "https://idp.example.com",
      client_id: "client-1",
      client_secret_last4: "abcd",
      groups_claim: "groups",
      role_mappings: [],
      default_role: "member" as const,
      enabled: true,
      callback_url: "https://app.example.com/api/v1/auth/oidc/acme/callback",
      login_url: "https://app.example.com/api/v1/auth/oidc/acme/authorize",
    };
    vi.spyOn(api.tenants, "getSSO").mockResolvedValue(config);
    const put = vi.spyOn(api.tenants, "putSSO").mockResolvedValue(config);

    wrap(<SSOCard tenant={TENANT} />);

    const secretInput = await screen.findByLabelText(/Client Secret|应用密钥/);
    await user.type(secretInput, "rotated-secret-abcd");
    await user.click(screen.getByRole("button", { name: /保存|Save/ }));

    await vi.waitFor(() => expect(put).toHaveBeenCalledTimes(1));
    await vi.waitFor(() => expect(screen.getByLabelText(/Client Secret|应用密钥/)).toHaveValue(""));
  });
});
