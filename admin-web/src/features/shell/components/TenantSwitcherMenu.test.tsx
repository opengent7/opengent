import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api } from "~/api/client";
import {
  indexSearchableTenants,
  MAX_VISIBLE_TENANTS,
  selectVisibleTenants,
  TenantSwitcherMenu,
} from "~/features/shell/components/TenantSwitcherMenu";

type TenantMembership = components["schemas"]["TenantMembership"];

const mocks = vi.hoisted(() => ({
  navigate: vi.fn(),
  pathname: "/t/acme",
  isSuperAdmin: false,
  platform: false,
  tenants: [] as TenantMembership[],
  currentTenant: null as { id: string; slug: string; name: string; status: "active" } | null,
}));

vi.mock("@tanstack/react-router", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@tanstack/react-router")>()),
  useNavigate: () => mocks.navigate,
  useLocation: ({ select }: { select: (location: { pathname: string }) => string }) =>
    select({ pathname: mocks.pathname }),
}));

vi.mock("~/features/shell/context", () => ({
  useMe: () => ({
    user: { id: "usr_1", email: "user@acme.test", is_super_admin: mocks.isSuperAdmin },
    tenants: mocks.tenants,
  }),
  useCurrentTenant: () => mocks.currentTenant,
  useIsPlatformArea: () => mocks.platform,
}));

function makeMemberships(count: number): TenantMembership[] {
  return Array.from({ length: count }, (_, i) => ({
    id: `tnt_${i}`,
    slug: `tenant-${i}`,
    name: `Tenant Org ${i}`,
    status: "active" as const,
    role: "tenant_admin" as const,
  }));
}

function makeTenantSummaries(count: number, offset = 0) {
  return Array.from({ length: count }, (_, i) => ({
    id: `tnt_other_${offset + i}`,
    slug: `other-tenant-${offset + i}`,
    name: `Other Tenant ${offset + i}`,
    status: "active" as const,
  }));
}

function ControlledMenu({
  initialSearch = "",
  onClose = vi.fn(),
}: {
  initialSearch?: string;
  onClose?: () => void;
}) {
  const [search, setSearch] = useState(initialSearch);
  return <TenantSwitcherMenu open search={search} onSearchChange={setSearch} onClose={onClose} />;
}

function renderMenu(props?: { initialSearch?: string; onClose?: () => void }) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <ControlledMenu {...props} />
    </QueryClientProvider>,
  );
}

beforeAll(() => {
  if (typeof globalThis.ResizeObserver === "undefined") {
    globalThis.ResizeObserver = class {
      observe() {}
      unobserve() {}
      disconnect() {}
    };
  }
  if (!Element.prototype.scrollIntoView) {
    Element.prototype.scrollIntoView = () => {};
  }
});

beforeEach(() => {
  mocks.navigate.mockReset();
  mocks.pathname = "/t/acme";
  mocks.isSuperAdmin = false;
  mocks.platform = false;
  mocks.tenants = [];
  mocks.currentTenant = null;
});

afterEach(() => {
  vi.restoreAllMocks();
});

