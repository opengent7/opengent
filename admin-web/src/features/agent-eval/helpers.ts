import type { components } from "@opengent/sdk";

export type EvalArmSpec = components["schemas"]["EvalArmSpec"];
export type EvalArmComparison = components["schemas"]["EvalArmComparison"];
export type EvalTrial = components["schemas"]["EvalTrial"];

export function isTrialActive(trial: Pick<EvalTrial, "status" | "drive_state">): boolean {
  if (trial.status === "queued" || trial.status === "running") return true;
  return (
    trial.drive_state === "queued" ||
    trial.drive_state === "waiting_sandbox" ||
    trial.drive_state === "running"
  );
}

export function trialTotalTokens(trial: Pick<EvalTrial, "ledger_summary">): number {
  const l = trial.ledger_summary;
  return (
    l.input_tokens +
    l.output_tokens +
    l.cache_read_tokens +
    l.cache_write_tokens +
    l.reasoning_tokens
  );
}

/**
 * Parses a command string into argv tokens for declarative OpRunVerify recipes.
 * Supports one token per line or whitespace-separated tokens with single/double quotes.
 */
export function parseCommandArgs(raw: string): string[] {
  const trimmed = raw.trim();
  if (!trimmed) return [];
  if (trimmed.includes("\n")) {
    return trimmed
      .split(/\r?\n/)
      .map((line) => line.trim())
      .filter(Boolean);
  }
  const tokens: string[] = [];
  let cur = "";
  let quote: "'" | '"' | null = null;
  for (let i = 0; i < trimmed.length; i++) {
    const ch = trimmed[i]!;
    if (quote) {
      if (ch === "\\" && quote === '"' && i + 1 < trimmed.length) {
        cur += trimmed[i + 1]!;
        i++;
        continue;
      }
      if (ch === quote) {
        quote = null;
        continue;
      }
      cur += ch;
      continue;
    }
    if (ch === "'" || ch === '"') {
      quote = ch;
      continue;
    }
    if (/\s/.test(ch)) {
      if (cur.length > 0) {
        tokens.push(cur);
        cur = "";
      }
      continue;
    }
    cur += ch;
  }
  if (cur.length > 0) tokens.push(cur);
  return tokens;
}

/**
 * Computes a live Trial-level A/B arm breakdown while a run is still in progress.
 * Once the run is finished, callers should prefer the authoritative run.summary.arms from the server.
 */
export function computeLiveArmComparisons(
  arms: readonly EvalArmSpec[],
  trials: readonly EvalTrial[],
): EvalArmComparison[] {
  const map = new Map<
    string,
    {
      arm_key: string;
      route_group_id: string;
      agent_version?: string;
      total: number;
      passed: number;
      failed: number;
      blocked: number;
      infra: number;
      tokens: number;
      failovers: number;
      latencyMs: number;
      requests: number;
      cost: number;
    }
  >();

  for (const arm of arms) {
    map.set(arm.arm_key, {
      arm_key: arm.arm_key,
      route_group_id: arm.route_group_id,
      agent_version: arm.agent_version,
      total: 0,
      passed: 0,
      failed: 0,
      blocked: 0,
      infra: 0,
      tokens: 0,
      failovers: 0,
      latencyMs: 0,
      requests: 0,
      cost: 0,
    });
  }

  for (const tr of trials) {
    let entry = map.get(tr.arm_key);
    if (!entry) {
      entry = {
        arm_key: tr.arm_key,
        route_group_id: tr.route_group_id,
        agent_version: tr.agent_version,
        total: 0,
        passed: 0,
        failed: 0,
        blocked: 0,
        infra: 0,
        tokens: 0,
        failovers: 0,
        latencyMs: 0,
        requests: 0,
        cost: 0,
      };
      map.set(tr.arm_key, entry);
    }
    entry.total += 1;
    if (tr.status === "passed") entry.passed += 1;
    else if (tr.status === "failed") entry.failed += 1;
    else if (tr.status === "blocked") entry.blocked += 1;
    else if (tr.status === "infra_error") entry.infra += 1;
    entry.tokens += trialTotalTokens(tr);
    entry.failovers += tr.ledger_summary.failover_count;
    entry.latencyMs += tr.ledger_summary.total_latency_ms;
    entry.requests += tr.ledger_summary.request_count;
    const cost = Number.parseFloat(tr.ledger_summary.total_cost_amount);
    if (Number.isFinite(cost)) entry.cost += cost;
  }

  return Array.from(map.values()).map((e) => ({
    arm_key: e.arm_key,
    route_group_id: e.route_group_id,
    agent_version: e.agent_version,
    trials_total: e.total,
    trials_passed: e.passed,
    trials_failed: e.failed,
    trials_blocked: e.blocked,
    trials_infra_error: e.infra,
    pass_rate: e.total > 0 ? e.passed / e.total : 0,
    total_tokens: e.tokens,
    total_failovers: e.failovers,
    avg_latency_ms: e.requests > 0 ? Math.round(e.latencyMs / e.requests) : 0,
    total_cost_amount: e.cost > 0 ? e.cost.toFixed(6).replace(/\.?0+$/, "") : "0",
  }));
}
