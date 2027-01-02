import "~/i18n";

import { screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import {
  type EvalArmComparison,
  type EvalRunDetail,
  evalRunDetailQuery,
  type EvalTrial,
} from "~/features/agent-eval/api";
import { EvalRunDetailPage } from "~/features/agent-eval/components/EvalRunDetailPage";
import { renderWithQueryClient } from "~/test/render";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children?: ReactNode }) => <a href="/">{children}</a>,
}));

function makeArm(index: number, routeGroupId: string): EvalArmComparison {
  return {
    arm_key: `arm_${index}`,
    route_group_id: routeGroupId,
    agent_version: "claude-code=2.1.300",
    trials_total: 2,
    trials_passed: 2,
    trials_failed: 0,
    trials_blocked: 0,
    trials_infra_error: 0,
    pass_rate: 1,
    total_tokens: 1000,
    total_failovers: 0,
    avg_latency_ms: 500,
    total_cost_amount: "0.01",
  };
}

function makeTrial(index: number): EvalTrial {
  return {
    id: `evt_${index}`,
    tenant_id: "tnt_1",
    run_id: "evr_1",
    suite_id: "evs_1",
    run_kind: "agent_eval",
    arm_key: "arm_0",
    target_id: "tgt_1",
    route_group_id: "mrg_a",
    agent_version: "claude-code=2.1.300",
    max_concurrency: 1,
    status: "passed",
    grader_results: { passed: true },
    ledger_summary: {
      request_count: 1,
      attempt_count: 1,
      failover_count: 0,
      error_count: 0,
      input_tokens: 100,
      output_tokens: 50,
      cache_read_tokens: 0,
      cache_write_tokens: 0,
      reasoning_tokens: 0,
      total_latency_ms: 200,
      total_cost_amount: "0.005",
    },
    created_at: "2026-12-13T00:00:00Z",
    updated_at: "2026-12-13T00:00:00Z",
  };
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("EvalRunDetailPage targeted route group lookup and virtualization", () => {
  it("fetches only unique arm route groups via get and windows large arm and trial tables", async () => {
    const arms = Array.from({ length: 60 }, (_, i) => ({
      arm_key: `arm_${i}`,
      route_group_id: i % 2 === 0 ? "mrg_a" : "mrg_b",
      agent_version: "claude-code=2.1.300",
    }));
    const detail: EvalRunDetail = {
      run: {
        id: "evr_1",
        tenant_id: "tnt_1",
        suite_id: "evs_1",
        run_kind: "agent_eval",
        status: "completed",
        verdict_mode: "advisory",
        arms,
        summary: {
          verdict_mode: "advisory",
          shadow_traffic_denied: true,
          fleet_scaling_status: "disabled",
          arms: arms.map((a, i) => makeArm(i, a.route_group_id)),
        },
        created_by: "usr_1",
        created_at: "2026-12-13T00:00:00Z",
        updated_at: "2026-12-13T00:00:00Z",
      },
      trials: Array.from({ length: 120 }, (_, i) => makeTrial(i)),
    };

    vi.spyOn(api.agentEval, "getEvalRun").mockResolvedValue(detail);
    vi.spyOn(api.agentEval, "getEvalSuite").mockResolvedValue({
      id: "evs_1",
      project_id: "prj_1",
      name: "Suite 1",
    } as never);
    const listGroupsSpy = vi
      .spyOn(api.modelRouteGroups, "list")
      .mockResolvedValue({ items: [] } as never);
    const getGroupSpy = vi.spyOn(api.modelRouteGroups, "get").mockImplementation(
      async ({ path }) =>
        ({
          id: path.route_group,
          name: path.route_group === "mrg_a" ? "Primary Claude" : "Fallback Codex",
        }) as never,
    );

    renderWithQueryClient(<EvalRunDetailPage tenant="acme" runId="evr_1" />);

    expect((await screen.findAllByText("Primary Claude")).length).toBeGreaterThan(0);
    expect((await screen.findAllByText("Fallback Codex")).length).toBeGreaterThan(0);
    await waitFor(() => expect(getGroupSpy).toHaveBeenCalledTimes(2));
    expect(listGroupsSpy).not.toHaveBeenCalled();
    expect(evalRunDetailQuery("acme", "evr_1").refetchIntervalInBackground).toBe(false);

    const tables = screen.getAllByRole("table");
    expect(tables).toHaveLength(2);
    expect(tables[0]!.querySelectorAll("tbody tr[data-virtual-index]").length).toBeLessThan(40);
    expect(tables[1]!.querySelectorAll("tbody tr[data-virtual-index]").length).toBeLessThan(40);
  });
});