describe("selectVisibleTenants boundary matrix", () => {
  it.each([
    { count: 0, expectedVisible: 0 },
    { count: 1, expectedVisible: 1 },
    { count: MAX_VISIBLE_TENANTS - 1, expectedVisible: MAX_VISIBLE_TENANTS - 1 },
    { count: MAX_VISIBLE_TENANTS, expectedVisible: MAX_VISIBLE_TENANTS },
    { count: MAX_VISIBLE_TENANTS + 1, expectedVisible: MAX_VISIBLE_TENANTS },
  ])(
    "caps empty-search results for $count tenants to $expectedVisible",
    ({ count, expectedVisible }) => {
      const indexed = indexSearchableTenants(makeMemberships(count));
      const res = selectVisibleTenants(indexed, "");
      expect(res.visible).toHaveLength(expectedVisible);
      expect(res.total).toBe(count);
    },
  );

  it.each([
    { total: 60, activeIndex: 0, expectedIndex: 0 },
    { total: 60, activeIndex: 59, expectedIndex: 59 },
    { total: 61, activeIndex: 60, expectedIndex: 0 },
  ])(
    "keeps active tenant at index $activeIndex visible out of $total tenants",
    ({ total, activeIndex, expectedIndex }) => {
      const memberships = makeMemberships(total);
      const indexed = indexSearchableTenants(memberships);
      const activeId = memberships[activeIndex]!.id;
      const res = selectVisibleTenants(indexed, "", activeId);
      expect(res.visible).toHaveLength(Math.min(total, MAX_VISIBLE_TENANTS));
      expect(res.visible[expectedIndex]!.id).toBe(activeId);
      expect(new Set(res.visible.map((m) => m.id)).size).toBe(res.visible.length);
    },
  );

  it("prioritizes exact name/slug matches over >60 prefix matches and preserves matching active tenant", () => {
    const memberships = makeMemberships(300);
    const indexed = indexSearchableTenants(memberships);

    const exactSlug = selectVisibleTenants(indexed, "tenant-1", "tnt_199");
    expect(exactSlug.total).toBeGreaterThan(MAX_VISIBLE_TENANTS);
    expect(exactSlug.visible).toHaveLength(MAX_VISIBLE_TENANTS);
    expect(exactSlug.visible[0]!.slug).toBe("tenant-1");
    expect(exactSlug.visible[1]!.id).toBe("tnt_199");

    const nonMatchingActive = selectVisibleTenants(indexed, "tenant-299", "tnt_0");
    expect(nonMatchingActive.total).toBe(1);
    expect(nonMatchingActive.visible.map((m) => m.id)).toEqual(["tnt_299"]);
  });

  it("handles limit=1 and all-exact overflow while retaining the active tenant", () => {
    const duplicates: TenantMembership[] = Array.from({ length: 5 }, (_, i) => ({
      id: `tnt_${i}`,
      slug: `dup-${i}`,
      name: "Shared Name",
      status: "active" as const,
      role: "tenant_admin" as const,
    }));
    const indexed = indexSearchableTenants(duplicates);

    const single = selectVisibleTenants(indexed, "", "tnt_4", 1);
    expect(single.visible.map((m) => m.id)).toEqual(["tnt_4"]);
    expect(single.total).toBe(5);

    const allExact = selectVisibleTenants(indexed, "shared name", "tnt_4", 2);
    expect(allExact.visible).toHaveLength(2);
    expect(allExact.visible.some((m) => m.id === "tnt_4")).toBe(true);
    expect(allExact.total).toBe(5);
  });

  it("ranks exact slug match ahead of >60 exact-name matches and retains matching active tenant", () => {
    const sameNameTenants: TenantMembership[] = Array.from({ length: 61 }, (_, i) => ({
      id: `tnt_${i}`,
      slug: i === 60 ? "team" : `team-org-${i}`,
      name: "Team",
      status: "active",
      role: "tenant_admin",
    }));
    const indexed = indexSearchableTenants(sameNameTenants);

    const noActive = selectVisibleTenants(indexed, "team", undefined);
    expect(noActive.total).toBe(61);
    expect(noActive.visible).toHaveLength(MAX_VISIBLE_TENANTS);
    expect(noActive.visible[0]!.id).toBe("tnt_60");
    expect(noActive.visible[0]!.slug).toBe("team");
    expect(new Set(noActive.visible.map((m) => m.id)).size).toBe(MAX_VISIBLE_TENANTS);

    const withActiveSlug = selectVisibleTenants(indexed, "team", "tnt_60");
    expect(withActiveSlug.visible).toHaveLength(MAX_VISIBLE_TENANTS);
    expect(withActiveSlug.visible[0]!.id).toBe("tnt_60");
    expect(new Set(withActiveSlug.visible.map((m) => m.id)).size).toBe(MAX_VISIBLE_TENANTS);

    const withOverflowActive = selectVisibleTenants(
      indexSearchableTenants([
        ...sameNameTenants,
        {
          id: "tnt_active_partial",
          slug: "team-extra",
          name: "Team Extra",
          status: "active",
          role: "tenant_admin",
        },
      ]),
      "team",
      "tnt_active_partial",
    );
    expect(withOverflowActive.total).toBe(62);
    expect(withOverflowActive.visible).toHaveLength(MAX_VISIBLE_TENANTS);
    expect(withOverflowActive.visible[0]!.id).toBe("tnt_60");
    expect(withOverflowActive.visible.some((m) => m.id === "tnt_active_partial")).toBe(true);
    expect(new Set(withOverflowActive.visible.map((m) => m.id)).size).toBe(MAX_VISIBLE_TENANTS);
  });

  it("orders exactSlug before exactName before partial regardless of input order", () => {
    const mixed: TenantMembership[] = [
      ...Array.from({ length: 65 }, (_, i) => ({
        id: `partial_${i}`,
        slug: `alpha-sub-${i}`,
        name: `Alpha Sub ${i}`,
        status: "active" as const,
        role: "tenant_admin" as const,
      })),
      {
        id: "exact_name_1",
        slug: "alpha-display-1",
        name: "Alpha",
        status: "active",
        role: "tenant_admin",
      },
      {
        id: "exact_slug_1",
        slug: "alpha",
        name: "Different Display Name",
        status: "active",
        role: "tenant_admin",
      },
    ];
    const res = selectVisibleTenants(indexSearchableTenants(mixed), "alpha", "partial_64");
    expect(res.total).toBe(67);
    expect(res.visible).toHaveLength(MAX_VISIBLE_TENANTS);
    expect(res.visible[0]!.id).toBe("exact_slug_1");
    expect(res.visible[1]!.id).toBe("exact_name_1");
    expect(res.visible[2]!.id).toBe("partial_64");
    expect(new Set(res.visible.map((m) => m.id)).size).toBe(MAX_VISIBLE_TENANTS);
  });

  it.each([
    { label: "limit=0", limit: 0, expectedVisible: 0 },
    { label: "limit=-5", limit: -5, expectedVisible: 0 },
    { label: "limit=-Infinity", limit: Number.NEGATIVE_INFINITY, expectedVisible: 0 },
    { label: "limit=0.9", limit: 0.9, expectedVisible: 0 },
    { label: "limit=NaN (fallback)", limit: Number.NaN, expectedVisible: MAX_VISIBLE_TENANTS },
    { label: "limit=undefined (fallback)", limit: undefined, expectedVisible: MAX_VISIBLE_TENANTS },
    { label: "limit=Infinity (uncapped)", limit: Number.POSITIVE_INFINITY, expectedVisible: 65 },
  ])(
    "respects $label for empty and non-empty searches without injecting active tenant into zero cap",
    ({ limit, expectedVisible }) => {
      const indexed = indexSearchableTenants(makeMemberships(65));

      const emptySearch = selectVisibleTenants(indexed, "", "tnt_64", limit);
      expect(emptySearch.visible).toHaveLength(expectedVisible);
      expect(emptySearch.total).toBe(65);

      const matchedSearch = selectVisibleTenants(indexed, "tenant", "tnt_64", limit);
      expect(matchedSearch.visible).toHaveLength(expectedVisible);
      expect(matchedSearch.total).toBe(65);
    },
  );
});

