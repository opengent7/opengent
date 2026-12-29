import { OpenGentApiError } from "@opengent/sdk";
import { act, renderHook, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { type LogChunk, useBuildLog } from "~/features/custom-images/useBuildLog";

function createSseStream() {
  let controller!: ReadableStreamDefaultController<Uint8Array>;
  let cancelled = false;
  const enc = new TextEncoder();
  const body = new ReadableStream<Uint8Array>({
    start(c) {
      controller = c;
      c.enqueue(enc.encode(": connected\n\n"));
    },
    cancel() {
      cancelled = true;
    },
  });
  return {
    response: new Response(body, { status: 200, headers: { "Content-Type": "text/event-stream" } }),
    isCancelled: () => cancelled,
    log: (chunk: LogChunk) =>
      controller.enqueue(
        enc.encode(`id: ${chunk.seq}\nevent: log\ndata: ${JSON.stringify(chunk)}\n\n`),
      ),
    end: (status: string, truncated = false) => {
      controller.enqueue(
        enc.encode(`event: end\ndata: ${JSON.stringify({ status, truncated })}\n\n`),
      );
      controller.close();
    },
    close: () => controller.close(),
  };
}

function setDocumentHidden(hidden: boolean) {
  Object.defineProperty(document, "hidden", { configurable: true, value: hidden });
  Object.defineProperty(document, "visibilityState", {
    configurable: true,
    value: hidden ? "hidden" : "visible",
  });
  document.dispatchEvent(new Event("visibilitychange"));
}

function setNavigatorOnline(online: boolean) {
  Object.defineProperty(navigator, "onLine", { configurable: true, value: online });
  window.dispatchEvent(new Event(online ? "online" : "offline"));
}

beforeEach(() => {
  setDocumentHidden(false);
  setNavigatorOnline(true);
});

afterEach(() => {
  vi.restoreAllMocks();
  vi.useRealTimers();
  setDocumentHidden(false);
  setNavigatorOnline(true);
});

describe("useBuildLog", () => {
  it("streams a completed build in a single SSE-first request and applies end metadata", async () => {
    const stream = createSseStream();
    const rawGet = vi
      .spyOn(api.raw, "GET")
      .mockResolvedValueOnce({ response: stream.response } as never);
    const jsonGet = vi.spyOn(api.customImages, "getBuildLogs");

    const { result } = renderHook(() => useBuildLog("acme", "cib_done"));

    await waitFor(() => expect(result.current.phase).toBe("live"));
    expect(rawGet).toHaveBeenCalledTimes(1);
    expect(rawGet).toHaveBeenCalledWith(
      "/custom-image-builds/{build}/logs",
      expect.objectContaining({
        params: {
          path: { build: "cib_done" },
          query: { follow: true, after_seq: -1 },
          header: { "X-OpenGent-Tenant": "acme" },
        },
        parseAs: "stream",
      }),
    );
    expect(jsonGet).not.toHaveBeenCalled();

    act(() => {
      stream.log({ seq: 0, text: "line 0\n" });
      stream.log({ seq: 1, text: "line 1\n" });
      stream.end("succeeded", true);
    });

    await waitFor(() => expect(result.current.phase).toBe("ended"));
    expect(result.current.status).toBe("succeeded");
    expect(result.current.truncated).toBe(true);
    expect(result.current.lines).toEqual(["line 0\n", "line 1\n"]);
    expect(rawGet).toHaveBeenCalledTimes(1);
  });

  it("pauses an open SSE stream when the tab becomes hidden and resumes from lastSeq on visible without error", async () => {
    vi.useFakeTimers();
    const first = createSseStream();
    const second = createSseStream();
    const rawGet = vi
      .spyOn(api.raw, "GET")
      .mockResolvedValueOnce({ response: first.response } as never)
      .mockResolvedValueOnce({ response: second.response } as never);

    const { result, unmount } = renderHook(() => useBuildLog("acme", "cib_vis"));

    await act(async () => {
      await vi.advanceTimersByTimeAsync(20);
    });
    expect(result.current.phase).toBe("live");

    act(() => {
      first.log({ seq: 0, text: "first\n" });
      first.log({ seq: 1, text: "second\n" });
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(150);
    });
    expect(result.current.lines).toEqual(["first\n", "second\n"]);

    act(() => setDocumentHidden(true));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_000);
    });
    expect(first.isCancelled()).toBe(true);
    expect(result.current.phase).not.toBe("error");
    expect(result.current.error).toBeUndefined();
    expect(rawGet).toHaveBeenCalledTimes(1);

    act(() => setDocumentHidden(false));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(20);
    });
    expect(rawGet).toHaveBeenCalledTimes(2);
    expect(rawGet.mock.calls[1]?.[1]).toMatchObject({
      params: { query: { follow: true, after_seq: 1 } },
    });
    expect(result.current.phase).toBe("live");

    act(() => {
      second.log({ seq: 1, text: "second\n" });
      second.log({ seq: 2, text: "third\n" });
      second.end("built");
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(20);
    });
    expect(result.current.phase).toBe("ended");
    expect(result.current.lines).toEqual(["first\n", "second\n", "third\n"]);

    unmount();
  });

  it("pauses on offline and reconnects from lastSeq on online or dropped stream without duplicating lines", async () => {
    vi.useFakeTimers();
    vi.spyOn(Math, "random").mockReturnValue(0.5);
    const first = createSseStream();
    const second = createSseStream();
    const third = createSseStream();
    const rawGet = vi
      .spyOn(api.raw, "GET")
      .mockResolvedValueOnce({ response: first.response } as never)
      .mockResolvedValueOnce({ response: second.response } as never)
      .mockResolvedValueOnce({ response: third.response } as never);

    const { result, unmount } = renderHook(() => useBuildLog("acme", "cib_net"));

    await act(async () => {
      await vi.advanceTimersByTimeAsync(20);
    });
    act(() => first.log({ seq: 0, text: "a\n" }));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(150);
    });

    act(() => setNavigatorOnline(false));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10_000);
    });
    expect(first.isCancelled()).toBe(true);
    expect(result.current.phase).not.toBe("error");
    expect(rawGet).toHaveBeenCalledTimes(1);

    act(() => setNavigatorOnline(true));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(20);
    });
    expect(rawGet).toHaveBeenCalledTimes(2);
    expect(rawGet.mock.calls[1]?.[1]).toMatchObject({ params: { query: { after_seq: 0 } } });

    act(() => {
      second.log({ seq: 0, text: "a\n" });
      second.log({ seq: 1, text: "b\n" });
      second.close();
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(550);
    });
    expect(rawGet).toHaveBeenCalledTimes(3);
    expect(rawGet.mock.calls[2]?.[1]).toMatchObject({ params: { query: { after_seq: 1 } } });

    act(() => {
      third.log({ seq: 1, text: "b\n" });
      third.log({ seq: 2, text: "c\n" });
      third.end("succeeded");
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(20);
    });
    expect(result.current.phase).toBe("ended");
    expect(result.current.lines).toEqual(["a\n", "b\n", "c\n"]);

    unmount();
  });

  it("defers initial fetch while paused and resumes from lastSeq across paused toggles", async () => {
    vi.useFakeTimers();
    const first = createSseStream();
    const second = createSseStream();
    const rawGet = vi
      .spyOn(api.raw, "GET")
      .mockResolvedValueOnce({ response: first.response } as never)
      .mockResolvedValueOnce({ response: second.response } as never);

    const { result, rerender, unmount } = renderHook(
      ({ paused }: { paused: boolean }) => useBuildLog("acme", "cib_tab", { paused }),
      { initialProps: { paused: true } },
    );

    await act(async () => {
      await vi.advanceTimersByTimeAsync(5_000);
    });
    expect(rawGet).not.toHaveBeenCalled();
    expect(result.current.phase).toBe("loading");

    rerender({ paused: false });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(20);
    });
    expect(rawGet).toHaveBeenCalledTimes(1);
    expect(result.current.phase).toBe("live");

    act(() => first.log({ seq: 0, text: "live-0\n" }));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(150);
    });

    rerender({ paused: true });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(5_000);
    });
    expect(first.isCancelled()).toBe(true);
    expect(rawGet).toHaveBeenCalledTimes(1);
    expect(result.current.lines).toEqual(["live-0\n"]);

    rerender({ paused: false });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(20);
    });
    expect(rawGet).toHaveBeenCalledTimes(2);
    expect(rawGet.mock.calls[1]?.[1]).toMatchObject({ params: { query: { after_seq: 0 } } });

    act(() => {
      second.log({ seq: 1, text: "live-1\n" });
      second.end("succeeded");
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(20);
    });
    expect(result.current.phase).toBe("ended");

    rerender({ paused: true });
    rerender({ paused: false });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(500);
    });
    expect(rawGet).toHaveBeenCalledTimes(2);
    expect(result.current.lines).toEqual(["live-0\n", "live-1\n"]);

    unmount();
  });

  it("falls back cleanly to JSON pagination when SSE returns application/json or 406", async () => {
    const firstBatch = Array.from({ length: 64 }, (_, i) => ({ seq: i, text: `p0-${i}\n` }));
    vi.spyOn(api.raw, "GET").mockResolvedValueOnce({
      response: new Response(
        JSON.stringify({
          items: firstBatch,
          next_seq: 63,
          complete: false,
          truncated: false,
          status: "succeeded",
        }),
        { status: 200, headers: { "Content-Type": "application/json" } },
      ),
    } as never);
    const jsonGet = vi.spyOn(api.customImages, "getBuildLogs").mockResolvedValueOnce({
      items: [{ seq: 64, text: "p1-end\n" }],
      next_seq: 64,
      complete: true,
      truncated: false,
      status: "succeeded",
    });

    const { result, unmount } = renderHook(() => useBuildLog("acme", "cib_json"));
    await waitFor(() => expect(result.current.phase).toBe("ended"));
    expect(jsonGet).toHaveBeenCalledWith(
      expect.objectContaining({
        path: { build: "cib_json" },
        query: { after_seq: 63, limit: 64 },
      }),
    );
    expect(result.current.lines).toHaveLength(65);
    expect(result.current.lines[64]).toBe("p1-end\n");
    unmount();
    jsonGet.mockClear();

    vi.spyOn(api.raw, "GET").mockResolvedValueOnce({
      response: new Response(null, { status: 406 }),
    } as never);
    jsonGet.mockResolvedValueOnce({
      items: [{ seq: 0, text: "fallback-406\n" }],
      next_seq: 0,
      complete: true,
      truncated: false,
      status: "failed",
    });

    const second = renderHook(() => useBuildLog("acme", "cib_406"));
    await waitFor(() => expect(second.result.current.phase).toBe("ended"));
    expect(jsonGet).toHaveBeenCalledTimes(1);
    expect(second.result.current.status).toBe("failed");
    expect(second.result.current.lines).toEqual(["fallback-406\n"]);
    second.unmount();
  });

  it("backs off cleanly instead of tight-looping when JSON fallback sees an in-progress build", async () => {
    vi.useFakeTimers();
    vi.spyOn(Math, "random").mockReturnValue(0.5);
    const rawGet = vi
      .spyOn(api.raw, "GET")
      .mockResolvedValueOnce({
        response: new Response(
          JSON.stringify({
            items: [{ seq: 0, text: "step 0\n" }],
            next_seq: 0,
            complete: false,
            truncated: false,
            status: "building",
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        ),
      } as never)
      .mockResolvedValueOnce({
        response: new Response(
          JSON.stringify({
            items: [{ seq: 1, text: "step 1\n" }],
            next_seq: 1,
            complete: true,
            truncated: false,
            status: "succeeded",
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        ),
      } as never);

    const { result, unmount } = renderHook(() => useBuildLog("acme", "cib_json_live"));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(150);
    });
    expect(rawGet).toHaveBeenCalledTimes(1);
    expect(result.current.lines).toEqual(["step 0\n"]);
    expect(result.current.phase).toBe("reconnecting");

    await act(async () => {
      await vi.advanceTimersByTimeAsync(450);
    });
    expect(rawGet).toHaveBeenCalledTimes(2);
    expect(rawGet.mock.calls[1]?.[1]).toMatchObject({ params: { query: { after_seq: 0 } } });
    expect(result.current.phase).toBe("ended");
    expect(result.current.lines).toEqual(["step 0\n", "step 1\n"]);
    unmount();
  });

  it.each([
    [400, "INVALID_ARGUMENT"],
    [403, "PERMISSION_DENIED"],
    [404, "NOT_FOUND"],
  ])("stops immediately on permanent HTTP %i (%s) without retrying", async (status, code) => {
    const rawGet = vi.spyOn(api.raw, "GET").mockResolvedValue({
      response: new Response(JSON.stringify({ error: { code, message: "denied" } }), {
        status,
        headers: { "Content-Type": "application/json" },
      }),
    } as never);
    const jsonGet = vi.spyOn(api.customImages, "getBuildLogs");

    const { result } = renderHook(() => useBuildLog("acme", `cib_${status}`));
    await waitFor(() => expect(result.current.phase).toBe("error"));
    expect(result.current.error).toBeInstanceOf(OpenGentApiError);
    expect((result.current.error as OpenGentApiError).status).toBe(status);
    expect(rawGet).toHaveBeenCalledTimes(1);
    expect(jsonGet).not.toHaveBeenCalled();
  });

  it("retries HTTP 401 via api.session.send and resumes cleanly when session refresh succeeds", async () => {
    let unauthorizedCancelled = false;
    const unauthorizedBody = new ReadableStream<Uint8Array>({
      start(c) {
        c.enqueue(
          new TextEncoder().encode(
            JSON.stringify({ error: { code: "UNAUTHENTICATED", message: "expired" } }),
          ),
        );
      },
      cancel() {
        unauthorizedCancelled = true;
      },
    });
    const refreshedStream = createSseStream();
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
      new Response(unauthorizedBody, {
        status: 401,
        headers: { "Content-Type": "application/json" },
      }),
    );
    const sessionSendSpy = vi
      .spyOn(api.session, "send")
      .mockResolvedValueOnce(refreshedStream.response);

    const { result, unmount } = renderHook(() => useBuildLog("acme", "cib_401_ok"));

    await waitFor(() => expect(result.current.phase).toBe("live"));
    expect(fetchSpy).toHaveBeenCalledTimes(1);
    expect(sessionSendSpy).toHaveBeenCalledTimes(1);
    expect(unauthorizedCancelled).toBe(true);
    const retriedReq = sessionSendSpy.mock.calls[0]?.[0];
    expect(retriedReq).toBeInstanceOf(Request);
    expect(retriedReq?.url).toContain("/custom-image-builds/cib_401_ok/logs");
    expect(retriedReq?.url).toContain("follow=true");
    expect(retriedReq?.url).toContain("after_seq=-1");

    act(() => {
      refreshedStream.log({ seq: 0, text: "refreshed\n" });
      refreshedStream.end("succeeded");
    });

    await waitFor(() => expect(result.current.phase).toBe("ended"));
    expect(result.current.lines).toEqual(["refreshed\n"]);
    expect(result.current.error).toBeUndefined();
    expect(fetchSpy).toHaveBeenCalledTimes(1);
    expect(sessionSendSpy).toHaveBeenCalledTimes(1);
    unmount();
  });

  it("terminates without retrying when HTTP 401 persists after api.session.send", async () => {
    vi.useFakeTimers();
    const make401 = () =>
      new Response(JSON.stringify({ error: { code: "UNAUTHENTICATED", message: "expired" } }), {
        status: 401,
        headers: { "Content-Type": "application/json" },
      });
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockResolvedValue(make401());
    const sessionSendSpy = vi.spyOn(api.session, "send").mockResolvedValue(make401());

    const { result, unmount } = renderHook(() => useBuildLog("acme", "cib_401_fail"));

    await act(async () => {
      await vi.advanceTimersByTimeAsync(50);
    });
    expect(result.current.phase).toBe("error");
    expect(result.current.error).toBeInstanceOf(OpenGentApiError);
    expect((result.current.error as OpenGentApiError).status).toBe(401);
    expect(fetchSpy).toHaveBeenCalledTimes(1);
    expect(sessionSendSpy).toHaveBeenCalledTimes(1);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_000);
    });
    expect(result.current.phase).toBe("error");
    expect(fetchSpy).toHaveBeenCalledTimes(1);
    expect(sessionSendSpy).toHaveBeenCalledTimes(1);
    unmount();
  });

  it("backs off exponentially on HTTP 429 and recovers cleanly once accepted", async () => {
    vi.useFakeTimers();
    vi.spyOn(Math, "random").mockReturnValue(0.5);
    const make429 = () =>
      new Response(JSON.stringify({ error: { code: "RATE_LIMITED", message: "slow down" } }), {
        status: 429,
        headers: { "Content-Type": "application/json" },
      });
    const recoveredStream = createSseStream();
    const fetchSpy = vi
      .spyOn(globalThis, "fetch")
      .mockResolvedValueOnce(make429())
      .mockResolvedValueOnce(make429())
      .mockResolvedValueOnce(make429())
      .mockResolvedValueOnce(recoveredStream.response);
    const sessionSendSpy = vi.spyOn(api.session, "send");

    const { result, unmount } = renderHook(() => useBuildLog("acme", "cib_429"));

    await act(async () => {
      await vi.advanceTimersByTimeAsync(50);
    });
    expect(fetchSpy).toHaveBeenCalledTimes(1);
    expect(result.current.phase).toBe("reconnecting");

    await act(async () => {
      await vi.advanceTimersByTimeAsync(400);
    });
    expect(fetchSpy).toHaveBeenCalledTimes(1);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(100);
    });
    expect(fetchSpy).toHaveBeenCalledTimes(2);
    expect(result.current.phase).toBe("reconnecting");

    await act(async () => {
      await vi.advanceTimersByTimeAsync(900);
    });
    expect(fetchSpy).toHaveBeenCalledTimes(2);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(100);
    });
    expect(fetchSpy).toHaveBeenCalledTimes(3);
    expect(result.current.phase).toBe("reconnecting");

    await act(async () => {
      await vi.advanceTimersByTimeAsync(1_900);
    });
    expect(fetchSpy).toHaveBeenCalledTimes(3);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(100);
    });
    expect(fetchSpy).toHaveBeenCalledTimes(4);
    expect(result.current.phase).toBe("live");
    expect(sessionSendSpy).not.toHaveBeenCalled();

    act(() => {
      recoveredStream.log({ seq: 0, text: "recovered-429\n" });
      recoveredStream.end("succeeded");
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(20);
    });
    expect(result.current.phase).toBe("ended");
    expect(result.current.lines).toEqual(["recovered-429\n"]);
    expect(result.current.error).toBeUndefined();
    expect(fetchSpy).toHaveBeenCalledTimes(4);
    unmount();
  });

  it.each([
    [500, "INTERNAL"],
    [503, "UNAVAILABLE"],
  ])(
    "reconnects from lastSeq with backoff on HTTP %i (%s) and recovers cleanly",
    async (status, code) => {
      vi.useFakeTimers();
      vi.spyOn(Math, "random").mockReturnValue(0.5);
      const makeServerErr = () =>
        new Response(JSON.stringify({ error: { code, message: "temporary failure" } }), {
          status,
          headers: { "Content-Type": "application/json" },
        });
      const initialStream = createSseStream();
      const recoveredStream = createSseStream();
      const requestedUrls: string[] = [];
      const responses = [
        initialStream.response,
        makeServerErr(),
        makeServerErr(),
        recoveredStream.response,
      ];
      let attempt = 0;
      const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
        const url = input instanceof Request ? input.url : String(input);
        requestedUrls.push(url);
        return responses[attempt++]!;
      });

      const { result, unmount } = renderHook(() => useBuildLog("acme", `cib_${status}`));

      await act(async () => {
        await vi.advanceTimersByTimeAsync(20);
      });
      expect(fetchSpy).toHaveBeenCalledTimes(1);
      expect(result.current.phase).toBe("live");

      act(() => {
        initialStream.log({ seq: 0, text: "before-outage\n" });
        initialStream.close();
      });
      await act(async () => {
        await vi.advanceTimersByTimeAsync(50);
      });
      expect(result.current.lines).toEqual(["before-outage\n"]);
      expect(result.current.phase).toBe("reconnecting");

      await act(async () => {
        await vi.advanceTimersByTimeAsync(400);
      });
      expect(fetchSpy).toHaveBeenCalledTimes(1);

      await act(async () => {
        await vi.advanceTimersByTimeAsync(100);
      });
      expect(fetchSpy).toHaveBeenCalledTimes(2);
      expect(requestedUrls[1]).toContain("after_seq=0");
      expect(result.current.phase).toBe("reconnecting");
      expect(result.current.error).toBeUndefined();

      await act(async () => {
        await vi.advanceTimersByTimeAsync(900);
      });
      expect(fetchSpy).toHaveBeenCalledTimes(2);

      await act(async () => {
        await vi.advanceTimersByTimeAsync(100);
      });
      expect(fetchSpy).toHaveBeenCalledTimes(3);
      expect(requestedUrls[2]).toContain("after_seq=0");
      expect(result.current.phase).toBe("reconnecting");

      await act(async () => {
        await vi.advanceTimersByTimeAsync(1_900);
      });
      expect(fetchSpy).toHaveBeenCalledTimes(3);

      await act(async () => {
        await vi.advanceTimersByTimeAsync(100);
      });
      expect(fetchSpy).toHaveBeenCalledTimes(4);
      expect(requestedUrls[3]).toContain("after_seq=0");
      expect(result.current.phase).toBe("live");

      act(() => {
        recoveredStream.log({ seq: 0, text: "before-outage\n" });
        recoveredStream.log({ seq: 1, text: "after-outage\n" });
        recoveredStream.end("succeeded");
      });
      await act(async () => {
        await vi.advanceTimersByTimeAsync(20);
      });
      expect(result.current.phase).toBe("ended");
      expect(result.current.lines).toEqual(["before-outage\n", "after-outage\n"]);
      expect(result.current.error).toBeUndefined();
      expect(fetchSpy).toHaveBeenCalledTimes(4);
      unmount();
    },
  );

  it("aborts the active stream, cancels readers, and removes environment listeners on unmount", async () => {
    const stream = createSseStream();
    let capturedSignal: AbortSignal | undefined;
    vi.spyOn(api.raw, "GET").mockImplementation(async (_url, opts) => {
      capturedSignal = (opts as { signal?: AbortSignal } | undefined)?.signal;
      return { response: stream.response } as never;
    });
    const addDocSpy = vi.spyOn(document, "addEventListener");
    const removeDocSpy = vi.spyOn(document, "removeEventListener");

    const { result, unmount } = renderHook(() => useBuildLog("acme", "cib_unmount"));
    await waitFor(() => expect(result.current.phase).toBe("live"));
    expect(capturedSignal?.aborted).toBe(false);

    unmount();
    expect(capturedSignal?.aborted).toBe(true);
    await waitFor(() => expect(stream.isCancelled()).toBe(true));

    const visAdds = addDocSpy.mock.calls.filter(([t]) => t === "visibilitychange").length;
    const visRemoves = removeDocSpy.mock.calls.filter(([t]) => t === "visibilitychange").length;
    expect(visRemoves).toBeGreaterThanOrEqual(visAdds);
  });
});
