import { useSyncExternalStore } from "react";

const ONE_SECOND_MS = 1_000;
const ONE_MINUTE_MS = 60_000;
const HOUR_SECONDS = 3_600;

type TickerBucket = {
  readonly intervalMs: number;
  readonly listeners: Set<() => void>;
  now: number;
  timerId: ReturnType<typeof setInterval> | null;
  readonly subscribe: (listener: () => void) => () => void;
  readonly getSnapshot: () => number;
};

const buckets = new Map<number, TickerBucket>();
let totalListeners = 0;
let lastKnownNow = Date.now();
let visibilityAttached = false;

function isDocumentHidden(): boolean {
  return typeof document !== "undefined" && document.hidden === true;
}

function stopBucket(bucket: TickerBucket): void {
  if (bucket.timerId !== null) {
    clearInterval(bucket.timerId);
    bucket.timerId = null;
  }
}

function startBucket(bucket: TickerBucket): void {
  if (bucket.timerId !== null || bucket.listeners.size === 0 || isDocumentHidden()) return;
  bucket.timerId = setInterval(() => {
    if (isDocumentHidden()) {
      stopBucket(bucket);
      return;
    }
    const now = Date.now();
    bucket.now = now;
    lastKnownNow = now;
    for (const cb of bucket.listeners) cb();
  }, bucket.intervalMs);
}

function onVisibilityChange(): void {
  if (isDocumentHidden()) {
    for (const bucket of buckets.values()) stopBucket(bucket);
    return;
  }
  const now = Date.now();
  lastKnownNow = now;
  for (const bucket of buckets.values()) {
    if (bucket.listeners.size === 0) continue;
    bucket.now = now;
    for (const cb of bucket.listeners) cb();
    startBucket(bucket);
  }
}

function attachVisibilityListener(): void {
  if (visibilityAttached || typeof document === "undefined") return;
  document.addEventListener("visibilitychange", onVisibilityChange);
  visibilityAttached = true;
}

function detachVisibilityListener(): void {
  if (!visibilityAttached || typeof document === "undefined") return;
  document.removeEventListener("visibilitychange", onVisibilityChange);
  visibilityAttached = false;
}

function subscribeBucket(bucket: TickerBucket, listener: () => void): () => void {
  if (totalListeners === 0) attachVisibilityListener();
  totalListeners += 1;
  if (bucket.listeners.size === 0) {
    const now = Date.now();
    bucket.now = now;
    lastKnownNow = now;
  }
  bucket.listeners.add(listener);
  startBucket(bucket);
  return () => {
    if (!bucket.listeners.delete(listener)) return;
    totalListeners = Math.max(0, totalListeners - 1);
    if (bucket.listeners.size === 0) stopBucket(bucket);
    if (totalListeners === 0) detachVisibilityListener();
  };
}

function getBucket(intervalMs: number): TickerBucket {
  let bucket = buckets.get(intervalMs);
  if (!bucket) {
    const created: TickerBucket = {
      intervalMs,
      listeners: new Set(),
      now: Date.now(),
      timerId: null,
      subscribe: (listener) => subscribeBucket(created, listener),
      getSnapshot: () => created.now,
    };
    buckets.set(intervalMs, created);
    bucket = created;
  }
  return bucket;
}

function noopSubscribe(): () => void {
  return () => undefined;
}

function getLatestNowSnapshot(): number {
  return lastKnownNow;
}

function countdownIntervalMs(targetMs: number, now: number): number | null {
  const remainingSec = Math.ceil((targetMs - now) / ONE_SECOND_MS);
  if (remainingSec <= 0) return null;
  return remainingSec >= HOUR_SECONDS ? ONE_MINUTE_MS : ONE_SECOND_MS;
}

function subscribeCountdown(targetMs: number | null, listener: () => void): () => void {
  const initialNow = Date.now();
  lastKnownNow = initialNow;
  if (targetMs === null) return () => undefined;

  let activeInterval: number | null = null;
  let activeUnsub: (() => void) | null = null;
  let disposed = false;

  const sync = (now: number) => {
    if (disposed) return;
    const nextInterval = countdownIntervalMs(targetMs, now);
    if (nextInterval === activeInterval) return;
    activeUnsub?.();
    activeUnsub = null;
    activeInterval = nextInterval;
    if (nextInterval === null) return;
    const bucket = getBucket(nextInterval);
    activeUnsub = bucket.subscribe(() => {
      const tickNow = bucket.now;
      lastKnownNow = tickNow;
      sync(tickNow);
      listener();
    });
  };

  sync(initialNow);

  return () => {
    disposed = true;
    activeUnsub?.();
    activeUnsub = null;
  };
}

export function useSecondTick(intervalMs: number | false = ONE_SECOND_MS): number {
  const bucket = intervalMs === false || intervalMs <= 0 ? null : getBucket(intervalMs);
  return useSyncExternalStore(
    bucket ? bucket.subscribe : noopSubscribe,
    bucket ? bucket.getSnapshot : getLatestNowSnapshot,
    bucket ? bucket.getSnapshot : getLatestNowSnapshot,
  );
}

export function useCountdownTick(targetMs: number | null): number {
  return useSyncExternalStore(
    (listener) => subscribeCountdown(targetMs, listener),
    getLatestNowSnapshot,
    getLatestNowSnapshot,
  );
}
