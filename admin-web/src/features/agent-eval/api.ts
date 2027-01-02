import type { components } from "@opengent/sdk";
import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { backoffPollInterval } from "~/api/polling";
import { evalRunPollIntervalMs, isTrialActive } from "~/features/agent-eval/helpers";
import { tenantKeys } from "~/features/tenants/api";

export {
  computeLiveArmComparisons,
  evalRunPollIntervalMs,
  isTrialActive,
  parseCommandArgs,
  trialTotalTokens,
} from "~/features/agent-eval/helpers";

export type EvalSuite = components["schemas"]["EvalSuite"];
export type EvalSuiteSeedKind = EvalSuite["seed_kind"];
export type EvalRun = components["schemas"]["EvalRun"];
export type EvalRunVerdictMode = EvalRun["verdict_mode"];
export type EvalRunDetail = components["schemas"]["EvalRunDetail"];
export type EvalTrial = components["schemas"]["EvalTrial"];
export type EvalArmSpec = components["schemas"]["EvalArmSpec"];
export type EvalArmComparison = components["schemas"]["EvalArmComparison"];
export type EvalAgentDriver = components["schemas"]["EvalAgentDriver"];
export type EvalVerifyRecipe = components["schemas"]["EvalVerifyRecipe"];
export type EvalTrialPayload = components["schemas"]["EvalTrialPayload"];
export type EvalRecordedFixture = components["schemas"]["EvalRecordedFixture"];
export type CreateEvalSuiteRequest = components["schemas"]["CreateEvalSuiteRequest"];
export type StartEvalRunRequest = components["schemas"]["StartEvalRunRequest"];
export type ClaimEvalTrialRequest = components["schemas"]["ClaimEvalTrialRequest"];
export type DriveEvalTrialRequest = components["schemas"]["DriveEvalTrialRequest"];
export type CompleteEvalTrialRequest = components["schemas"]["CompleteEvalTrialRequest"];
export type CreateEvalRecordedFixtureRequest =
  components["schemas"]["CreateEvalRecordedFixtureRequest"];

export const EVAL_AGENT_DRIVERS = [
  "coding_agent_loop",
  "gateway_prompt",
  "claude-code",
  "codex",
  "opencode",
  "pi",
] as const satisfies readonly EvalAgentDriver[];

export const EVAL_SEED_KINDS = [
  "git_ref",
  "fork_snapshot_ro",
] as const satisfies readonly EvalSuiteSeedKind[];

export const EVAL_VERDICT_MODES = [
  "advisory",
  "enforced",
] as const satisfies readonly EvalRunVerdictMode[];

const tenantHeaders = (tenant: string) => ({ "X-OpenGent-Tenant": tenant });

export const evalKeys = {
  all: (tenant: string) => [...tenantKeys.all(tenant), "agent-eval"] as const,
  suitesAll: (tenant: string) => [...evalKeys.all(tenant), "suites"] as const,
  suites: (tenant: string, projectId?: string) =>
    [...evalKeys.suitesAll(tenant), projectId ?? ""] as const,
  suite: (tenant: string, suiteId: string) => [...evalKeys.suitesAll(tenant), suiteId] as const,
  runs: (tenant: string, suiteId: string) => [...evalKeys.suite(tenant, suiteId), "runs"] as const,
  fixtures: (tenant: string, suiteId: string) =>
    [...evalKeys.suite(tenant, suiteId), "fixtures"] as const,
  run: (tenant: string, runId: string) => [...evalKeys.all(tenant), "runs", runId] as const,
  trial: (tenant: string, trialId: string) => [...evalKeys.all(tenant), "trials", trialId] as const,
  trialPayloads: (tenant: string, trialId: string) =>
    [...evalKeys.trial(tenant, trialId), "payloads"] as const,
};

export const evalSuitesQuery = (tenant: string, projectId?: string) =>
  queryOptions({
    queryKey: evalKeys.suites(tenant, projectId),
    queryFn: ({ signal }) =>
      api.agentEval.listEvalSuites({
        query: projectId ? { project_id: projectId } : undefined,
        headers: tenantHeaders(tenant),
        signal,
      }),
  });

export const evalSuiteQuery = (tenant: string, suiteId: string) =>
  queryOptions({
    queryKey: evalKeys.suite(tenant, suiteId),
    queryFn: ({ signal }) =>
      api.agentEval.getEvalSuite({
        path: { suite: suiteId },
        headers: tenantHeaders(tenant),
        signal,
      }),
  });

export const evalRunsQuery = (tenant: string, suiteId: string) =>
  queryOptions({
    queryKey: evalKeys.runs(tenant, suiteId),
    queryFn: ({ signal }) =>
      api.agentEval.listEvalRuns({
        path: { suite: suiteId },
        headers: tenantHeaders(tenant),
        signal,
      }),
  });

export const evalRecordedFixturesQuery = (tenant: string, suiteId: string) =>
  queryOptions({
    queryKey: evalKeys.fixtures(tenant, suiteId),
    queryFn: ({ signal }) =>
      api.agentEval.listEvalRecordedFixtures({
        path: { suite: suiteId },
        headers: tenantHeaders(tenant),
        signal,
      }),
  });

export const evalRunDetailQuery = (tenant: string, runId: string) =>
  queryOptions({
    queryKey: evalKeys.run(tenant, runId),
    queryFn: ({ signal }) =>
      api.agentEval.getEvalRun({
        path: { run: runId },
        headers: tenantHeaders(tenant),
        signal,
      }),
    refetchInterval: (q) =>
      backoffPollInterval(
        q.state.data?.trials.some(isTrialActive)
          ? evalRunPollIntervalMs(q.state.data.trials.length)
          : false,
        q,
      ),
    refetchIntervalInBackground: false,
  });

export const evalTrialQuery = (tenant: string, trialId: string) =>
  queryOptions({
    queryKey: evalKeys.trial(tenant, trialId),
    queryFn: ({ signal }) =>
      api.agentEval.getEvalTrial({
        path: { trial: trialId },
        headers: tenantHeaders(tenant),
        signal,
      }),
    refetchInterval: (q) =>
      backoffPollInterval(q.state.data && isTrialActive(q.state.data) ? 3000 : false, q),
    refetchIntervalInBackground: false,
  });

export const evalTrialPayloadsQuery = (tenant: string, trialId: string) =>
  queryOptions({
    queryKey: evalKeys.trialPayloads(tenant, trialId),
    queryFn: ({ signal }) =>
      api.agentEval.listEvalTrialPayloads({
        path: { trial: trialId },
        headers: tenantHeaders(tenant),
        signal,
      }),
  });
