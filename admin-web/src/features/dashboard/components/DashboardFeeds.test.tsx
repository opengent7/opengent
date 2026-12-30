import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import { DashboardFeeds, selectTopRecent } from "~/features/dashboard/components/DashboardFeeds";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, to }: { children?: ReactNode; to?: string }) => (
    <a href={to ?? "/"}>{children}</a>
  ),
}));

const accessRef = vi.hoisted(() => ({ current: null as TenantAccess | null }));
vi.mock("~/features/shell/context", async (importOriginal) => ({
  ...(await importOriginal<typeof import("~/features/shell/context")>()),
  useCurrentAccess: () => accessRef.current,
}));

afterEach(() => {
  vi.restoreAllMocks();
  accessRef.current = null;
});

type Item = { id: string; updated_at: string };

function referenceTopRecent(items: readonly Item[], limit: number): Item[] {
  if (limit <= 0) return [];
  return [...items].sort((a, b) => b.updated_at.localeCompare(a.updated_at)).slice(0, limit);
}

describe("selectTopRecent boundary matrix", () => {
  it.each([0, 1, 6, 7, 2500])(
    "matches full .sort().slice(0, 6) bit-for-bit including ties for N=%i",
    (n) => {
      const items: Item[] = Array.from({ length: n }, (_, i) => {
        const bucket = (i * 37) % Math.max(1, Math.floor(n / 4) || 1);
        const ts = new Date(Date.UTC(2026, 0, 1) + bucket * 60_000).toISOString();
        return { id: `item_${i}`, updated_at: ts };
      });
      expect(selectTopRecent(items, 6)).toEqual(referenceTopRecent(items, 6));
    },
  );

  it("preserves exact stable input order when all timestamps are identical", () => {
    const items: Item[] = Array.from({ length: 20 }, (_, i) => ({
      id: `same_${i}`,
      updated_at: "2026-12-01T10:00:00Z",
    }));
    expect(selectTopRecent(items, 6).map((x) => x.id)).toEqual([
      "same_0",
      "same_1",
      "same_2",
      "same_3",
      "same_4",
      "same_5",
    ]);
    expect(selectTopRecent(items, 0)).toEqual([]);
  });

  it("handles ties straddling the 6th-place cutoff across strictly newer insertions", () => {
    const items: Item[] = [
      { id: "t1", updated_at: "2026-12-01T10:00:00Z" },
      { id: "t2", updated_at: "2026-12-01T10:00:00Z" },
      { id: "t3", updated_at: "2026-12-01T10:00:00Z" },
      { id: "t4", updated_at: "2026-12-01T10:00:00Z" },
      { id: "n1", updated_at: "2026-12-02T10:00:00Z" },
      { id: "t5", updated_at: "2026-12-01T10:00:00Z" },
      { id: "n2", updated_at: "2026-12-02T10:00:00Z" },
      { id: "n3", updated_at: "2026-12-03T10:00:00Z" },
      { id: "t6", updated_at: "2026-12-01T10:00:00Z" },
    ];
    expect(selectTopRecent(items, 6)).toEqual(referenceTopRecent(items, 6));
  });

  it("renders the exact top-6 capabilities across 2,500 items with cross-bucket tie-breaking parity", async () => {
    accessRef.current = {
      tenant: { id: "tnt_1", slug: "acme", name: "Acme", status: "active" },
      isSuperAdmin: false,
      tenantRole: "tenant_admin",
      viaPlatform: false,
      managedProjectIds: [],
    };
    const makeBucket = (prefix: string, count: number) =>
      Array.from({ length: count }, (_, i) => ({
        id: `${prefix}_${i}`,
        name: `${prefix}-${i}`,
        description: `${prefix} desc`,
        status: "active",
        updated_at:
          i === 0
            ? "2026-12-30T12:00:00Z"
            : i === 1
              ? "2026-12-29T12:00:00Z"
              : new Date(Date.UTC(2026, 0, 1) + i * 1000).toISOString(),
      }));

    vi.spyOn(api.skills, "list").mockResolvedValue({ items: makeBucket("skill", 500) } as never);
    vi.spyOn(api.mcpServers, "list").mockResolvedValue({ items: makeBucket("mcp", 500) } as never);
    vi.spyOn(api.agentPlugins, "list").mockResolvedValue({
      items: makeBucket("plugin", 500),
    } as never);
    vi.spyOn(api.instructions, "list").mockResolvedValue({
      items: makeBucket("instr", 500),
    } as never);
    vi.spyOn(api.subagents, "list").mockResolvedValue({
      items: makeBucket("subagent", 500),
    } as never);
    vi.spyOn(api.operations, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.auditLogs, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] } as never);

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qc}>
        <DashboardFeeds tenant="acme" />
      </QueryClientProvider>,
    );

    const capCardHeading = await screen.findByText("最近更新的能力");
    const capCard = capCardHeading.closest("[data-slot=card]") as HTMLElement;
    const rows = await within(capCard).findAllByRole("listitem");
    expect(rows).toHaveLength(6);
    expect(rows.map((r) => r.textContent)).toEqual([
      expect.stringContaining("skill-0"),
      expect.stringContaining("mcp-0"),
      expect.stringContaining("plugin-0"),
      expect.stringContaining("instr-0"),
      expect.stringContaining("subagent-0"),
      expect.stringContaining("skill-1"),
    ]);
  });
});
