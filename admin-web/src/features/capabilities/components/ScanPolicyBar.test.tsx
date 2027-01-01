import type { components } from "@opengent/sdk";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { McpStdioScanPolicyBar } from "~/features/capabilities/components/McpStdioScanPolicyBar";
import { SkillScanPolicyBar } from "~/features/capabilities/components/SkillScanPolicyBar";
import { renderWithQueryClient } from "~/test/render";

const canMock = vi.hoisted(() => ({ allowed: true }));

vi.mock("~/features/access/useCan", () => ({
  useCan: () => canMock.allowed,
}));

function makeTenant(
  overrides: Partial<components["schemas"]["TenantSecurityPolicy"]> = {},
): components["schemas"]["Tenant"] {
  return {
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
    security_policy: {
      min_sandbox_level: "standard",
      allow_member_capabilities: true,
      platform_model_gateway_d129: {
        allow_body_capture: false,
        allow_otlp_body_export: false,
        allow_pii_audit_records: false,
        allow_upstream_error_echo: false,
        allow_policy_system_prompt: false,
        allow_policy_regex: false,
        allow_provider_plugins: false,
        body_capture_max_bytes: 16384,
        body_capture_retention_days: 7,
      },
      ...overrides,
    },
    created_at: "2026-10-25T08:00:00Z",
  } as components["schemas"]["Tenant"];
}

afterEach(() => {
  canMock.allowed = true;
  vi.restoreAllMocks();
});

describe("SkillScanPolicyBar and McpStdioScanPolicyBar", () => {
  it("defaults to warn and toggles SkillScanPolicyBar to block without sending platform_model_gateway_d129", async () => {
    const user = userEvent.setup();
    const tenant = makeTenant();
    vi.spyOn(api.tenants, "get").mockResolvedValue(tenant);
    const save = vi.spyOn(api.tenants, "setSecurityPolicy").mockResolvedValue(tenant);

    renderWithQueryClient(<SkillScanPolicyBar tenant="acme" />);

    expect(await screen.findByText("高危 Skill 处理方式")).toBeVisible();
    const warnBtn = screen.getByRole("button", { name: "仅告警（默认）" });
    const blockBtn = screen.getByRole("button", { name: "阻断发布与下发" });
    expect(warnBtn).toHaveAttribute("aria-pressed", "true");
    expect(blockBtn).toHaveAttribute("aria-pressed", "false");

    await user.click(blockBtn);
    await waitFor(() =>
      expect(save).toHaveBeenCalledWith({
        path: { tenant: "acme" },
        body: expect.objectContaining({ skill_scan_high_action: "block" }),
      }),
    );
    expect(save.mock.calls[0]?.[0].body).not.toHaveProperty("platform_model_gateway_d129");
  });

  it("toggles McpStdioScanPolicyBar from block back to warn", async () => {
    const user = userEvent.setup();
    const tenant = makeTenant({ mcp_stdio_scan_high_action: "block" });
    vi.spyOn(api.tenants, "get").mockResolvedValue(tenant);
    const save = vi.spyOn(api.tenants, "setSecurityPolicy").mockResolvedValue(tenant);

    renderWithQueryClient(<McpStdioScanPolicyBar tenant="acme" />);

    expect(await screen.findByText("高危本地 MCP Server（stdio）处理方式")).toBeVisible();
    const warnBtn = screen.getByRole("button", { name: "仅告警（默认）" });
    const blockBtn = screen.getByRole("button", { name: "阻断保存与下发" });
    expect(blockBtn).toHaveAttribute("aria-pressed", "true");

    await user.click(warnBtn);
    await waitFor(() =>
      expect(save).toHaveBeenCalledWith({
        path: { tenant: "acme" },
        body: expect.objectContaining({ mcp_stdio_scan_high_action: "warn" }),
      }),
    );
  });

  it("shows read-only status without toggle controls when settings.view is denied", async () => {
    canMock.allowed = false;
    vi.spyOn(api.tenants, "get").mockResolvedValue(makeTenant());

    renderWithQueryClient(<SkillScanPolicyBar tenant="acme" />);

    expect(await screen.findByText("高危 Skill 处理方式")).toBeVisible();
    expect(screen.getByText("仅告警（默认）")).toBeVisible();
    expect(screen.queryByRole("button", { name: "阻断发布与下发" })).toBeNull();
  });
});
