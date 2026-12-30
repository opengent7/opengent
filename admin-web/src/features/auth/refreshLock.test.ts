import { createClient } from "@opengent/sdk";
import { expect, it, vi, afterEach } from "vite-plus/test";
import { LOCK_TIMEOUT_MS, LOCK_WAIT_TIMEOUT_MS, withPlatformRefreshLock } from "./crossTab";

afterEach(() => {
  vi.restoreAllMocks();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

it("releases the Web Lock to tab two after a stalled refresh aborts", async () => {
  let tail = Promise.resolve();
  const locks = {
    request: vi.fn((_name: string, _options: LockOptions, fn: () => Promise<void>) => {
      const next = tail.then(fn);
      tail = next.catch(() => {});
      return next;
    }),
  };
  vi.stubGlobal("navigator", { locks });
  let started!: () => void;
  const entered = new Promise<void>((resolve) => {
    started = resolve;
  });
  let captured!: AbortSignal;
  const client = createClient({
    baseUrl: "https://og.test",
    refreshTimeoutMs: 40,
    withRefreshLock: withPlatformRefreshLock,
    fetch: async (input) =>
      new Promise<Response>(() => {
        captured = (input as Request).signal;
        started();
      }),
  });
  const deadline = new AbortController();
  const timeout = vi.spyOn(AbortSignal, "timeout").mockReturnValue(deadline.signal);
  const first = client.auth.refreshToken({ body: {} });
  await entered;
  expect(timeout).toHaveBeenCalledWith(40);
  expect(locks.request).toHaveBeenCalledTimes(1);
  const acquired = vi.fn(async () => 2);
  const second = withPlatformRefreshLock(acquired);
  expect(acquired).not.toHaveBeenCalled();
  deadline.abort(new DOMException("Timeout", "TimeoutError"));
  expect(captured.aborted).toBe(true);
  await expect(first).rejects.toMatchObject({ name: "TimeoutError" });
  await expect(second).resolves.toBe(2);
  expect(locks.request).toHaveBeenCalledTimes(2);
});

it.each(["web", "fallback"])(
  "keeps the %s mutex until an aborted callback settles",
  async (mode) => {
    vi.useFakeTimers();
    let tail = Promise.resolve();
    const locks = {
      request(_name: string, _options: LockOptions, fn: () => Promise<void>) {
        const next = tail.then(fn);
        tail = next.catch(() => {});
        return next;
      },
    };
    vi.stubGlobal("navigator", mode === "web" ? { locks } : {});
    let release!: () => void;
    const delayed = new Promise<void>((resolve) => {
      release = resolve;
    });
    let held!: AbortSignal;
    const commits: string[] = [];
    const first = expect(
      withPlatformRefreshLock(async (signal) => {
        held = signal;
        await delayed;
        signal.throwIfAborted();
        commits.push("first");
      }),
    ).rejects.toMatchObject({ name: "TimeoutError" });
    const second = withPlatformRefreshLock(async () => {
      commits.push("second");
    });
    await vi.advanceTimersByTimeAsync(75000);
    expect(held.aborted).toBe(true);
    expect(commits).toEqual([]);
    release();
    await first;
    await second;
    expect(commits).toEqual(["second"]);
  },
);

it("bounds fallbackLockTail wait time at LOCK_WAIT_TIMEOUT_MS without breaking mutex exclusivity", async () => {
  vi.useFakeTimers();
  vi.stubGlobal("navigator", {});

  let releaseHolder!: () => void;
  const holderDone = new Promise<void>((resolve) => {
    releaseHolder = resolve;
  });
  let holderSignal!: AbortSignal;
  const order: string[] = [];

  const holder = expect(
    withPlatformRefreshLock(async (signal) => {
      holderSignal = signal;
      order.push("holder:start");
      await holderDone;
      signal.throwIfAborted();
      order.push("holder:commit");
    }),
  ).rejects.toMatchObject({ name: "TimeoutError" });

  const waiter2Callback = vi.fn(async () => {
    order.push("waiter2");
  });
  const waiter2 = expect(withPlatformRefreshLock(waiter2Callback)).rejects.toMatchObject({
    name: "TimeoutError",
  });

  await vi.advanceTimersByTimeAsync(30_000);
  const waiter3Callback = vi.fn(async () => {
    order.push("waiter3");
    return "third";
  });
  const waiter3 = withPlatformRefreshLock(waiter3Callback);

  await vi.advanceTimersByTimeAsync(LOCK_TIMEOUT_MS - 30_000);
  expect(holderSignal.aborted).toBe(true);
  expect(waiter2Callback).not.toHaveBeenCalled();
  expect(waiter3Callback).not.toHaveBeenCalled();

  await vi.advanceTimersByTimeAsync(LOCK_WAIT_TIMEOUT_MS - LOCK_TIMEOUT_MS);
  await waiter2;
  expect(waiter2Callback).not.toHaveBeenCalled();
  expect(waiter3Callback).not.toHaveBeenCalled();
  expect(order).toEqual(["holder:start"]);

  releaseHolder();
  await holder;
  await expect(waiter3).resolves.toBe("third");
  expect(waiter3Callback).toHaveBeenCalledTimes(1);
  expect(order).toEqual(["holder:start", "waiter3"]);
});

it("aborts Web Locks wait request at LOCK_WAIT_TIMEOUT_MS when lock is never granted", async () => {
  vi.useFakeTimers();
  let capturedSignal: AbortSignal | undefined;
  const locks = {
    request: vi.fn(
      (_name: string, options: LockOptions, _fn: () => Promise<void>) =>
        new Promise<void>((_resolve, reject) => {
          capturedSignal = options.signal;
          options.signal?.addEventListener("abort", () => reject(options.signal?.reason));
        }),
    ),
  };
  vi.stubGlobal("navigator", { locks });

  const fn = vi.fn(async () => "never");
  const pending = expect(withPlatformRefreshLock(fn)).rejects.toMatchObject({
    name: "TimeoutError",
  });

  await vi.advanceTimersByTimeAsync(LOCK_WAIT_TIMEOUT_MS - 1);
  expect(capturedSignal?.aborted).toBe(false);

  await vi.advanceTimersByTimeAsync(1);
  expect(capturedSignal?.aborted).toBe(true);
  await pending;
  expect(fn).not.toHaveBeenCalled();
});
