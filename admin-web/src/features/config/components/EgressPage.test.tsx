import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { EgressPage, type EgressSearch } from "~/features/config/components/EgressPage";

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

beforeAll(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  Element.prototype.scrollIntoView ??= () => {};
});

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
  vi.useRealTimers();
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

  it("does not fetch or poll instances on Blocks tab until the instance picker opens", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const listInstances = vi.spyOn(api.instances, "list").mockResolvedValue({
      items: [{ id: "ins_1", name: "dev-box", state: "starting" }],
    } as never);

    setup({ tab: "blocks", status: "pending" });
    const picker = await screen.findByRole("combobox", { name: "实例" });
    expect(listInstances).not.toHaveBeenCalled();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(15_000);
    });
    expect(listInstances).not.toHaveBeenCalled();

    fireEvent.click(picker);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(100);
    });
    await waitFor(() => expect(listInstances).toHaveBeenCalledTimes(1));

    await act(async () => {
      await vi.advanceTimersByTimeAsync(15_000);
    });
    expect(listInstances).toHaveBeenCalledTimes(1);
  });

  it("resolves the selected URL instance display name via instances.get while keeping instances.list at 0 calls when picker is closed", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const listInstances = vi.spyOn(api.instances, "list").mockResolvedValue({ items: [] } as never);
    const getInstance = vi.spyOn(api.instances, "get").mockResolvedValue({
      id: "ins_1",
      name: "payments-worker",
      state: "starting",
    } as never);

    setup({ tab: "blocks", status: "pending", instance: "ins_1" });

    await waitFor(() => expect(getInstance).toHaveBeenCalledTimes(1));
    expect(listInstances).not.toHaveBeenCalled();
    expect(getInstance).toHaveBeenCalledWith(
      expect.objectContaining({
        path: { instance: "ins_1" },
        headers: { "X-OpenGent-Tenant": "acme" },
      }),
    );
    expect(
      await screen.findByRole("combobox", { name: /payments-worker \(ins_1\)/ }),
    ).toHaveTextContent("payments-worker (ins_1)");

    await act(async () => {
      await vi.advanceTimersByTimeAsync(15_000);
    });
    expect(getInstance).toHaveBeenCalledTimes(1);
    expect(listInstances).not.toHaveBeenCalled();
  });

  it("falls back to raw instance id without retrying when instances.get rejects", async () => {
    const listInstances = vi.spyOn(api.instances, "list").mockResolvedValue({ items: [] } as never);
    const getInstance = vi.spyOn(api.instances, "get").mockRejectedValue(new Error("404"));

    setup({ tab: "blocks", status: "pending", instance: "ins_missing" });

    await waitFor(() => expect(getInstance).toHaveBeenCalledTimes(1));
    expect(screen.getByRole("combobox", { name: /ins_missing/ })).toHaveTextContent("ins_missing");
    expect(listInstances).not.toHaveBeenCalled();
  });
});
