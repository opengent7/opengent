import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { EvalRecordedFixture, EvalRun, EvalSuite } from "~/features/agent-eval/api";
import { EvalSuiteDetailPage } from "~/features/agent-eval/components/EvalSuiteDetailPage";
import { renderWithQueryClient } from "~/test/render";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, ...rest }: { children: React.ReactNode }) => <a {...rest}>{children}</a>,
  useNavigate: () => vi.fn(),
}));

vi.mock("~/features/shell/context", () => ({
  useCurrentTenant: () => ({ id: "tnt_acme", slug: "acme", name: "Acme", status: "active" }),
}));

afterEach(() => vi.restoreAllMocks());

const SUITE: EvalSuite = {
  id: "evs_1",
  tenant_id: "tnt_acme",
  project_id: "prj_1",
  name: "Core Suite",
  description: "",
  seed_kind: "git_ref",
  seed_ref: "https://example.com/repo.git@main",
  seed_digest: "",
  verify_recipe: {},
  capture_enabled: false,
  capture_epoch: 1,
  created_by: "usr_1",
  created_at: "2026-12-10T00:00:00Z",
  updated_at: "2026-12-10T00:00:00Z",
};

function makeRun(i: number): EvalRun {
  return {
    id: `evr_${String(i).padStart(4, "0")}`,
    tenant_id: "tnt_acme",
    suite_id: "evs_1",
    run_kind: "ab",
    verdict_mode: "advisory",
    status: "completed",
    arms: [{ arm_key: "control", route_group_id: "mrg_1" }],
    summary: {
      verdict_mode: "advisory",
      shadow_traffic_denied: true,
      fleet_scaling_status: "disabled",
      arms: [],
    },
    started_at: "2026-12-10T00:00:00Z",
    finished_at: "2026-12-10T00:05:00Z",
    created_by: "usr_1",
    created_at: "2026-12-10T00:00:00Z",
    updated_at: "2026-12-10T00:05:00Z",
  };
}

function makeFixture(i: number): EvalRecordedFixture {
  return {
    id: `evf_${String(i).padStart(4, "0")}`,
    tenant_id: "tnt_acme",
    suite_id: "evs_1",
    source_trial_id: `evt_${i}`,
    source_kind: "eval_trial",
    name: `Fixture ${String(i).padStart(4, "0")}`,
    fixture_digest: `sha256:${i}`,
    secret_scan_status: i === 0 ? "blocked" : "clean",
    secret_scan_findings:
      i === 0 ? [{ rule: "openai_api_key", turn_index: 1, field: "response_body" }] : [],
    created_by: "usr_1",
    created_at: "2026-12-10T00:00:00Z",
    updated_at: "2026-12-10T00:00:00Z",
  };
}

