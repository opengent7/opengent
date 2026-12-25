import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { backoffPollInterval, type PollableQuery } from "~/api/polling";
import { ensureRouteQueryData, shouldRetry } from "~/api/queryClient";

function setOnline(online: boolean): void {
  Object.defineProperty(navigator, "onLine", { value: online, configurable: true });
}

afterEach(() => {
  setOnline(true);
  vi.restoreAllMocks();
});

describe("backoffPollInterval", () => {
  it("returns false when base interval is disabled, paused, or offline", () => {
    expect(backoffPollInterval(false, { state: { status: "success" } })).toBe(false);
    expect(backoffPollInterval(0, { state: { status: "success" } })).toBe(false);
    expect(
      backoffPollInterval(5_000, { state: { status: "pending", fetchStatus: "paused" } }),
    ).toBe(false);

    setOnline(false);
    expect(backoffPollInterval(5_000, { state: { status: "success" } })).toBe(false);
  });

  it("returns exact baseMs when healthy without jitter", () => {
    const query: PollableQuery = {
      state: { status: "success", dataUpdateCount: 1, errorUpdateCount: 0, fetchFailureCount: 0 },
    };
    expect(backoffPollInterval(3_000, query, { random: () => 0 })).toBe(3_000);
    expect(backoffPollInterval(3_000, query, { random: () => 1 })).toBe(3_000);
  });

  it("backs off exponentially up to 8x with ±15% jitter on consecutive errors and resets on recovery", () => {
    const state = {
      status: "success" as "success" | "error",
      dataUpdateCount: 1,
      errorUpdateCount: 0,
      errorUpdatedAt: 0,
      fetchFailureCount: 0,
      error: undefined as unknown,
    };
    const query: PollableQuery = { state };
    expect(backoffPollInterval(10_000, query, { random: () => 0.5 })).toBe(10_000);

    state.status = "error";
    state.errorUpdateCount = 1;
    state.fetchFailureCount = 1;
    state.errorUpdatedAt = 1000;
    expect(backoffPollInterval(10_000, query, { random: () => 0.5 })).toBe(20_000);
    expect(backoffPollInterval(10_000, query, { random: () => 0 })).toBe(17_000);
    expect(backoffPollInterval(10_000, query, { random: () => 1 })).toBe(23_000);

    state.errorUpdateCount = 2;
    state.errorUpdatedAt = 2000;
    expect(backoffPollInterval(10_000, query, { random: () => 0.5 })).toBe(40_000);

    state.errorUpdateCount = 3;
    state.errorUpdatedAt = 3000;
    expect(backoffPollInterval(10_000, query, { random: () => 0.5 })).toBe(80_000);

    state.errorUpdateCount = 6;
    state.errorUpdatedAt = 6000;
    expect(backoffPollInterval(10_000, query, { random: () => 0.5 })).toBe(80_000);

    state.status = "success";
    state.dataUpdateCount = 2;
    state.fetchFailureCount = 0;
    expect(backoffPollInterval(10_000, query, { random: () => 0.5 })).toBe(10_000);

    state.status = "error";
    state.errorUpdateCount = 7;
    state.fetchFailureCount = 1;
    state.errorUpdatedAt = 7000;
    expect(backoffPollInterval(10_000, query, { random: () => 0.5 })).toBe(20_000);
  });

  it("keeps the sampled jitter interval stable across rerenders for the same error state", () => {
    const query: PollableQuery = {
      state: {
        status: "error",
        dataUpdateCount: 1,
        errorUpdateCount: 1,
        errorUpdatedAt: 1234,
        fetchFailureCount: 1,
      },
    };
    const first = backoffPollInterval(10_000, query);
    const second = backoffPollInterval(10_000, query);
    expect(first).toBe(second);
    expect(first).toBeGreaterThanOrEqual(17_000);
    expect(first).toBeLessThanOrEqual(23_000);
  });

  it("respects retry_after_seconds when larger than the exponential delay", () => {
    const query: PollableQuery = {
      state: {
        status: "error",
        errorUpdateCount: 1,
        fetchFailureCount: 1,
        error: new OpenGentApiError(429, "RATE_LIMITED", "slow down", { retry_after_seconds: 45 }),
      },
    };
    expect(backoffPollInterval(10_000, query, { random: () => 0.5 })).toBe(45_000);
  });
});

describe("shouldRetry & ensureRouteQueryData", () => {
  it("stops retrying on abort, offline, and non-retryable 4xx while bounding 5xx/429 to 2 retries", () => {
    expect(shouldRetry(0, new DOMException("Aborted", "AbortError"))).toBe(false);
    expect(shouldRetry(0, new OpenGentApiError(404, "NOT_FOUND", "missing"))).toBe(false);
    expect(shouldRetry(0, new OpenGentApiError(429, "RATE_LIMITED", "limit"))).toBe(true);
    expect(shouldRetry(1, new OpenGentApiError(429, "RATE_LIMITED", "limit"))).toBe(true);
    expect(shouldRetry(2, new OpenGentApiError(429, "RATE_LIMITED", "limit"))).toBe(false);
    expect(shouldRetry(0, new OpenGentApiError(503, "UNAVAILABLE", "down"))).toBe(true);
    expect(shouldRetry(2, new OpenGentApiError(503, "UNAVAILABLE", "down"))).toBe(false);

    setOnline(false);
    expect(shouldRetry(0, new OpenGentApiError(503, "UNAVAILABLE", "down"))).toBe(false);
  });

  it("fails fast on uncached route data when offline without hanging, while serving fresh cache", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { staleTime: 60_000 } } });
    const queryFn = vi.fn(async () => ({ id: "tnt_globex" }));
    setOnline(false);

    await expect(
      ensureRouteQueryData(qc, {
        queryKey: ["tenant", "globex", "detail"],
        queryFn,
        staleTime: 60_000,
      }),
    ).rejects.toBeInstanceOf(TypeError);
    expect(queryFn).not.toHaveBeenCalled();

    qc.setQueryData(["tenant", "acme", "detail"], { id: "tnt_acme" });
    await expect(
      ensureRouteQueryData(qc, {
        queryKey: ["tenant", "acme", "detail"],
        queryFn,
        staleTime: 60_000,
      }),
    ).resolves.toEqual({ id: "tnt_acme" });
    expect(queryFn).not.toHaveBeenCalled();
  });
});
