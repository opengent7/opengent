import { useState } from "react";
import { type components, type ResultOf } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { Toaster } from "~/components/ui/toast";
import { EgressPage, type EgressSearch } from "~/features/config/components/EgressPage";
import { EgressRequestsTable } from "~/features/config/components/EgressRequestsTable";
import { i18n } from "~/i18n";
import { setCurrentTimeZone } from "~/lib/timezones";

let mockNavigateImpl: ((opts: { search: EgressSearch }) => void) | undefined;

vi.mock("@tanstack/react-router", async () => {
  const actual = await vi.importActual("@tanstack/react-router");
  return {
    ...actual,
    Link: ({ children, ...rest }: { children?: React.ReactNode }) => (
      <a {...(rest as React.AnchorHTMLAttributes<HTMLAnchorElement>)}>{children}</a>
    ),
    useNavigate: () => (opts: { search: EgressSearch }) => mockNavigateImpl?.(opts),
  };
});

type RequestStatus = components["schemas"]["EgressRuleRequest"]["status"];
type EgressRequestList = ResultOf<"egress", "listRuleRequests">;
type EgressBlockList = ResultOf<"egress", "listBlocks">;

function Harness() {
  const [status, setStatus] = useState<RequestStatus>("pending");
  return (
    <EgressRequestsTable
      tenant="acme"
      status={status}
      onStatusChange={setStatus}
      canDecide={false}
    />
  );
}

afterEach(() => {
  mockNavigateImpl = undefined;
  sessionStorage.clear();
  setCurrentTimeZone("UTC");
  vi.restoreAllMocks();
});