describe("EvalSuiteDetailPage", () => {
  it("formats EvalSecretScanFinding objects cleanly without [object Object] and gates inactive runs query", async () => {
    vi.spyOn(api.agentEval, "getEvalSuite").mockResolvedValue(SUITE);
    const listRuns = vi.spyOn(api.agentEval, "listEvalRuns").mockResolvedValue({ items: [] });
    const listFixtures = vi
      .spyOn(api.agentEval, "listEvalRecordedFixtures")
      .mockResolvedValue({ items: [makeFixture(0)] });

    renderWithQueryClient(<EvalSuiteDetailPage tenant="acme" suiteId="evs_1" tab="fixtures" />);

    expect(await screen.findByText(/openai_api_key \(#1 \/ response_body\)/)).toBeVisible();
    expect(screen.queryByText(/\[object Object\]/)).toBeNull();
    expect(listFixtures).toHaveBeenCalledTimes(1);
    expect(listRuns).not.toHaveBeenCalled();
    expect(screen.getByRole("tab", { name: "运行记录" })).toBeInTheDocument();
    expect(screen.getByRole("tab", { name: "录制样本（1）" })).toBeInTheDocument();
  });

  it("virtualizes 1,500 runs on runs tab without fetching fixtures", async () => {
    vi.spyOn(api.agentEval, "getEvalSuite").mockResolvedValue(SUITE);
    const listRuns = vi
      .spyOn(api.agentEval, "listEvalRuns")
      .mockResolvedValue({ items: Array.from({ length: 1500 }, (_, i) => makeRun(i)) });
    const listFixtures = vi
      .spyOn(api.agentEval, "listEvalRecordedFixtures")
      .mockResolvedValue({ items: [] });

    renderWithQueryClient(<EvalSuiteDetailPage tenant="acme" suiteId="evs_1" tab="runs" />);

    const table = await screen.findByRole("table");
    expect(listRuns).toHaveBeenCalledTimes(1);
    expect(listFixtures).not.toHaveBeenCalled();
    expect(table).toHaveAttribute("aria-rowcount", "1501");
    expect(within(table).getAllByRole("row").length).toBeLessThan(40);
    expect(within(table).getByText("evr_0000")).toBeInTheDocument();
    expect(within(table).queryByText("evr_1499")).not.toBeInTheDocument();
    expect(screen.getByRole("tab", { name: "运行记录（1500）" })).toBeInTheDocument();
    expect(screen.getByRole("tab", { name: "录制样本" })).toBeInTheDocument();

    const scroller = table.closest('[data-slot="table-container"]') as HTMLElement;
    scroller.scrollTop = 750 * 52;
    fireEvent.scroll(scroller);
    await waitFor(() => expect(within(table).getByText("evr_0750")).toBeInTheDocument());
  });

  it("virtualizes 1,500 fixtures on fixtures tab and supports scroll", async () => {
    vi.spyOn(api.agentEval, "getEvalSuite").mockResolvedValue(SUITE);
    const listRuns = vi.spyOn(api.agentEval, "listEvalRuns").mockResolvedValue({ items: [] });
    vi.spyOn(api.agentEval, "listEvalRecordedFixtures").mockResolvedValue({
      items: Array.from({ length: 1500 }, (_, i) => makeFixture(i)),
    });

    renderWithQueryClient(<EvalSuiteDetailPage tenant="acme" suiteId="evs_1" tab="fixtures" />);

    const table = await screen.findByRole("table");
    expect(listRuns).not.toHaveBeenCalled();
    expect(table).toHaveAttribute("aria-rowcount", "1501");
    expect(within(table).getAllByRole("row").length).toBeLessThan(40);
    expect(within(table).getByText("Fixture 0000")).toBeInTheDocument();
    expect(within(table).queryByText("Fixture 1499")).not.toBeInTheDocument();

    const scroller = table.closest('[data-slot="table-container"]') as HTMLElement;
    scroller.scrollTop = 800 * 60;
    fireEvent.scroll(scroller);
    await waitFor(() => expect(within(table).getByText("Fixture 0800")).toBeInTheDocument());
  });

  it("does not snap scrollTop upward at sticky-header bottom and tracks taller wrapped arm rows via ResizeObserver", async () => {
    const total = 120;
    const origRO = globalThis.ResizeObserver;
    const observers: { cb: ResizeObserverCallback; targets: Set<Element> }[] = [];
    class ControllableRO {
      private readonly entry: { cb: ResizeObserverCallback; targets: Set<Element> };
      constructor(cb: ResizeObserverCallback) {
        this.entry = { cb, targets: new Set() };
        observers.push(this.entry);
      }
      observe(el: Element) {
        this.entry.targets.add(el);
      }
      unobserve(el: Element) {
        this.entry.targets.delete(el);
      }
      disconnect() {
        this.entry.targets.clear();
      }
    }
    vi.stubGlobal("ResizeObserver", ControllableRO);
    try {
      vi.spyOn(api.agentEval, "getEvalSuite").mockResolvedValue(SUITE);
      vi.spyOn(api.agentEval, "listEvalRuns").mockResolvedValue({
        items: Array.from({ length: total }, (_, i) => makeRun(i)),
      });
      vi.spyOn(api.agentEval, "listEvalRecordedFixtures").mockResolvedValue({ items: [] });

      renderWithQueryClient(<EvalSuiteDetailPage tenant="acme" suiteId="evs_1" tab="runs" />);

      const table = await screen.findByRole("table");
      const scroller = table.closest('[data-slot="table-container"]') as HTMLElement;
      const thead = table.querySelector("thead") as HTMLElement;
      const headerHeight = 42;
      const viewportHeight = 360;
      const getBcrSpy = vi.spyOn(Element.prototype, "getBoundingClientRect");

      const initialRows = Array.from(table.querySelectorAll<HTMLElement>("[data-virtual-index]"));
      const initialCount = initialRows.length;
      const entries = [
        {
          target: scroller,
          contentBoxSize: [{ blockSize: viewportHeight, inlineSize: 800 }],
          borderBoxSize: [{ blockSize: viewportHeight, inlineSize: 800 }],
          contentRect: { height: viewportHeight },
        } as unknown as ResizeObserverEntry,
        {
          target: thead,
          borderBoxSize: [{ blockSize: headerHeight, inlineSize: 800 }],
          contentRect: { height: headerHeight },
        } as unknown as ResizeObserverEntry,
        ...initialRows.map(
          (row) =>
            ({
              target: row,
              borderBoxSize: [{ blockSize: 112, inlineSize: 800 }],
              contentRect: { height: 112 },
            }) as unknown as ResizeObserverEntry,
        ),
      ];

      act(() => {
        for (const obs of observers) {
          const matched = entries.filter((e) => obs.targets.has(e.target));
          if (matched.length > 0) obs.cb(matched, {} as ResizeObserver);
        }
      });

      await waitFor(() =>
        expect(table.querySelectorAll("[data-virtual-index]").length).toBeLessThan(initialCount),
      );

      const totalBodyHeight = initialCount * 112 + (total - initialCount) * 52;
      const physicalBottom = headerHeight + totalBodyHeight - viewportHeight;
      scroller.scrollTop = physicalBottom;
      fireEvent.scroll(scroller);

      await waitFor(() => expect(within(table).getByText("evr_0119")).toBeInTheDocument());
      expect(scroller.scrollTop).toBe(physicalBottom);
      expect(table.querySelector('tbody > tr[data-slot="table-spacer"]:last-child')).toBeNull();
      expect(getBcrSpy).not.toHaveBeenCalled();
    } finally {
      vi.stubGlobal("ResizeObserver", origRO);
    }
  });
});
