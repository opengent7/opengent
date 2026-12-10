import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { McpStdioScanPolicyBar } from "~/features/capabilities/components/McpStdioScanPolicyBar";
import { renderWithQueryClient } from "~/test/render";

vi.mock("~/features/access/useCan", () => ({
  useCan: () => true,
}));

afterEach(() => vi.restoreAllMocks());

const BASE_TENANT = {
  id: "tnt_1",
  slug: "acme",
  name: "Acme",
  status: "active",
  plan_id: "pln_1",
  default_locale: "zh-CN",
  default_timezone: "UTC",
  quotas: {
    max_projects: 10,
    max_members: 10,
    max_instances: 10,
    max_running_instances: 10,
    max_cpu_millicores: 1000,
    max_memory_mib: 1024,
    max_disk_gib: 10,
    max_snapshots_per_instance: 5,
    max_snapshot_bytes: 1024,
    max_egress_rules: 10,
  },
  quota_overrides: {},
  branding: {},
  security_policy: {
    min_sandbox_level: "standard",
    allow_member_capabilities: true,
    allow_direct_model_keys: true,
    skill_scan_high_action: "warn",
    mcp_stdio_scan_high_action: "warn",
  },
  created_at: "2026-01-01T00:00:00Z",
} as const;

it("displays current stdio MCP scan policy and saves switching to block", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.tenants, "get").mockResolvedValue(BASE_TENANT as never);
  const save = vi.spyOn(api.tenants, "setSecurityPolicy").mockResolvedValue({
    ...BASE_TENANT,
    security_policy: { ...BASE_TENANT.security_policy, mcp_stdio_scan_high_action: "block" },
  } as never);

  renderWithQueryClient(<McpStdioScanPolicyBar tenant="acme" />);

  const trigger = await screen.findByRole("combobox", { name: "高危 stdio MCP 安全扫描处置策略" });
  expect(trigger).toHaveTextContent("仅告警（默认）");

  await user.click(trigger);
  await user.click(await screen.findByRole("option", { name: "阻断保存与下发" }));

  await waitFor(() =>
    expect(save).toHaveBeenCalledWith({
      path: { tenant: "acme" },
      body: expect.objectContaining({
        mcp_stdio_scan_high_action: "block",
      }),
    }),
  );
});
