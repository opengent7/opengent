import type { Page } from "@playwright/test";
import type { components } from "@opengent/sdk";

import { computeLiveArmComparisons } from "../src/features/agent-eval/helpers";
import { mountRoutes, withItem } from "./mockRoute";

type Suite = components["schemas"]["EvalSuite"];
type Run = components["schemas"]["EvalRun"];
type Trial = components["schemas"]["EvalTrial"];
type Payload = components["schemas"]["EvalTrialPayload"];
type Fixture = components["schemas"]["EvalRecordedFixture"];

export type AgentEvalMockState = {
  suites: Suite[];
  runs: Run[];
  trials: Trial[];
  payloadsByTrial: Record<string, Payload[]>;
  fixtures: Fixture[];
  writes: { key: string; body: unknown; tenant?: string }[];
};

const NOW = "2026-12-13T10:00:00Z";

export async function mockAgentEval(
  page: Page,
  init: Partial<
    Pick<AgentEvalMockState, "suites" | "runs" | "trials" | "payloadsByTrial" | "fixtures">
  > = {},
): Promise<AgentEvalMockState> {
  const state: AgentEvalMockState = {
    suites: init.suites ?? [],
    runs: init.runs ?? [],
    trials: init.trials ?? [],
    payloadsByTrial: init.payloadsByTrial ?? {},
    fixtures: init.fixtures ?? [],
    writes: [],
  };
  let seq = 0;

  await mountRoutes(
    page,
    [
      {
        "GET /model-route-groups": (c) =>
          c.list([
            {
              id: "mrg_claude",
              tenant_id: "tnt_acme",
              name: "Claude Sonnet",
              model_slug: "claude-sonnet",
              status: "published",
              strategy: "priority",
              version: 1,
              members: [],
              created_at: NOW,
              updated_at: NOW,
            },
            {
              id: "mrg_codex",
              tenant_id: "tnt_acme",
              name: "GPT-5 Codex",
              model_slug: "gpt-5-codex",
              status: "published",
              strategy: "priority",
              version: 1,
              members: [],
              created_at: NOW,
              updated_at: NOW,
            },
          ]),
        "GET /eval/suites": (c) => {
          const projectId = c.q("project_id");
          const items = projectId
            ? state.suites.filter((s) => s.project_id === projectId)
            : state.suites;
          return c.list(items);
        },
        "POST /eval/suites": (c) => {
          const b = c.body<components["schemas"]["CreateEvalSuiteRequest"]>();
          const n = ++seq;
          const suite: Suite = {
            id: `evs_${n}`,
            tenant_id: "tnt_acme",
            project_id: b.project_id,
            name: b.name,
            description: b.description ?? "",
            seed_kind: b.seed_kind ?? "git_ref",
            seed_ref: b.seed_ref ?? "",
            seed_digest: b.seed_digest ?? "",
            verify_recipe: b.verify_recipe ?? {},
            capture_enabled: false,
            capture_epoch: 0,
            created_by: "usr_admin",
            created_at: NOW,
            updated_at: NOW,
          };
          state.suites.unshift(suite);
          return c.created(suite);
        },
        "GET /eval/suites/{suite}": (c) => withItem(c, state.suites, c.params[0]!, (s) => c.ok(s)),
        "PUT /eval/suites/{suite}/capture": (c) =>
          withItem(c, state.suites, c.params[0]!, (s) => {
            const b = c.body<{ capture_enabled: boolean }>();
            let purged = 0;
            if (s.capture_enabled && !b.capture_enabled) {
              s.capture_epoch += 1;
              for (const tr of state.trials.filter((t) => t.suite_id === s.id)) {
                purged += state.payloadsByTrial[tr.id]?.length ?? 0;
                state.payloadsByTrial[tr.id] = [];
              }
            }
            s.capture_enabled = b.capture_enabled;
            s.updated_at = NOW;
            return c.ok({ suite: s, purged_payload_rows: purged });
          }),
        "GET /eval/suites/{suite}/runs": (c) =>
          c.list(state.runs.filter((r) => r.suite_id === c.params[0]!)),
        "POST /eval/suites/{suite}/runs": (c) =>
          withItem(c, state.suites, c.params[0]!, (s) => {
            const b = c.body<components["schemas"]["StartEvalRunRequest"]>();
            const n = ++seq;
            const run: Run = {
              id: `evr_${n}`,
              tenant_id: "tnt_acme",
              suite_id: s.id,
              run_kind: "agent_eval",
              verdict_mode: b.verdict_mode ?? "advisory",
              status: "running",
              arms: b.arms,
              summary: {
                verdict_mode: b.verdict_mode ?? "advisory",
                shadow_traffic_denied: true,
                fleet_scaling_status: "not_run_pending_prd_18_2",
                arms: [],
              },
              created_by: "usr_admin",
              started_at: NOW,
              finished_at: null,
              created_at: NOW,
              updated_at: NOW,
            };
            state.runs.unshift(run);
            return c.created(run);
          }),
        "GET /eval/runs/{run}": (c) =>
          withItem(c, state.runs, c.params[0]!, (run) =>
            c.ok({ run, trials: state.trials.filter((t) => t.run_id === run.id) }),
          ),
        "POST /eval/runs/{run}:finish": (c) =>
          withItem(c, state.runs, c.params[0]!, (run) => {
            c.record({});
            const runTrials = state.trials.filter((t) => t.run_id === run.id);
            for (const tr of runTrials) {
              if (tr.status === "queued" || tr.status === "running") {
                tr.status = "infra_error";
                tr.block_reason = "run_finished_before_trial_completed";
                tr.instance_state = "deleting";
                if (tr.drive_state) tr.drive_state = "failed";
              }
            }
            run.status = "completed";
            run.finished_at = NOW;
            run.summary = {
              verdict_mode: run.verdict_mode,
              shadow_traffic_denied: true,
              fleet_scaling_status: "not_run_pending_prd_18_2",
              arms: computeLiveArmComparisons(run.arms, runTrials),
            };
            return c.ok(run);
          }),
        "POST /eval/runs/{run}/trials": (c) =>
          withItem(c, state.runs, c.params[0]!, (run) => {
            const b = c.body<components["schemas"]["ClaimEvalTrialRequest"]>();
            const n = ++seq;
            const autoDrive = Boolean(b.auto_drive);
            const trial: Trial = {
              id: `evt_${n}`,
              tenant_id: "tnt_acme",
              run_id: run.id,
              suite_id: run.suite_id,
              run_kind: "agent_eval",
              arm_key: b.arm.arm_key,
              target_id: b.target_id,
              route_group_id: b.arm.route_group_id,
              requested_model: b.arm.requested_model,
              agent_version: b.arm.agent_version ?? "",
              instance_id: `ins_eval_${n}`,
              instance_state: autoDrive ? "deleting" : "running",
              seed_status: autoDrive ? "ready" : "pending",
              seed_digest_observed: autoDrive ? "sha256:seedok" : undefined,
              drive_state: autoDrive ? "completed" : undefined,
              drive_attempts: autoDrive ? 1 : undefined,
              max_concurrency: b.arm.max_concurrency ?? 1,
              status: autoDrive ? "passed" : "running",
              grader_results: autoDrive
                ? {
                    passed: true,
                    verify: {
                      recipe_id: "verify-unit",
                      recipe_digest: "sha256:recipe1",
                      exit_code: 0,
                      duration_ms: 420,
                      passed_count: 3,
                      failed_count: 0,
                      skipped_count: 0,
                      egress_profile: "default",
                      log_path: "/workspace/.opengent/verify/verify-unit.log",
                    },
                  }
                : { passed: false },
              ledger_summary: autoDrive
                ? {
                    request_count: 3,
                    attempt_count: 3,
                    failover_count: 0,
                    error_count: 0,
                    input_tokens: 240,
                    output_tokens: 90,
                    cache_read_tokens: 0,
                    cache_write_tokens: 0,
                    reasoning_tokens: 0,
                    total_latency_ms: 810,
                    total_cost_amount: "0.0042",
                  }
                : {
                    request_count: 0,
                    attempt_count: 0,
                    failover_count: 0,
                    error_count: 0,
                    input_tokens: 0,
                    output_tokens: 0,
                    cache_read_tokens: 0,
                    cache_write_tokens: 0,
                    reasoning_tokens: 0,
                    total_latency_ms: 0,
                    total_cost_amount: "0",
                  },
              started_at: NOW,
              finished_at: autoDrive ? NOW : null,
              created_at: NOW,
              updated_at: NOW,
            };
            state.trials.push(trial);
            if (autoDrive) {
              state.payloadsByTrial[trial.id] = [
                {
                  id: `evp_${n}`,
                  trial_id: trial.id,
                  request_id: `req_eval_${n}`,
                  request_body:
                    '{"model":"claude-sonnet","messages":[{"role":"user","content":"Fix hello.txt"}]}',
                  response_body:
                    '{"choices":[{"message":{"role":"assistant","content":"Fixed."}}]}',
                  truncated: false,
                  occurred_at: NOW,
                  expires_at: "2026-12-20T10:00:00Z",
                },
              ];
            }
            return c.created(trial);
          }),
        "GET /eval/trials/{trial}": (c) =>
          withItem(c, state.trials, c.params[0]!, (tr) => c.ok(tr)),
        "POST /eval/trials/{trial}:drive": (c) =>
          withItem(c, state.trials, c.params[0]!, (tr) => {
            const b = c.body<components["schemas"]["DriveEvalTrialRequest"]>();
            if (b.async) {
              tr.drive_state = "queued";
            } else {
              tr.seed_status = "ready";
              tr.drive_state = "completed";
              tr.status = "passed";
              tr.instance_state = "deleting";
              tr.grader_results = { passed: true };
            }
            return c.ok(tr);
          }),
        "POST /eval/trials/{trial}:complete": (c) =>
          withItem(c, state.trials, c.params[0]!, (tr) => {
            const b = c.body<components["schemas"]["CompleteEvalTrialRequest"]>();
            tr.status = b.infra_error ? "infra_error" : "passed";
            tr.instance_state = "deleting";
            tr.drive_state = b.infra_error ? "failed" : "completed";
            tr.grader_results = {
              passed: !b.infra_error,
              failure_reason: b.infra_error,
              mutation: b.mutation,
              contract: b.contract,
            };
            tr.finished_at = NOW;
            return c.ok(tr);
          }),
        "GET /eval/trials/{trial}/payloads": (c) =>
          c.list(state.payloadsByTrial[c.params[0]!] ?? []),
        "GET /eval/suites/{suite}/fixtures": (c) =>
          c.list(state.fixtures.filter((f) => f.suite_id === c.params[0]!)),
        "POST /eval/suites/{suite}/fixtures": (c) =>
          withItem(c, state.suites, c.params[0]!, (s) => {
            const b = c.body<components["schemas"]["CreateEvalRecordedFixtureRequest"]>();
            const n = ++seq;
            const fix: Fixture = {
              id: `evf_${n}`,
              tenant_id: "tnt_acme",
              suite_id: s.id,
              source_trial_id: b.source_trial_id,
              source_kind: b.source_kind ?? "eval_trial",
              name: b.name,
              secret_scan_status: "clean",
              secret_scan_findings: [],
              fixture_digest: `sha256:fixture_${n}`,
              approved_at: null,
              created_by: "usr_admin",
              created_at: NOW,
              updated_at: NOW,
            };
            state.fixtures.unshift(fix);
            return c.created(fix);
          }),
        "POST /eval/fixtures/{fixture}:approve": (c) =>
          withItem(c, state.fixtures, c.params[0]!, (fix) => {
            c.record({});
            fix.approved_by = "usr_admin";
            fix.approved_at = NOW;
            return c.ok(fix);
          }),
      },
    ],
    { writes: state.writes, recordTenant: true, fallback: true },
  );

  return state;
}
