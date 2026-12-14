import { screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { EvalTrial } from "~/features/agent-eval/api";
import { TrialDetailSheet } from "~/features/agent-eval/components/TrialDetailSheet";
import { renderWithQueryClient } from "~/test/render";

afterEach(() => vi.restoreAllMocks());

const TRIAL: EvalTrial = {
  id: "evt_01j9example0000000000000001",
  tenant_id: "tnt_acme",
  suite_id: "evs_1",
  run_id: "evr_1",
  run_kind: "ab",
  arm_key: "candidate",
  route_group_id: "rg_1",
  target_id: "tgt_1",
  requested_model: "claude-sonnet-4-6",
  agent_version: "claude-code=2.1.300",
  max_concurrency: 1,
  status: "passed",
  grader_results: {
    passed: true,
    verify: {
      recipe_id: "verify-unit-tests",
      recipe_digest: "sha256:abc",
      exit_code: 0,
      duration_ms: 1200,
      passed_count: 14,
      failed_count: 0,
      skipped_count: 1,
      egress_profile: "default",
      log_path: "/tmp/verify.log",
    },
    mutation: {
      mutants_total: 20,
      mutants_killed: 18,
      skipped: false,
    },
    contract: {
      checks_total: 10,
      checks_passed: 9,
      checks_failed: 1,
    },
  },
  ledger_summary: {
    request_count: 3,
    attempt_count: 3,
    failover_count: 0,
    error_count: 0,
    input_tokens: 1000,
    output_tokens: 500,
    cache_read_tokens: 0,
    cache_write_tokens: 0,
    reasoning_tokens: 0,
    total_latency_ms: 2500,
    total_cost_amount: "0.02",
  },
  created_at: "2026-12-10T00:00:00Z",
  updated_at: "2026-12-10T00:01:00Z",
};

describe("TrialDetailSheet", () => {
  it("renders verify, mutation, and contract grader summaries", async () => {
    vi.spyOn(api.agentEval, "getEvalTrial").mockResolvedValue(TRIAL);
    renderWithQueryClient(
      <TrialDetailSheet tenant="acme" initialTrial={TRIAL} onClose={vi.fn()} />,
    );

    expect(await screen.findByText("verify-unit-tests")).toBeVisible();
    expect(screen.getByText(/18.*20/)).toBeVisible();
    expect(screen.getByText(/9.*1.*10/)).toBeVisible();
  });
});
