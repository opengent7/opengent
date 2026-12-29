import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { EvalSuite } from "~/features/agent-eval/api";
import { EvalSuitesPage } from "~/features/agent-eval/components/EvalSuitesPage";
import { renderWithQueryClient } from "~/test/render";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, className }: { children?: ReactNode; className?: string }) => (
    <a href="#mock" className={className}>
      {children}
    </a>
  ),
  useNavigate: () => vi.fn(),
}));

afterEach(() => vi.restoreAllMocks());

function makeSuite(i: number): EvalSuite {
  return {
    id: `evs_${i}`,
    tenant_id: "tnt_acme",
    project_id: "prj_1",
    name: `Suite ${String(i).padStart(4, "0")}`,
    description: `Description ${i}`,
    seed_kind: "git_ref",
    seed_ref: `https://example.com/repo.git@sha${i}`,
    seed_digest: `sha256:${i}`,
    verify_recipe: { recipe_id: "verify", command: ["go", "test", "./..."] },
    capture_enabled: i % 2 === 0,
    capture_epoch: i % 3,
    created_by: "usr_1",
    created_at: "2026-12-10T00:00:00Z",
    updated_at: "2026-12-10T00:00:00Z",
  };
}

describe("EvalSuitesPage virtualization", () => {
  it("renders up to 80 suites without virtualization", async () => {
    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [{ id: "prj_1", name: "Web" }],
    } as never);
    vi.spyOn(api.agentEval, "listEvalSuites").mockResolvedValue({
      items: Array.from({ length: 80 }, (_, i) => makeSuite(i)),
    });

    renderWithQueryClient(<EvalSuitesPage tenant="acme" />);

    const table = await screen.findByRole("table");
    expect(table).not.toHaveAttribute("aria-rowcount");
    expect(within(table).getAllByRole("row")).toHaveLength(81);
    expect(within(table).getByText("Suite 0079")).toBeInTheDocument();
  });

  it("virtualizes 3,000 suites and updates the visible slice on scroll", async () => {
    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [{ id: "prj_1", name: "Web" }],
    } as never);
    vi.spyOn(api.agentEval, "listEvalSuites").mockResolvedValue({
      items: Array.from({ length: 3000 }, (_, i) => makeSuite(i)),
    });

    renderWithQueryClient(<EvalSuitesPage tenant="acme" />);

    const table = await screen.findByRole("table");
    expect(table).toHaveAttribute("aria-rowcount", "3001");
    expect(within(table).getAllByRole("row").length).toBeLessThan(40);
    expect(within(table).getByText("Suite 0000")).toBeInTheDocument();
    expect(within(table).queryByText("Suite 2999")).not.toBeInTheDocument();

    const scroller = table.closest('[data-slot="table-container"]') as HTMLElement;
    expect(scroller).not.toBeNull();
    scroller.scrollTop = 1500 * 60;
    fireEvent.scroll(scroller);

    await waitFor(() => expect(within(table).getByText("Suite 1500")).toBeInTheDocument());
    expect(within(table).queryByText("Suite 0000")).not.toBeInTheDocument();
  });

  it("accounts for sticky thead and measured wrapped row heights when scrolling to the bottom", async () => {
    const total = 120;
    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [{ id: "prj_1", name: "Web" }],
    } as never);
    vi.spyOn(api.agentEval, "listEvalSuites").mockResolvedValue({
      items: Array.from({ length: total }, (_, i) => makeSuite(i)),
    });

    renderWithQueryClient(<EvalSuitesPage tenant="acme" />);

    const table = await screen.findByRole("table");
    const scroller = table.closest('[data-slot="table-container"]') as HTMLElement;
    const thead = table.querySelector("thead") as HTMLElement;
    const headerHeight = 40;
    const viewportHeight = 360;

    Object.defineProperty(scroller, "clientHeight", { value: viewportHeight, configurable: true });
    vi.spyOn(thead, "getBoundingClientRect").mockReturnValue({
      height: headerHeight,
    } as DOMRect);

    for (const row of table.querySelectorAll<HTMLElement>("[data-virtual-index]")) {
      vi.spyOn(row, "getBoundingClientRect").mockReturnValue({ height: 120 } as DOMRect);
    }
    fireEvent.scroll(scroller);

    const measuredInitialCount = table.querySelectorAll("[data-virtual-index]").length;
    await waitFor(() => {
      const nextCount = table.querySelectorAll("[data-virtual-index]").length;
      expect(nextCount).toBeLessThan(measuredInitialCount);
    });

    const measuredSet = new Set<number>();
    const totalBodyHeight = Array.from({ length: total }, (_, i) => {
      if (i < measuredInitialCount) {
        measuredSet.add(i);
        return 120;
      }
      return 60;
    }).reduce((a, b) => a + b, 0);
    const physicalBottom = headerHeight + totalBodyHeight - viewportHeight;
    scroller.scrollTop = physicalBottom;
    fireEvent.scroll(scroller);

    await waitFor(() => expect(within(table).getByText("Suite 0119")).toBeInTheDocument());
    expect(scroller.scrollTop).toBe(physicalBottom);
    expect(table.querySelector('tbody > tr[data-slot="table-spacer"]:last-child')).toBeNull();
    expect(measuredSet.size).toBeGreaterThan(0);
  });
});
