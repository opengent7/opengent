import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { EgressPage, type EgressSearch } from "~/features/config/components/EgressPage";
import { Route as EgressRoute } from "~/routes/_app/t/$tenantSlug/config/egress";

let mockNavigateImpl: ((opts: { search: EgressSearch }) => void) | undefined;

vi.mock("@tanstack/react-router", async () => {
  const actual = await vi.importActual("@tanstack/react-router");
  return {
    ...actual,
    useNavigate: () => (opts: { search: EgressSearch }) => mockNavigateImpl?.(opts),
  };
});

const PENDING = {
  id: "egr_1",
  project_id: "prj_1",
  requester_id: "usr_1",
  domain: "internal.example.com",
  ports: [443],
  reason: "build",
  status: "pending",
  created_at: "2026-10-10T00:00:00Z",
};

beforeEach(() => {
  vi.spyOn(api.egress, "listRuleRequests").mockImplementation((async (args: {
    query?: { status?: string };
  }) =>
    args.query?.status === "pending"
      ? { items: [PENDING], total: 1 }
      : { items: [], total: 0 }) as never);
  vi.spyOn(api.egress, "listPresets").mockResolvedValue({
    items: [
      { key: "git_hosting", enabled: true, domains: ["github.com", "gitlab.com"] },
      { key: "package_managers", enabled: false, domains: ["registry.npmjs.org"] },
    ],
  } as never);
  vi.spyOn(api.egress, "listRules").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.egress, "listBlocks").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
});

afterEach(() => {
  vi.restoreAllMocks();
  mockNavigateImpl = undefined;
});

function setup(initial: Partial<EgressSearch> = {}) {
  let current: EgressSearch = { tab: "rules", status: "pending", ...initial };
  const history: EgressSearch[] = [];
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const tree = () => (
    <QueryClientProvider client={client}>
      <EgressPage tenant="acme" search={current} />
    </QueryClientProvider>
  );
  const view = render(tree());
  mockNavigateImpl = ({ search }) => {
    current = search;
    history.push(search);
    view.rerender(tree());
  };
  return { history };
}

describe("EgressPage", () => {
  it("shows only the rules and blocks tabs with presets folded into the rules tab", async () => {
    setup();
    const tabs = await screen.findAllByRole("tab");
    expect(tabs.map((t) => t.textContent)).toEqual(["白名单规则", "拦截记录"]);
    const presets = await screen.findByRole("region", { name: "内置预设" });
    expect(within(presets).getByRole("switch", { name: "Git 托管" })).toBeChecked();
    expect(within(presets).getByRole("switch", { name: "包管理器" })).not.toBeChecked();
  });

  it("maps the legacy ?tab=presets link to the rules tab", async () => {
    setup({ tab: "presets" });
    expect(await screen.findByRole("tab", { name: "白名单规则" })).toHaveAttribute(
      "aria-selected",
      "true",
    );
    expect(await screen.findByRole("region", { name: "内置预设" })).toBeVisible();
  });

  it("opens the requests drawer from the pending banner and clears tab on close", async () => {
    const user = userEvent.setup();
    const { history } = setup();
    const banner = await screen.findByTestId("egress-pending-banner");
    expect(banner).toHaveTextContent("有 1 条放行申请待审批");
    await user.click(within(banner).getByRole("button", { name: "去审批" }));
    expect(history.at(-1)).toMatchObject({ tab: "requests", status: "pending" });
    const sheet = await screen.findByRole("dialog", { name: "放行申请" });
    expect(await within(sheet).findByText("internal.example.com")).toBeVisible();

    await user.keyboard("{Escape}");
    await waitFor(() => expect(history.at(-1)).toMatchObject({ tab: "rules", status: "pending" }));
  });

  it("auto-opens the requests drawer for legacy ?tab=requests links", async () => {
    setup({ tab: "requests", status: "pending" });
    const sheet = await screen.findByRole("dialog", { name: "放行申请" });
    expect(await within(sheet).findByText("internal.example.com")).toBeVisible();
    expect(screen.getByRole("tab", { name: "白名单规则", hidden: true })).toHaveAttribute(
      "aria-selected",
      "true",
    );
  });

  it("keeps the legacy tab values valid in the route search schema", () => {
    const schema = EgressRoute.options.validateSearch as unknown as {
      parse: (v: unknown) => { tab: string; status: string };
    };
    expect(schema.parse({ tab: "presets" }).tab).toBe("presets");
    expect(schema.parse({ tab: "requests", status: "approved" })).toMatchObject({
      tab: "requests",
      status: "approved",
    });
    expect(schema.parse({ tab: "bogus" }).tab).toBe("rules");
  });
});
