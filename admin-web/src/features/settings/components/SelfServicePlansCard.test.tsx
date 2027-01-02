import "~/i18n";

import type { components } from "@opengent/sdk";
import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import { SelfServicePlansCard } from "~/features/settings/components/SelfServicePlansCard";
import { i18n } from "~/i18n";
import { fillInput, renderWithQueryClient } from "~/test/render";

const mocks = vi.hoisted(() => ({ access: vi.fn() }));
vi.mock("~/features/shell/context", () => ({ useCurrentAccess: mocks.access }));

const ADMIN: TenantAccess = {
  tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};

const TENANT: components["schemas"]["Tenant"] = {
  id: "tnt_acme",
  slug: "acme",
  name: "Acme",
  status: "active",
  plan_id: "pln_150",
  quota_overrides: {},
  quotas: {},
  default_locale: "zh-CN",
  default_timezone: "Asia/Shanghai",
  branding: {},
  security_policy: { min_sandbox_level: "standard", allow_member_capabilities: false },
  created_at: "2026-12-01T00:00:00Z",
};

beforeEach(() => mocks.access.mockReturnValue(ADMIN));

afterEach(() => {
  vi.restoreAllMocks();
});

describe("SelfServicePlansCard capping", () => {
  it("caps >24 plans to 24 initially, pins current plan first, expands on Show more, and filters via search", async () => {
    const plans: components["schemas"]["Plan"][] = Array.from({ length: 200 }, (_, i) => ({
      id: `pln_${i}`,
      key: `plan-${i}`,
      name: `Self Plan ${i}`,
      is_default: i === 0,
      self_service: true,
      default_quotas: { instances: 10 + i },
      max_projects: 5,
      allow_saas_sandbox: false,
      allow_relay: false,
    }));
    vi.spyOn(api.tenants, "listAvailablePlans").mockResolvedValue({ items: plans });
    const user = userEvent.setup();

    const { container } = renderWithQueryClient(<SelfServicePlansCard tenant={TENANT} />);

    expect(await screen.findByTestId("self-service-plan-pln_150")).toBeVisible();
    const initialCards = container.querySelectorAll('[data-testid^="self-service-plan-"]');
    expect(initialCards).toHaveLength(24);
    expect(initialCards[0]?.getAttribute("data-testid")).toBe("self-service-plan-pln_150");

    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.showMore") }));
    expect(container.querySelectorAll('[data-testid^="self-service-plan-"]')).toHaveLength(48);

    const search = screen.getByRole("textbox", {
      name: i18n.t("common:search.placeholderGeneric"),
    });
    await fillInput(user, search, "plan-199");
    expect(await screen.findByTestId("self-service-plan-pln_199")).toBeVisible();
    expect(container.querySelectorAll('[data-testid^="self-service-plan-"]')).toHaveLength(1);
  });
});
