import { describe, expect, it, vi } from "vite-plus/test";

import { DEFAULT_BULK_CONCURRENCY, mapWithConcurrency } from "~/lib/concurrency";

function deferred<T = void>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

describe("mapWithConcurrency", () => {
  it("exports default bulk concurrency matching instance bulk actions", () => {
    expect(DEFAULT_BULK_CONCURRENCY).toBe(6);
  });

  it("handles empty inputs without invoking fn", async () => {
    const fn = vi.fn();
    await expect(mapWithConcurrency([], 6, fn)).resolves.toEqual([]);
    expect(fn).not.toHaveBeenCalled();
  });

  it("clamps worker count when limit exceeds items length", async () => {
    let inFlight = 0;
    let maxInFlight = 0;
    const out = await mapWithConcurrency([10, 20, 30], 20, async (x, idx) => {
      inFlight += 1;
      maxInFlight = Math.max(maxInFlight, inFlight);
      await Promise.resolve();
      inFlight -= 1;
      return x + idx;
    });
    expect(out).toEqual([10, 21, 32]);
    expect(maxInFlight).toBe(3);
  });

  it("runs strictly serially when limit is 1 or non-positive", async () => {
    for (const limit of [1, 0, -5, 1.9]) {
      let inFlight = 0;
      let maxInFlight = 0;
      const order: number[] = [];
      const out = await mapWithConcurrency([1, 2, 3, 4], limit, async (x) => {
        inFlight += 1;
        maxInFlight = Math.max(maxInFlight, inFlight);
        order.push(x);
        await new Promise((r) => setTimeout(r, 2));
        inFlight -= 1;
        return x * 2;
      });
      expect(out).toEqual([2, 4, 6, 8]);
      expect(maxInFlight).toBe(1);
      expect(order).toEqual([1, 2, 3, 4]);
    }
  });

  it("handles NaN and Infinity limits safely", async () => {
    let maxNaN = 0;
    let inFlight = 0;
    await mapWithConcurrency(
      Array.from({ length: 10 }, (_, i) => i),
      Number.NaN,
      async (x) => {
        inFlight += 1;
        maxNaN = Math.max(maxNaN, inFlight);
        await new Promise((r) => setTimeout(r, 5));
        inFlight -= 1;
        return x;
      },
    );
    expect(maxNaN).toBe(DEFAULT_BULK_CONCURRENCY);

    let maxInf = 0;
    await mapWithConcurrency(
      Array.from({ length: 8 }, (_, i) => i),
      Number.POSITIVE_INFINITY,
      async (x) => {
        inFlight += 1;
        maxInf = Math.max(maxInf, inFlight);
        await new Promise((r) => setTimeout(r, 5));
        inFlight -= 1;
        return x;
      },
    );
    expect(maxInf).toBe(8);
  });

  it("never exceeds the concurrency cap and preserves exact input order", async () => {
    let inFlight = 0;
    let maxInFlight = 0;
    const delays = [25, 5, 20, 2, 18, 1, 15, 3, 12, 4, 10, 6];
    const out = await mapWithConcurrency(delays, 4, async (ms, idx) => {
      inFlight += 1;
      maxInFlight = Math.max(maxInFlight, inFlight);
      await new Promise((r) => setTimeout(r, ms));
      inFlight -= 1;
      return `item-${idx}`;
    });
    expect(maxInFlight).toBe(4);
    expect(out).toEqual(delays.map((_, i) => `item-${i}`));
  });

  it("stops scheduling new work after an error, waits for in-flight workers, and reports the lowest-index error deterministically", async () => {
    const gates = Array.from({ length: 5 }, () => deferred<void>());
    const started: number[] = [];
    const settled: number[] = [];

    const run = mapWithConcurrency([0, 1, 2, 3, 4], 3, async (idx) => {
      started.push(idx);
      await gates[idx]!.promise;
      settled.push(idx);
      if (idx === 0) throw new Error("err-0");
      if (idx === 2) throw new Error("err-2");
      return idx;
    });

    await Promise.resolve();
    expect(started).toEqual([0, 1, 2]);

    gates[2]!.resolve();
    await Promise.resolve();
    await Promise.resolve();
    expect(started).toEqual([0, 1, 2]);

    gates[0]!.resolve();
    gates[1]!.resolve();

    await expect(run).rejects.toThrow("err-0");
    expect(started).toEqual([0, 1, 2]);
    expect(settled.sort()).toEqual([0, 1, 2]);
  });

  it("rethrows falsy thrown error values faithfully", async () => {
    await expect(
      mapWithConcurrency([0], 2, async () => {
        throw undefined;
      }),
    ).rejects.toBeUndefined();
  });

  it("rejects immediately when given a pre-aborted AbortSignal for empty or non-empty inputs", async () => {
    const ac = new AbortController();
    ac.abort(new DOMException("Cancelled early", "AbortError"));
    const fn = vi.fn();

    await expect(mapWithConcurrency([], 6, fn, ac.signal)).rejects.toThrow("Cancelled early");
    await expect(mapWithConcurrency([1, 2, 3], 6, fn, ac.signal)).rejects.toThrow(
      "Cancelled early",
    );
    expect(fn).not.toHaveBeenCalled();
  });

  it("rejects immediately on mid-flight AbortSignal even when in-flight tasks hang and cleans up listeners", async () => {
    const ac = new AbortController();
    const neverSettled = deferred<void>();
    const started: number[] = [];

    const run = mapWithConcurrency(
      [0, 1, 2, 3, 4, 5],
      2,
      async (idx) => {
        started.push(idx);
        await neverSettled.promise;
        return idx;
      },
      ac.signal,
    );

    await Promise.resolve();
    expect(started).toEqual([0, 1]);

    ac.abort();
    await expect(run).rejects.toMatchObject({ name: "AbortError" });
    expect(started).toEqual([0, 1]);

    neverSettled.resolve();
    await Promise.resolve();
  });

  it("removes the abort event listener after normal completion", async () => {
    const ac = new AbortController();
    const addSpy = vi.spyOn(ac.signal, "addEventListener");
    const removeSpy = vi.spyOn(ac.signal, "removeEventListener");

    const out = await mapWithConcurrency([1, 2, 3], 2, async (x) => x + 1, ac.signal);
    expect(out).toEqual([2, 3, 4]);
    expect(addSpy).toHaveBeenCalledTimes(1);
    expect(removeSpy).toHaveBeenCalledTimes(1);
  });
});
