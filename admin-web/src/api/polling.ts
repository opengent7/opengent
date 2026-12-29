import { retryAfterMs } from "~/api/queryClient";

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
  readonly fetchFailureReason?: unknown;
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
  lastBaseMs?: number;
  lastMaxMultiplier?: number;
  lastMaxIntervalMs?: number;
  lastJitter?: number;
  lastFailures?: number;
  lastRetryAfterMs?: number;
  lastErrorCount?: number;
};

const pollStateByQuery = new WeakMap<object, TrackedPollState>();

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
  const maxMultiplier = opts?.maxMultiplier ?? 8;
  const jitter = opts?.jitter ?? 0.15;

  let tracked = pollStateByQuery.get(query);
  if (!tracked) {
    tracked = { dataUpdateCount: dataCount, baseErrorCount: errorCount };
    pollStateByQuery.set(query, tracked);
  }

  const hasUnrecoveredError =
    state.status === "error" ||
    failureCount > 0 ||
    (state.status === "pending" &&
      (errorCount > tracked.baseErrorCount || tracked.lastIntervalMs !== undefined));

  if (!hasUnrecoveredError) {
    tracked.dataUpdateCount = dataCount;
    tracked.baseErrorCount = errorCount;
    tracked.lastErrorKey = undefined;
    tracked.lastIntervalMs = undefined;
    tracked.lastBaseMs = undefined;
    tracked.lastMaxMultiplier = undefined;
    tracked.lastMaxIntervalMs = undefined;
    tracked.lastJitter = undefined;
    tracked.lastFailures = undefined;
    tracked.lastRetryAfterMs = undefined;
    tracked.lastErrorCount = undefined;
    return baseMs;
  }

  if (dataCount > tracked.dataUpdateCount) {
    tracked.dataUpdateCount = dataCount;
    tracked.baseErrorCount = Math.max(tracked.baseErrorCount, errorCount - 1);
  }

  const consecutiveErrors = Math.max(0, errorCount - tracked.baseErrorCount);
  const currentHintMs = retryAfterMs(state.error ?? state.fetchFailureReason);
  const isRefetchingAfterError =
    state.fetchStatus === "fetching" && tracked.lastIntervalMs !== undefined;

  if (
    isRefetchingAfterError &&
    tracked.lastBaseMs === baseMs &&
    tracked.lastMaxMultiplier === maxMultiplier &&
    tracked.lastMaxIntervalMs === opts?.maxIntervalMs &&
    tracked.lastJitter === jitter &&
    (failureCount === 0 ||
      (errorCount === tracked.lastErrorCount &&
        failureCount <= (tracked.lastFailures ?? 0) &&
        currentHintMs <= (tracked.lastRetryAfterMs ?? 0)))
  ) {
    return tracked.lastIntervalMs!;
  }

  const preservedFailures = isRefetchingAfterError ? (tracked.lastFailures ?? 0) : 0;
  const preservedHintMs = isRefetchingAfterError ? (tracked.lastRetryAfterMs ?? 0) : 0;
  const failures = Math.max(1, consecutiveErrors, failureCount, preservedFailures);
  const hintMs = Math.max(currentHintMs, preservedHintMs);
  const errorKey = `${baseMs}:${failures}:${errorCount}:${state.errorUpdatedAt ?? 0}:${hintMs}:${maxMultiplier}:${opts?.maxIntervalMs ?? ""}:${jitter}`;

  if (!opts?.random && tracked.lastErrorKey === errorKey && tracked.lastIntervalMs !== undefined) {
    return tracked.lastIntervalMs;
  }

  const multiplier = Math.min(2 ** failures, maxMultiplier);
  let delay = baseMs * multiplier;
  if (hintMs > delay) delay = hintMs;
  if (opts?.maxIntervalMs !== undefined) {
    delay = Math.min(delay, opts.maxIntervalMs);
  }

  const rng = opts?.random ?? Math.random;
  const factor = jitter > 0 ? 1 + (rng() * 2 - 1) * jitter : 1;
  const minDelayMs =
    hintMs > 0
      ? Math.max(
          baseMs,
          opts?.maxIntervalMs !== undefined ? Math.min(hintMs, opts.maxIntervalMs) : hintMs,
        )
      : baseMs;
  const intervalMs = Math.max(minDelayMs, Math.round(delay * factor));

  tracked.lastErrorKey = errorKey;
  tracked.lastIntervalMs = intervalMs;
  tracked.lastBaseMs = baseMs;
  tracked.lastMaxMultiplier = maxMultiplier;
  tracked.lastMaxIntervalMs = opts?.maxIntervalMs;
  tracked.lastJitter = jitter;
  tracked.lastFailures = failures;
  tracked.lastRetryAfterMs = hintMs;
  tracked.lastErrorCount = errorCount;
  return intervalMs;
}
