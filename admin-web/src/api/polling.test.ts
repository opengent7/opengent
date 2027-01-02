import { createClient, OpenGentApiError } from "@opengent/sdk";
import { QueryClient } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { backoffPollInterval, type PollableQuery } from "~/api/polling";
import {
  ensureRouteQueryData,
  parseRetryAfterSeconds,
  shouldRetry,
  wrapFetchWithRetryAfter,
} from "~/api/queryClient";

function setOnline(online: boolean): void {
  Object.defineProperty(navigator, "onLine", { value: online, configurable: true });
}

afterEach(() => {
  setOnline(true);
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("backoffPollInterval", () => {
  it("returns false when base interval is disabled or paused, without killing timers on offline rerenders", () => {
    expect(backoffPollInterval(false, { state: { status: "success" } })).toBe(false);
    expect(backoffPollInterval(0, { state: { status: "success" } })).toBe(false);
    expect(
      backoffPollInterval(5_000, { state: { status: "pending", fetchStatus: "paused" } }),
    ).toBe(false);

    setOnline(false);
    expect(backoffPollInterval(5_000, { state: { status: "success", fetchStatus: "idle" } })).toBe(
      5_000,
    );
    expect(
      backoffPollInterval(5_000, { state: { status: "success", fetchStatus: "paused" } }),
    ).toBe(false);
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
    expect(backoffPollInterval(10_000, query, { random: () => 0 })).toBe(45_000);
    expect(backoffPollInterval(10_000, query, { random: () => 1 })).toBe(51_750);
  });

  it("preserves the backoff interval during fetching transitions for both cached and uncached queries", () => {
    const withData = {
      status: "error" as "pending" | "error" | "success",
      fetchStatus: "idle" as "idle" | "fetching",
      dataUpdateCount: 1,
      errorUpdateCount: 1,
      errorUpdatedAt: 1000,
      fetchFailureCount: 3,
      error: new OpenGentApiError(503, "UNAVAILABLE", "down") as unknown,
    };
    const qWithData: PollableQuery = { state: withData };
    expect(backoffPollInterval(3_000, qWithData, { random: () => 0.5 })).toBe(24_000);

    withData.fetchStatus = "fetching";
    withData.fetchFailureCount = 0;
    expect(backoffPollInterval(3_000, qWithData, { random: () => 0.5 })).toBe(24_000);

    withData.fetchFailureCount = 1;
    expect(backoffPollInterval(3_000, qWithData, { random: () => 0.5 })).toBe(24_000);

    withData.status = "success";
    withData.fetchStatus = "idle";
    withData.dataUpdateCount = 2;
    withData.fetchFailureCount = 0;
    withData.error = null;
    expect(backoffPollInterval(3_000, qWithData, { random: () => 0.5 })).toBe(3_000);

    const noPriorData = {
      status: "error" as "pending" | "error" | "success",
      fetchStatus: "idle" as "idle" | "fetching",
      dataUpdateCount: 0,
      errorUpdateCount: 1,
      errorUpdatedAt: 2000,
      fetchFailureCount: 3,
      error: new OpenGentApiError(503, "UNAVAILABLE", "down") as unknown,
    };
    const qNoData: PollableQuery = { state: noPriorData };
    expect(backoffPollInterval(3_000, qNoData, { random: () => 0.5 })).toBe(24_000);

    noPriorData.status = "pending";
    noPriorData.fetchStatus = "fetching";
    noPriorData.fetchFailureCount = 0;
    noPriorData.error = null;
    expect(backoffPollInterval(3_000, qNoData, { random: () => 0.5 })).toBe(24_000);

    noPriorData.status = "success";
    noPriorData.fetchStatus = "idle";
    noPriorData.dataUpdateCount = 1;
    expect(backoffPollInterval(3_000, qNoData, { random: () => 0.5 })).toBe(3_000);
  });

  it("parses Retry-After headers across delta-seconds, HTTP-date, invalid, negative, and >120s bounds", () => {
    const now = Date.UTC(2026, 9, 21, 7, 28, 0);
    expect(parseRetryAfterSeconds(null, now)).toBeUndefined();
    expect(parseRetryAfterSeconds("", now)).toBeUndefined();
    expect(parseRetryAfterSeconds("   ", now)).toBeUndefined();
    expect(parseRetryAfterSeconds("0", now)).toBeUndefined();
    expect(parseRetryAfterSeconds("0.0", now)).toBeUndefined();
    expect(parseRetryAfterSeconds("-10", now)).toBeUndefined();
    expect(parseRetryAfterSeconds("+10", now)).toBeUndefined();
    expect(parseRetryAfterSeconds("abc", now)).toBeUndefined();
    expect(parseRetryAfterSeconds("30s", now)).toBeUndefined();
    expect(parseRetryAfterSeconds("1e5", now)).toBeUndefined();
    expect(parseRetryAfterSeconds("Infinity", now)).toBeUndefined();
    expect(parseRetryAfterSeconds("not:a:date", now)).toBeUndefined();
    expect(parseRetryAfterSeconds("30", now)).toBe(30);
    expect(parseRetryAfterSeconds(" 45 ", now)).toBe(45);
    expect(parseRetryAfterSeconds("1.5", now)).toBe(1.5);
    expect(parseRetryAfterSeconds("120", now)).toBe(120);
    expect(parseRetryAfterSeconds("999", now)).toBe(120);
    expect(parseRetryAfterSeconds("Wed, 21 Oct 2026 07:28:45 GMT", now)).toBe(45);
    expect(parseRetryAfterSeconds("Wed, 21 Oct 2026 07:35:00 GMT", now)).toBe(120);
    expect(parseRetryAfterSeconds("Wed, 21 Oct 2026 07:28:00 GMT", now)).toBeUndefined();
    expect(parseRetryAfterSeconds("Wed, 21 Oct 2026 07:27:00 GMT", now)).toBeUndefined();
  });

  it("propagates HTTP 429 Retry-After per response without touching non-429/SSE responses or cross-contaminating concurrent 429s", async () => {
    vi.useFakeTimers();
    vi.setSystemTime(Date.UTC(2026, 9, 21, 7, 28, 0));

    const sseResponse = new Response("data: ok\n\n", {
      status: 200,
      headers: { "Content-Type": "text/event-stream", "Retry-After": "30" },
    });
    const okFetch = wrapFetchWithRetryAfter(async () => sseResponse);
    expect(await okFetch("https://og.test/events/stream")).toBe(sseResponse);

    const plain429WithoutHeader = new Response("Too Many Requests", {
      status: 429,
      headers: { "Content-Type": "text/plain" },
    });
    const noHeaderFetch = wrapFetchWithRetryAfter(async () => plain429WithoutHeader);
    expect(await noHeaderFetch("https://og.test/api/v1/tenants")).toBe(plain429WithoutHeader);

    const jsonClient = createClient({
      baseUrl: "https://og.test",
      retry: { attempts: 1 },
      fetch: wrapFetchWithRetryAfter(
        async () =>
          new Response(
            JSON.stringify({
              error: {
                code: "RATE_LIMITED",
                message: "slow",
                details: { scope: "tenant" },
                request_id: "req_json_1",
              },
            }),
            {
              status: 429,
              headers: {
                "Content-Type": "application/json; charset=utf-8",
                "Retry-After": "Wed, 21 Oct 2026 07:28:45 GMT",
              },
            },
          ),
      ),
    });
    const jsonErr = await jsonClient.tenants.list().catch((e: unknown) => e);
    expect(jsonErr).toBeInstanceOf(OpenGentApiError);
    expect((jsonErr as OpenGentApiError).code).toBe("RATE_LIMITED");
    expect((jsonErr as OpenGentApiError).requestId).toBe("req_json_1");
    expect((jsonErr as OpenGentApiError).details).toEqual({
      scope: "tenant",
      retry_after_seconds: 45,
    });

    const bodyPriorityClient = createClient({
      baseUrl: "https://og.test",
      retry: { attempts: 1 },
      fetch: wrapFetchWithRetryAfter(
        async () =>
          new Response(
            JSON.stringify({
              error: {
                code: "RATE_LIMITED",
                message: "slow",
                details: { retry_after_seconds: 25 },
              },
            }),
            {
              status: 429,
              headers: { "Content-Type": "application/json", "Retry-After": "90" },
            },
          ),
      ),
    });
    const bodyErr = await bodyPriorityClient.tenants.list().catch((e: unknown) => e);
    expect((bodyErr as OpenGentApiError).details).toEqual({ retry_after_seconds: 25 });

    const plainWithHeaderAndReqIdClient = createClient({
      baseUrl: "https://og.test",
      retry: { attempts: 1 },
      fetch: wrapFetchWithRetryAfter(
        async () =>
          new Response("Too Many Requests", {
            status: 429,
            statusText: "Too Many Requests",
            headers: {
              "Content-Type": "text/plain",
              "Retry-After": "500",
              "X-Request-ID": "req_plain_429",
            },
          }),
      ),
    });
    const plainApiErr = await plainWithHeaderAndReqIdClient.tenants.list().catch((e: unknown) => e);
    expect(plainApiErr).toBeInstanceOf(OpenGentApiError);
    expect((plainApiErr as OpenGentApiError).code).toBe("UNKNOWN");
    expect((plainApiErr as OpenGentApiError).message).toBe("Too Many Requests");
    expect((plainApiErr as OpenGentApiError).requestId).toBe("req_plain_429");
    expect((plainApiErr as OpenGentApiError).details).toEqual({ retry_after_seconds: 120 });
    expect(
      backoffPollInterval(
        3_000,
        {
          state: { status: "error", errorUpdateCount: 1, fetchFailureCount: 1, error: plainApiErr },
        },
        { random: () => 0.5 },
      ),
    ).toBe(120_000);

    const nonEnvelopeJsonClient = createClient({
      baseUrl: "https://og.test",
      retry: { attempts: 1 },
      fetch: wrapFetchWithRetryAfter(
        async () =>
          new Response(JSON.stringify({ message: "proxy throttle" }), {
            status: 429,
            statusText: "Too Many Requests",
            headers: { "Content-Type": "application/json", "Retry-After": "40" },
          }),
      ),
    });
    const nonEnvelopeErr = await nonEnvelopeJsonClient.tenants.list().catch((e: unknown) => e);
    expect(nonEnvelopeErr).toBeInstanceOf(OpenGentApiError);
    expect((nonEnvelopeErr as OpenGentApiError).code).toBe("UNKNOWN");
    expect((nonEnvelopeErr as OpenGentApiError).requestId).toBeUndefined();
    expect((nonEnvelopeErr as OpenGentApiError).details).toEqual({ retry_after_seconds: 40 });

    const concurrentClient = createClient({
      baseUrl: "https://og.test",
      retry: { attempts: 1 },
      fetch: wrapFetchWithRetryAfter(async (input) => {
        const url =
          typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
        if (url.includes("/tenants")) {
          return new Response("Too Many Requests", {
            status: 429,
            statusText: "Too Many Requests",
            headers: { "Content-Type": "text/plain", "Retry-After": "60" },
          });
        }
        if (url.includes("/plans")) {
          return new Response("Too Many Requests", {
            status: 429,
            statusText: "Too Many Requests",
            headers: { "Content-Type": "text/plain", "Retry-After": "5" },
          });
        }
        return new Response("Too Many Requests", {
          status: 429,
          statusText: "Too Many Requests",
          headers: { "Content-Type": "text/plain" },
        });
      }),
    });

    const [err60, err5, errNoHeader] = await Promise.all([
      concurrentClient.tenants.list().catch((e: unknown) => e),
      concurrentClient.plans.list().catch((e: unknown) => e),
      concurrentClient.agents.list().catch((e: unknown) => e),
    ]);

    for (const err of [err60, err5, errNoHeader]) {
      expect(err).toBeInstanceOf(OpenGentApiError);
      expect((err as OpenGentApiError).status).toBe(429);
      expect((err as OpenGentApiError).code).toBe("UNKNOWN");
      expect((err as OpenGentApiError).requestId).toBeUndefined();
    }
    expect((err60 as OpenGentApiError).details).toEqual({ retry_after_seconds: 60 });
    expect((err5 as OpenGentApiError).details).toEqual({ retry_after_seconds: 5 });
    expect((errNoHeader as OpenGentApiError).details).toEqual({});

    expect(
      backoffPollInterval(
        3_000,
        { state: { status: "error", errorUpdateCount: 1, fetchFailureCount: 1, error: err60 } },
        { random: () => 0.5 },
      ),
    ).toBe(60_000);
    expect(
      backoffPollInterval(
        3_000,
        { state: { status: "error", errorUpdateCount: 1, fetchFailureCount: 1, error: err5 } },
        { random: () => 0.5 },
      ),
    ).toBe(6_000);
    expect(
      backoffPollInterval(
        3_000,
        {
          state: { status: "error", errorUpdateCount: 1, fetchFailureCount: 1, error: errNoHeader },
        },
        { random: () => 0.5 },
      ),
    ).toBe(6_000);
  });

  it("cancels oversized streaming 429 JSON bodies promptly without Content-Length or with spoofed Content-Length", async () => {
    const encoder = new TextEncoder();

    const makeChunkedStream = (chunks: Uint8Array[]) => {
      let index = 0;
      let pulls = 0;
      let cancelled = false;
      const stream = new ReadableStream<Uint8Array>(
        {
          pull(controller) {
            pulls += 1;
            const next = chunks[index];
            index += 1;
            if (next) {
              controller.enqueue(next);
            } else {
              controller.close();
            }
          },
          cancel() {
            cancelled = true;
          },
        },
        { highWaterMark: 0 },
      );
      return { stream, getPulls: () => pulls, isCancelled: () => cancelled };
    };

    const bigJson = JSON.stringify({
      error: {
        code: "RATE_LIMITED",
        message: "x".repeat(160_000),
      },
    });
    const bigBytes = encoder.encode(bigJson);
    const chunkSize = 16_384;
    const bigChunks: Uint8Array[] = [];
    for (let offset = 0; offset < bigBytes.byteLength; offset += chunkSize) {
      bigChunks.push(bigBytes.subarray(offset, offset + chunkSize));
    }

    const chunkedNoLength = makeChunkedStream(bigChunks);
    const noLengthClient = createClient({
      baseUrl: "https://og.test",
      retry: { attempts: 1 },
      fetch: wrapFetchWithRetryAfter(
        async () =>
          new Response(chunkedNoLength.stream, {
            status: 429,
            statusText: "Too Many Requests",
            headers: { "Content-Type": "application/json", "Retry-After": "45" },
          }),
      ),
    });
    const noLengthErr = await noLengthClient.tenants.list().catch((e: unknown) => e);
    expect(chunkedNoLength.isCancelled()).toBe(true);
    expect(chunkedNoLength.getPulls()).toBe(5);
    expect(chunkedNoLength.getPulls()).toBeLessThan(bigChunks.length);
    expect(noLengthErr).toBeInstanceOf(OpenGentApiError);
    expect((noLengthErr as OpenGentApiError).code).toBe("UNKNOWN");
    expect((noLengthErr as OpenGentApiError).message).toBe("Too Many Requests");
    expect((noLengthErr as OpenGentApiError).requestId).toBeUndefined();
    expect((noLengthErr as OpenGentApiError).details).toEqual({ retry_after_seconds: 45 });

    const spoofedLength = makeChunkedStream(bigChunks);
    const spoofedClient = createClient({
      baseUrl: "https://og.test",
      retry: { attempts: 1 },
      fetch: wrapFetchWithRetryAfter(
        async () =>
          new Response(spoofedLength.stream, {
            status: 429,
            statusText: "Too Many Requests",
            headers: {
              "Content-Type": "application/json",
              "Content-Length": "100",
              "Retry-After": "30",
              "X-Request-ID": "req_spoofed_len",
            },
          }),
      ),
    });
    const spoofedErr = await spoofedClient.tenants.list().catch((e: unknown) => e);
    expect(spoofedLength.isCancelled()).toBe(true);
    expect(spoofedLength.getPulls()).toBe(5);
    expect(spoofedLength.getPulls()).toBeLessThan(bigChunks.length);
    expect(spoofedErr).toBeInstanceOf(OpenGentApiError);
    expect((spoofedErr as OpenGentApiError).code).toBe("UNKNOWN");
    expect((spoofedErr as OpenGentApiError).requestId).toBe("req_spoofed_len");
    expect((spoofedErr as OpenGentApiError).details).toEqual({ retry_after_seconds: 30 });

    const declaredHuge = makeChunkedStream(bigChunks);
    const declaredHugeClient = createClient({
      baseUrl: "https://og.test",
      retry: { attempts: 1 },
      fetch: wrapFetchWithRetryAfter(
        async () =>
          new Response(declaredHuge.stream, {
            status: 429,
            statusText: "Too Many Requests",
            headers: {
              "Content-Type": "application/json",
              "Content-Length": "200000",
              "Retry-After": "20",
            },
          }),
      ),
    });
    const declaredHugeErr = await declaredHugeClient.tenants.list().catch((e: unknown) => e);
    expect(declaredHuge.isCancelled()).toBe(true);
    expect(declaredHuge.getPulls()).toBe(0);
    expect((declaredHugeErr as OpenGentApiError).code).toBe("UNKNOWN");
    expect((declaredHugeErr as OpenGentApiError).details).toEqual({ retry_after_seconds: 20 });

    const exactEnvelopePrefix = '{"error":{"code":"RATE_LIMITED","message":"';
    const exactEnvelopeSuffix = '","details":{"scope":"edge"}}}';
    const paddingLen =
      65_536 -
      encoder.encode(exactEnvelopePrefix).byteLength -
      encoder.encode(exactEnvelopeSuffix).byteLength -
      3;
    const exactPayload = `${exactEnvelopePrefix}${"a".repeat(paddingLen)}中${exactEnvelopeSuffix}`;
    const exactBytes = encoder.encode(exactPayload);
    expect(exactBytes.byteLength).toBe(65_536);
    const splitAt = exactBytes.byteLength - encoder.encode(exactEnvelopeSuffix).byteLength - 1;
    const exactStream = makeChunkedStream([
      exactBytes.subarray(0, splitAt),
      exactBytes.subarray(splitAt),
    ]);
    const exactClient = createClient({
      baseUrl: "https://og.test",
      retry: { attempts: 1 },
      fetch: wrapFetchWithRetryAfter(
        async () =>
          new Response(exactStream.stream, {
            status: 429,
            headers: { "Content-Type": "application/json", "Retry-After": "50" },
          }),
      ),
    });
    const exactErr = await exactClient.tenants.list().catch((e: unknown) => e);
    expect(exactStream.isCancelled()).toBe(false);
    expect(exactErr).toBeInstanceOf(OpenGentApiError);
    expect((exactErr as OpenGentApiError).code).toBe("RATE_LIMITED");
    expect((exactErr as OpenGentApiError).message.endsWith("中")).toBe(true);
    expect((exactErr as OpenGentApiError).details).toEqual({
      scope: "edge",
      retry_after_seconds: 50,
    });
  });

  it("does not hang when an oversized 429 stream cancel() promise never settles", async () => {
    const encoder = new TextEncoder();
    const bigChunk = encoder.encode("x".repeat(70_000));
    let cancelCalled = false;
    let index = 0;
    const hangingCancelStream = new ReadableStream<Uint8Array>(
      {
        pull(controller) {
          if (index === 0) {
            index += 1;
            controller.enqueue(bigChunk);
          } else {
            controller.close();
          }
        },
        cancel() {
          cancelCalled = true;
          return new Promise<void>(() => {});
        },
      },
      { highWaterMark: 0 },
    );

    const client = createClient({
      baseUrl: "https://og.test",
      retry: { attempts: 1 },
      fetch: wrapFetchWithRetryAfter(
        async () =>
          new Response(hangingCancelStream, {
            status: 429,
            statusText: "Too Many Requests",
            headers: { "Content-Type": "application/json", "Retry-After": "35" },
          }),
      ),
    });

    const err = await client.tenants.list().catch((e: unknown) => e);
    expect(cancelCalled).toBe(true);
    expect(err).toBeInstanceOf(OpenGentApiError);
    expect((err as OpenGentApiError).status).toBe(429);
    expect((err as OpenGentApiError).code).toBe("UNKNOWN");
    expect((err as OpenGentApiError).details).toEqual({ retry_after_seconds: 35 });
    expect(hangingCancelStream.locked).toBe(false);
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
