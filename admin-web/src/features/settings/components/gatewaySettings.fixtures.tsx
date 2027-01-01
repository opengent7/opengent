import type { components } from "@opengent/sdk";
import { vi } from "vite-plus/test";

import { api } from "~/api/client";
import { Sheet, SheetContent } from "~/components/ui/sheet";
import { GatewaySettingsForm } from "~/features/model-gateway/components/GatewaySettingsDrawerBody";
import { renderWithQueryClient } from "~/test/render";

export const GATEWAY_TEST_TENANT = {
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
  created_at: "2026-10-25T08:00:00Z",
} as components["schemas"]["Tenant"];

export function renderGatewaySettingsDrawer(
  tenant: components["schemas"]["Tenant"] = GATEWAY_TEST_TENANT,
  options?: { onOpenPii?: () => void },
) {
  const save = vi.spyOn(api.tenants, "setSecurityPolicy").mockResolvedValue(tenant);
  renderWithQueryClient(
    <Sheet open>
      <SheetContent className="w-full sm:max-w-xl">
        <GatewaySettingsForm
          tenant="acme"
          policy={tenant.security_policy}
          onClose={() => {}}
          onOpenPii={options?.onOpenPii}
        />
      </SheetContent>
    </Sheet>,
  );
  return save;
}
