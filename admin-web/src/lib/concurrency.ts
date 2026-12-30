export const DEFAULT_BULK_CONCURRENCY = 6;

function toAbortError(signal: AbortSignal): unknown {
  return signal.reason ?? new DOMException("Aborted", "AbortError");
}

export async function mapWithConcurrency<T, R>(
  items: readonly T[],
  limit: number,
  fn: (item: T, index: number) => Promise<R> | R,
  signal?: AbortSignal,
): Promise<R[]> {
  if (signal?.aborted) {
    throw toAbortError(signal);
  }
  const len = items.length;
  if (len === 0) {
    return [];
  }

  const normalizedLimit = Number.isNaN(limit)
    ? DEFAULT_BULK_CONCURRENCY
    : limit === Number.POSITIVE_INFINITY
      ? len
      : Math.max(1, Math.floor(limit));
  const workerCount = Math.min(normalizedLimit, len);

  const results = new Array<R>(len);
  let nextIdx = 0;
  let hasError = false;
  let firstErrorIndex = Number.POSITIVE_INFINITY;
  let firstError: unknown;

  const runWorker = async () => {
    while (!hasError) {
      if (signal?.aborted) return;
      const idx = nextIdx;
      if (idx >= len) return;
      nextIdx += 1;
      try {
        results[idx] = await fn(items[idx]!, idx);
      } catch (err) {
        hasError = true;
        if (idx < firstErrorIndex) {
          firstErrorIndex = idx;
          firstError = err;
        }
      }
    }
  };

  const allWorkers = Promise.all(Array.from({ length: workerCount }, () => runWorker()));

  if (!signal) {
    await allWorkers;
  } else {
    let onAbort: (() => void) | undefined;
    const abortPromise = new Promise<never>((_resolve, reject) => {
      onAbort = () => reject(toAbortError(signal));
      signal.addEventListener("abort", onAbort, { once: true });
    });
    try {
      await Promise.race([allWorkers, abortPromise]);
    } finally {
      if (onAbort) {
        signal.removeEventListener("abort", onAbort);
      }
    }
  }

  if (signal?.aborted) {
    throw toAbortError(signal);
  }
  if (hasError) {
    throw firstError;
  }
  return results;
}
