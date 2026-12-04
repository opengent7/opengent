import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { SecurityCard } from "~/features/settings/components/SecurityCard";

const BASE_TENANT = {
  id: "tnt_acme",
  slug: "acme",
  name: "Acme",
  status: "active",
  plan_id: "pln_default",
  default_locale: "zh-CN",
  default_timezone: "UTC",
  quota_overrides: {},
  quotas: {},
  branding: {},
  security_policy: { min_sandbox_level: "standard", allow_member_capabilities: true },
  created_at: "2026-12-04T08:00:00Z",
} as components["schemas"]["Tenant"];

afterEach(() => vi.restoreAllMocks());

describe("SecurityCard instance_model_gateway default", () => {
  it("defaults instance_model_gateway to on when omitted and saves false when toggled off", async () => {
    const user = userEvent.setup();
    const save = vi.spyOn(api.tenants, "setSecurityPolicy").mockResolvedValue(BASE_TENANT);
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <SecurityCard tenant={BASE_TENANT} />
      </QueryClientProvider>,
    );
    const toggle = screen.getByRole("switch", { name: "实例经模型网关使用模型" });
    expect(toggle).toBeChecked();
    expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
    await user.click(toggle);
    expect(toggle).not.toBeChecked();
    await user.click(screen.getByRole("button", { name: "保存" }));
    await waitFor(() =>
      expect(save).toHaveBeenCalledWith({
        path: { tenant: "acme" },
        body: expect.objectContaining({ instance_model_gateway: false }),
      }),
    );
  });
});