describe("TenantSwitcherMenu component", () => {
  it("shows empty state when the user has no matching tenants", () => {
    mocks.tenants = [];
    renderMenu();
    expect(screen.getByText("没有匹配的租户")).toBeVisible();
    expect(screen.queryAllByRole("option")).toHaveLength(0);
  });

  it("does not show refine hint at 60 items and shows refine hint at 61 items", () => {
    mocks.tenants = makeMemberships(MAX_VISIBLE_TENANTS);
    const { unmount } = renderMenu();
    expect(screen.getAllByRole("option")).toHaveLength(MAX_VISIBLE_TENANTS);
    expect(screen.queryByText(/继续输入以缩小范围/)).toBeNull();
    unmount();

    mocks.tenants = makeMemberships(MAX_VISIBLE_TENANTS + 1);
    renderMenu();
    expect(screen.getAllByRole("option")).toHaveLength(MAX_VISIBLE_TENANTS);
    expect(screen.getByText(/60 \/ 61/)).toBeVisible();
  });

  it("caps 120 tenants to 60 DOM items, keeps deep active tenant checked, and narrows on search", async () => {
    const user = userEvent.setup();
    const onClose = vi.fn();
    mocks.tenants = makeMemberships(120);
    mocks.currentTenant = {
      id: "tnt_119",
      slug: "tenant-119",
      name: "Tenant Org 119",
      status: "active",
    };

    renderMenu({ onClose });

    expect(screen.getAllByRole("option")).toHaveLength(MAX_VISIBLE_TENANTS);
    expect(screen.getByText(/60 \/ 120/)).toBeVisible();
    const activeOption = screen.getByRole("option", { name: /Tenant Org 119/ });
    expect(activeOption).toHaveAttribute("data-checked", "true");

    const input = screen.getByRole("combobox");
    await fillInput(user, input, "tenant-100");
    const match = await screen.findByRole("option", { name: /Tenant Org 100/ });
    expect(screen.getAllByRole("option")).toHaveLength(1);
    expect(screen.queryByText(/继续输入以缩小范围/)).toBeNull();

    await user.click(match);
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(mocks.navigate).toHaveBeenCalledWith({
      to: "/t/$tenantSlug",
      params: { tenantSlug: "tenant-100" },
    });
  });

  it("caps super-admin otherTenants to 60 and falls back to server refine hint when paginated", async () => {
    mocks.isSuperAdmin = true;
    mocks.tenants = makeMemberships(2);
    const listTenants = vi.spyOn(api.tenants, "list").mockResolvedValue({
      items: makeTenantSummaries(80),
      next_page_token: "next_tok",
    } as never);

    const { unmount } = renderMenu();
    expect(await screen.findByText(/60 \/ 80/)).toBeVisible();
    expect(screen.getAllByRole("option")).toHaveLength(1 + 2 + MAX_VISIBLE_TENANTS);
    unmount();

    listTenants.mockResolvedValue({
      items: makeTenantSummaries(20),
      next_page_token: "next_tok",
    } as never);
    renderMenu();
    expect(await screen.findByText(/仅显示前 20 个/)).toBeVisible();
  });

  it("navigates deleting tenant-admin membership to settings and skips disabled client-only items", async () => {
    const user = userEvent.setup();
    mocks.tenants = [
      {
        id: "tnt_client",
        slug: "client-only",
        name: "Client Only Org",
        status: "active",
        role: "member",
        manages_projects: false,
      },
      {
        id: "tnt_del",
        slug: "deleting-org",
        name: "Deleting Org",
        status: "deleting",
        role: "tenant_admin",
      },
    ];
    mocks.pathname = "/t/acme/usage";

    renderMenu();
    const disabledOption = screen.getByRole("option", { name: /Client Only Org/ });
    expect(disabledOption).toHaveAttribute("aria-disabled", "true");

    await user.click(screen.getByRole("option", { name: /Deleting Org/ }));
    expect(mocks.navigate).toHaveBeenCalledWith({
      to: "/t/$tenantSlug/settings",
      params: { tenantSlug: "deleting-org" },
    });
  });

  it("navigates tenant results via ArrowDown and Enter with decoupled active state", async () => {
    const user = userEvent.setup();
    mocks.tenants = makeMemberships(100);
    renderMenu();

    const input = screen.getByRole("combobox");
    input.focus();
    await user.keyboard("{ArrowDown}{Enter}");
    expect(mocks.navigate).toHaveBeenCalledWith({
      to: "/t/$tenantSlug",
      params: { tenantSlug: "tenant-1" },
    });
  });
});
