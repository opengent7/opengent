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

it("bounds an unresponsive fallback lock holder even without a cooperative fetch", async () => {
  vi.useFakeTimers();
  vi.stubGlobal("navigator", {});
  const first = expect(withPlatformRefreshLock(() => new Promise(() => {}))).rejects.toMatchObject({
    name: "TimeoutError",
  });
  const second = withPlatformRefreshLock(async () => 2);
  await vi.advanceTimersByTimeAsync(75_000);
  await first;
  await expect(second).resolves.toBe(2);
});