describe("EgressRequestsTable", () => {
  it("clears page cursor when switching status A -> B -> A without paging on B", async () => {
    const calls: Array<{ status?: string; page_token?: string }> = [];
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] });
    vi.spyOn(api.egress, "listRuleRequests").mockImplementation(
      async (args): Promise<EgressRequestList> => {
        const q = args?.query ?? {};
        calls.push({ status: q.status, page_token: q.page_token });
        if (q.status === "pending" && !q.page_token) {
          return {
            items: [
              {
                id: "egr_1",
                project_id: "prj_1",
                domain: "page1.example.com",
                cidr: "",
                ports: [443],
                private: false,
                reason: "need api",
                status: "pending",
                decision_reason: "",
                requested_by: "usr_1",
                created_at: "2026-10-10T00:00:00Z",
              },
            ],
            next_page_token: "tok_pending_p2",
          };
        }
        if (q.status === "pending" && q.page_token === "tok_pending_p2") {
          return {
            items: [
              {
                id: "egr_2",
                project_id: "prj_1",
                domain: "page2.example.com",
                cidr: "",
                ports: [443],
                private: false,
                reason: "need api 2",
                status: "pending",
                decision_reason: "",
                requested_by: "usr_1",
                created_at: "2026-10-10T00:00:00Z",
              },
            ],
          };
        }
        return { items: [] };
      },
    );

    const client = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    const user = userEvent.setup();
    render(
      <QueryClientProvider client={client}>
        <Toaster>
          <Harness />
        </Toaster>
      </QueryClientProvider>,
    );

    await waitFor(() => expect(screen.getByText("page1.example.com")).toBeVisible());
    await user.click(screen.getByRole("button", { name: i18n.t("common:table.next") }));
    await waitFor(() => expect(screen.getByText("page2.example.com")).toBeVisible());

    await user.click(
      screen.getByRole("button", { name: i18n.t("config:egress.statuses.approved") }),
    );
    await waitFor(() =>
      expect(calls.some((c) => c.status === "approved" && c.page_token === undefined)).toBe(true),
    );

    await user.click(
      screen.getByRole("button", { name: i18n.t("config:egress.statuses.pending") }),
    );
    await waitFor(() => expect(screen.getByText("page1.example.com")).toBeVisible());
    expect(screen.queryByText("page2.example.com")).toBeNull();
    expect(calls.at(-1)).toEqual({ status: "pending", page_token: undefined });
  });

  it("isolates EgressPage blocks cursor history across timezones and tenants sharing local datetime strings", async () => {
    setCurrentTimeZone("UTC");
    let activeTenant = "acme";
    vi.spyOn(api.egress, "listRuleRequests").mockResolvedValue({ items: [], total: 0 });
    vi.spyOn(api.egress, "listBlocks").mockImplementation(
      async (args): Promise<EgressBlockList> => {
        const q = args?.query ?? {};
        const mkBlock = (id: string, host: string) => ({
          id,
          instance_id: "ins_1",
          project_id: "prj_1",
          host,
          addr: "203.0.113.10",
          port: 443,
          reason: "not_allowed" as const,
          count: 1,
          first_seen_at: "2026-10-10T00:00:00Z",
          last_seen_at: "2026-10-10T00:00:00Z",
        });
        if (activeTenant === "beta") {
          if (!q.page_token) {
            return {
              items: [mkBlock("blk_b1", "beta-p1.example.com")],
              next_page_token: "tok_shared",
            };
          }
          return { items: [mkBlock("blk_b2", "beta-p2.example.com")] };
        }
        if (q.until === "2026-10-10T12:00:00.000Z") {
          if (!q.page_token) {
            return { items: [mkBlock("blk_1", "utc-p1.example.com")], next_page_token: "tok_p2" };
          }
          if (q.page_token === "tok_p2") {
            return {
              items: [mkBlock("blk_2", "utc-p2.example.com")],
              next_page_token: "tok_shared",
            };
          }
          return { items: [mkBlock("blk_3", "utc-p3.example.com")] };
        }
        if (q.until === "2026-10-10T04:00:00.000Z") {
          if (!q.page_token) {
            return {
              items: [mkBlock("blk_sh_1", "shanghai-p1.example.com")],
              next_page_token: "tok_shared",
            };
          }
          return { items: [mkBlock("blk_sh_2", "shanghai-p2.example.com")] };
        }
        return { items: [] };
      },
    );

    let currentSearch: EgressSearch = {
      tab: "blocks",
      status: "pending",
      until: "2026-10-10T12:00",
    };
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const tree = () => (
      <QueryClientProvider client={client}>
        <Toaster>
          <EgressPage tenant={activeTenant} search={currentSearch} />
        </Toaster>
      </QueryClientProvider>
    );
    const view = render(tree());
    mockNavigateImpl = ({ search: next }) => {
      currentSearch = next;
      view.rerender(tree());
    };
    const setView = (patch: { tenant?: string; search?: Partial<EgressSearch> }) => {
      if (patch.tenant !== undefined) activeTenant = patch.tenant;
      if (patch.search !== undefined) currentSearch = { ...currentSearch, ...patch.search };
      view.rerender(tree());
    };

    const user = userEvent.setup();

    await waitFor(() => expect(screen.getByText("utc-p1.example.com")).toBeVisible());
    await user.click(screen.getByRole("button", { name: i18n.t("common:table.next") }));
    await waitFor(() => expect(screen.getByText("utc-p2.example.com")).toBeVisible());
    await user.click(screen.getByRole("button", { name: i18n.t("common:table.next") }));
    await waitFor(() => expect(screen.getByText("utc-p3.example.com")).toBeVisible());

    act(() => {
      setCurrentTimeZone("Asia/Shanghai");
      setView({ search: { cursor: undefined } });
    });
    await waitFor(() => expect(screen.getByText("shanghai-p1.example.com")).toBeVisible());
    await user.click(screen.getByRole("button", { name: i18n.t("common:table.next") }));
    await waitFor(() => expect(screen.getByText("shanghai-p2.example.com")).toBeVisible());

    act(() => {
      setCurrentTimeZone("UTC");
      setView({ tenant: "beta", search: { cursor: undefined } });
    });
    await waitFor(() => expect(screen.getByText("beta-p1.example.com")).toBeVisible());
    await user.click(screen.getByRole("button", { name: i18n.t("common:table.next") }));
    await waitFor(() => expect(screen.getByText("beta-p2.example.com")).toBeVisible());

    act(() => {
      setView({ tenant: "acme", search: { cursor: "tok_shared" } });
    });
    await waitFor(() => expect(screen.getByText("utc-p3.example.com")).toBeVisible());
    await user.click(screen.getByRole("button", { name: i18n.t("common:table.prev") }));
    await waitFor(() => expect(screen.getByText("utc-p2.example.com")).toBeVisible());
  });

  it.each([
    {
      label: "resolves known project names and falls back to unknown IDs via O(1) Map lookup",
      projects: [{ id: "prj_1", name: "Payments" }],
      projectIds: ["prj_1", "prj_unknown"],
      expected: ["Payments", "prj_unknown"],
    },
    {
      label: "falls back to raw IDs when projects list is empty",
      projects: [],
      projectIds: ["prj_only"],
      expected: ["prj_only"],
    },
  ])("$label", async ({ projects, projectIds, expected }) => {
    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: projects.map((p) => ({
        ...p,
        tenant_id: "tnt_acme",
        slug: p.id,
        description: "",
        status: "active",
        created_at: "2026-01-01T00:00:00Z",
        updated_at: "2026-01-01T00:00:00Z",
      })) as never,
    });
    vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] });
    vi.spyOn(api.egress, "listRuleRequests").mockResolvedValue({
      items: projectIds.map((pid, idx) => ({
        id: `egr_${idx}`,
        project_id: pid,
        domain: `host-${idx}.example.com`,
        cidr: "",
        ports: [443],
        private: false,
        reason: "need outbound",
        status: "pending",
        decision_reason: "",
        requested_by: "usr_1",
        created_at: "2026-10-10T00:00:00Z",
      })),
    });

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <Toaster>
          <EgressRequestsTable
            tenant="acme"
            status="pending"
            onStatusChange={vi.fn()}
            canDecide={false}
          />
        </Toaster>
      </QueryClientProvider>,
    );

    for (const label of expected) {
      await waitFor(() => expect(screen.getByText(label)).toBeVisible());
    }
  });

  it("skips api.projects.list and uses api.projects.get when projectId is provided", async () => {
    const listProjects = vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
    const getProject = vi.spyOn(api.projects, "get").mockResolvedValue({
      id: "prj_1",
      name: "Core Platform",
      slug: "core",
    } as never);
    vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] });
    vi.spyOn(api.egress, "listRuleRequests").mockResolvedValue({
      items: [
        {
          id: "egr_1",
          project_id: "prj_1",
          domain: "api.stripe.com",
          cidr: "",
          ports: [443],
          private: false,
          reason: "billing",
          status: "pending",
          decision_reason: "",
          requested_by: "usr_1",
          created_at: "2026-10-10T00:00:00Z",
        },
      ],
    });

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <Toaster>
          <EgressRequestsTable
            tenant="acme"
            projectId="prj_1"
            status="pending"
            onStatusChange={vi.fn()}
            canDecide={false}
          />
        </Toaster>
      </QueryClientProvider>,
    );

    expect(await screen.findByText("api.stripe.com")).toBeVisible();
    await waitFor(() => expect(getProject).toHaveBeenCalledTimes(1));
    expect(listProjects).not.toHaveBeenCalled();
  });
});
