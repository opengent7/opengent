import { createClient } from "@opengent/sdk";
import { expect, it, vi, afterEach } from "vite-plus/test";
import { withPlatformRefreshLock } from "./crossTab";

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
