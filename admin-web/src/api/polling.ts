import { OpenGentApiError } from "@opengent/sdk";

export type BackoffPollOptions = {
  maxMultiplier?: number;
  maxIntervalMs?: number;
  jitter?: number;
  random?: () => number;
};

export type PollableQueryState = {
  readonly status: "pending" | "error" | "success";
  readonly fetchStatus?: "fetching" | "paused" | "idle";
  readonly fetchFailureCount?: number;
  readonly errorUpdateCount?: number;
  readonly errorUpdatedAt?: number;
  readonly dataUpdateCount?: number;
  readonly error?: unknown;
};

export type PollableQuery = {
  readonly state: PollableQueryState;
};

type TrackedPollState = {
  dataUpdateCount: number;
  baseErrorCount: number;
  lastErrorKey?: string;
  lastIntervalMs?: number;
};

const pollStateByQuery = new WeakMap<object, TrackedPollState>();

function retryAfterMs(error: unknown): number {
  if (!(error instanceof OpenGentApiError)) return 0;
  const details = error.details;
  if (!details || typeof details !== "object") return 0;
  const raw = (details as Record<string, unknown>).retry_after_seconds;
  if (typeof raw !== "number" || !Number.isFinite(raw) || raw <= 0) return 0;
  return Math.min(raw, 120) * 1000;
}

export function backoffPollInterval(
  baseMs: number | false,
  query: PollableQuery,
  opts?: BackoffPollOptions,
): number | false {
  if (baseMs === false || baseMs <= 0) return false;
  const { state } = query;
  if (state.fetchStatus === "paused") return false;
  if (typeof navigator !== "undefined" && navigator.onLine === false) return false;

  const dataCount = state.dataUpdateCount ?? 0;
  const errorCount = state.errorUpdateCount ?? 0;
  const failureCount = state.fetchFailureCount ?? 0;

  let tracked = pollStateByQuery.get(query);
  if (!tracked) {
    tracked = { dataUpdateCount: dataCount, baseErrorCount: errorCount };
    pollStateByQuery.set(query, tracked);
  }

  const isHealthy = state.status !== "error" && failureCount === 0;
  if (isHealthy) {
    tracked.dataUpdateCount = dataCount;
    tracked.baseErrorCount = errorCount;
    tracked.lastErrorKey = undefined;
    tracked.lastIntervalMs = undefined;
    return baseMs;
  }

  if (dataCount > tracked.dataUpdateCount) {
    tracked.dataUpdateCount = dataCount;
    tracked.baseErrorCount = Math.max(tracked.baseErrorCount, errorCount - 1);
  }

  const consecutiveErrors = Math.max(0, errorCount - tracked.baseErrorCount);
  const failures = Math.max(1, consecutiveErrors, failureCount);
  const maxMultiplier = opts?.maxMultiplier ?? 8;
  const jitter = opts?.jitter ?? 0.15;
  const errorKey = `${baseMs}:${failures}:${errorCount}:${state.errorUpdatedAt ?? 0}:${maxMultiplier}:${opts?.maxIntervalMs ?? ""}:${jitter}`;

  if (!opts?.random && tracked.lastErrorKey === errorKey && tracked.lastIntervalMs !== undefined) {
    return tracked.lastIntervalMs;
  }

  const multiplier = Math.min(2 ** failures, maxMultiplier);
  let delay = baseMs * multiplier;
  const hintMs = retryAfterMs(state.error);
  if (hintMs > delay) delay = hintMs;
  if (opts?.maxIntervalMs !== undefined) {
    delay = Math.min(delay, opts.maxIntervalMs);
  }

  const rng = opts?.random ?? Math.random;
  const factor = jitter > 0 ? 1 + (rng() * 2 - 1) * jitter : 1;
  const intervalMs = Math.max(baseMs, Math.round(delay * factor));

  tracked.lastErrorKey = errorKey;
  tracked.lastIntervalMs = intervalMs;
  return intervalMs;
}
