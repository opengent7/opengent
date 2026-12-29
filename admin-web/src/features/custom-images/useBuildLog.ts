import { OpenGentApiError, parseSSE } from "@opengent/sdk";
import { useEffect, useReducer, useState } from "react";

import { api } from "~/api/client";
import {
  appendLogChunks,
  EMPTY_LOG_BUFFER,
  type LogChunk,
  type LogOffsetToken,
} from "~/features/custom-images/logBuffer";

export type { LogChunk } from "~/features/custom-images/logBuffer";

export type LogPhase = "loading" | "live" | "reconnecting" | "ended" | "error";

export type BuildLogState = {
  chunks: readonly LogChunk[];
  lines: readonly string[];
  totalBytes?: number;
  chainKey?: LogOffsetToken;
  evictedTrailingHighSurrogate?: boolean;
  hasText: boolean;
  phase: LogPhase;
  truncated: boolean;
  status?: string;
  error?: unknown;
};

export type UseBuildLogOptions = {
  paused?: boolean;
};

type Action =
  | { type: "append"; chunks: LogChunk[] }
  | { type: "phase"; phase: LogPhase }
  | { type: "end"; chunks?: LogChunk[]; status?: string; truncated: boolean }
  | { type: "error"; error: unknown }
  | { type: "reset" };

type PauseSignal = {
  isPaused: () => boolean;
  setPaused: (paused: boolean) => void;
  subscribe: (listener: () => void) => () => void;
};

type BuildLogJsonPage = {
  items: LogChunk[];
  complete: boolean;
  truncated: boolean;
  status?: string;
};

const INITIAL: BuildLogState = {
  chunks: EMPTY_LOG_BUFFER.chunks,
  lines: EMPTY_LOG_BUFFER.lines,
  totalBytes: EMPTY_LOG_BUFFER.totalBytes,
  chainKey: EMPTY_LOG_BUFFER.chainKey,
  evictedTrailingHighSurrogate: EMPTY_LOG_BUFFER.evictedTrailingHighSurrogate,
  hasText: false,
  phase: "loading",
  truncated: false,
};

const PAGE_LIMIT = 64;
const CATCHUP_FLUSH_MS = 100;
const SSE_BATCH_MS = 120;
const SSE_BURST_LIMIT = 512;
const MIN_RETRY_MS = 500;
const MAX_RETRY_MS = 15_000;
const STABLE_STREAM_MS = 5_000;

function createPauseSignal(initialPaused: boolean): PauseSignal {
  let paused = initialPaused;
  const listeners = new Set<() => void>();
  return {
    isPaused: () => paused,
    setPaused(next: boolean) {
      if (paused === next) return;
      paused = next;
      for (const listener of listeners) listener();
    },
    subscribe(listener: () => void) {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
  };
}

function reducer(state: BuildLogState, action: Action): BuildLogState {
  switch (action.type) {
    case "append": {
      const next = appendLogChunks(state, action.chunks);
      if (next === state) return state;
      return {
        ...state,
        chunks: next.chunks,
        lines: next.lines,
        totalBytes: next.totalBytes,
        chainKey: next.chainKey,
        evictedTrailingHighSurrogate: next.evictedTrailingHighSurrogate,
        hasText: next.lines.length > 0,
        truncated: next.truncated,
      };
    }
    case "phase":
      return state.phase === action.phase ? state : { ...state, phase: action.phase };
    case "end": {
      const next = action.chunks?.length ? appendLogChunks(state, action.chunks) : state;
      return {
        ...state,
        chunks: next.chunks,
        lines: next.lines,
        totalBytes: next.totalBytes,
        chainKey: next.chainKey,
        evictedTrailingHighSurrogate: next.evictedTrailingHighSurrogate,
        hasText: next.lines.length > 0,
        phase: "ended",
        status: action.status ?? state.status,
        truncated: action.truncated || next.truncated,
      };
    }
    case "error":
      return { ...state, phase: "error", error: action.error };
    case "reset":
      return INITIAL;
  }
}

function isStreamPaused(pauseSignal: PauseSignal): boolean {
  if (pauseSignal.isPaused()) return true;
  if (typeof document !== "undefined" && document.hidden) return true;
  if (typeof navigator !== "undefined" && navigator.onLine === false) return true;
  return false;
}

function subscribePauseEnvironment(pauseSignal: PauseSignal, onChange: () => void): () => void {
  const unsubSignal = pauseSignal.subscribe(onChange);
  if (typeof document !== "undefined") {
    document.addEventListener("visibilitychange", onChange);
  }
  if (typeof window !== "undefined") {
    window.addEventListener("offline", onChange);
    window.addEventListener("online", onChange);
  }
  return () => {
    unsubSignal();
    if (typeof document !== "undefined") {
      document.removeEventListener("visibilitychange", onChange);
    }
    if (typeof window !== "undefined") {
      window.removeEventListener("offline", onChange);
      window.removeEventListener("online", onChange);
    }
  };
}

function waitUntilActive(signal: AbortSignal, pauseSignal: PauseSignal): Promise<void> {
  if (signal.aborted || !isStreamPaused(pauseSignal)) return Promise.resolve();
  return new Promise((resolve) => {
    let unsubEnv = () => {};
    const done = () => {
      signal.removeEventListener("abort", done);
      unsubEnv();
      resolve();
    };
    const onChange = () => {
      if (!isStreamPaused(pauseSignal)) done();
    };
    signal.addEventListener("abort", done, { once: true });
    unsubEnv = subscribePauseEnvironment(pauseSignal, onChange);
    if (!isStreamPaused(pauseSignal)) done();
  });
}

function pauseBeforeReconnect(
  ms: number,
  signal: AbortSignal,
  pauseSignal: PauseSignal,
): Promise<boolean> {
  if (signal.aborted) return Promise.resolve(false);
  if (isStreamPaused(pauseSignal)) {
    return waitUntilActive(signal, pauseSignal).then(() => true);
  }
  return new Promise((resolve) => {
    let timer: ReturnType<typeof setTimeout> | null = null;
    let paused = false;
    let unsubEnv = () => {};

    const cleanup = () => {
      if (timer !== null) {
        clearTimeout(timer);
        timer = null;
      }
      signal.removeEventListener("abort", onAbort);
      unsubEnv();
    };

    const finish = (resumedFromPause: boolean) => {
      cleanup();
      resolve(resumedFromPause);
    };

    const onAbort = () => finish(false);

    const onEnvChange = () => {
      if (isStreamPaused(pauseSignal)) {
        paused = true;
        if (timer !== null) {
          clearTimeout(timer);
          timer = null;
        }
        return;
      }
      if (paused) finish(true);
    };

    signal.addEventListener("abort", onAbort, { once: true });
    unsubEnv = subscribePauseEnvironment(pauseSignal, onEnvChange);

    timer = setTimeout(() => {
      timer = null;
      if (isStreamPaused(pauseSignal)) {
        paused = true;
        return;
      }
      finish(false);
    }, ms);
  });
}

function abortableStream(
  body: ReadableStream<Uint8Array>,
  signal: AbortSignal,
): ReadableStream<Uint8Array> {
  const reader = body.getReader();
  const onAbort = () => {
    void reader.cancel().catch(() => undefined);
  };
  const detach = () => {
    signal.removeEventListener("abort", onAbort);
  };
  signal.addEventListener("abort", onAbort, { once: true });
  return new ReadableStream<Uint8Array>({
    async pull(controller) {
      if (signal.aborted) {
        detach();
        void reader.cancel().catch(() => undefined);
        controller.close();
        return;
      }
      try {
        const { value, done } = await reader.read();
        if (done || signal.aborted) {
          detach();
          if (!done) void reader.cancel().catch(() => undefined);
          controller.close();
          return;
        }
        controller.enqueue(value);
      } catch (err) {
        detach();
        if (signal.aborted) controller.close();
        else controller.error(err);
      }
    },
    cancel() {
      detach();
      return reader.cancel().catch(() => undefined);
    },
  });
}

function jitterDelay(delayMs: number): number {
  return Math.round(delayMs * (0.8 + Math.random() * 0.4));
}

function permanent(err: unknown): boolean {
  return (
    err instanceof OpenGentApiError && err.status >= 400 && err.status < 500 && err.status !== 429
  );
}

function isBuildLogJsonPage(value: unknown): value is BuildLogJsonPage {
  return (
    value !== null &&
    typeof value === "object" &&
    Array.isArray((value as { items?: unknown }).items) &&
    typeof (value as { complete?: unknown }).complete === "boolean"
  );
}

function startBuildLogStream(
  tenant: string,
  buildId: string,
  dispatch: (action: Action) => void,
  pauseSignal: PauseSignal,
): () => void {
  const ctrl = new AbortController();
  const { signal } = ctrl;
  let after = -1;
  let pending: LogChunk[] = [];
  let flushTimer: ReturnType<typeof setTimeout> | null = null;

  const takePending = (): LogChunk[] => {
    if (flushTimer !== null) {
      clearTimeout(flushTimer);
      flushTimer = null;
    }
    if (pending.length === 0) return [];
    const batch = pending;
    pending = [];
    return batch;
  };

  const flush = () => {
    if (signal.aborted) {
      takePending();
      return;
    }
    const batch = takePending();
    if (batch.length > 0) dispatch({ type: "append", chunks: batch });
  };

  const appendCatchup = (chunks: LogChunk[]) => {
    if (chunks.length === 0) return;
    for (const c of chunks) {
      if (c.seq > after) after = c.seq;
      pending.push(c);
    }
    if (pending.length >= SSE_BURST_LIMIT) {
      flush();
    } else if (flushTimer === null) {
      flushTimer = setTimeout(flush, CATCHUP_FLUSH_MS);
    }
  };

  const appendBatched = (chunk: LogChunk) => {
    if (chunk.seq > after) after = chunk.seq;
    pending.push(chunk);
    if (pending.length >= SSE_BURST_LIMIT) {
      flush();
    } else if (flushTimer === null) {
      flushTimer = setTimeout(flush, SSE_BATCH_MS);
    }
  };

  const fetchStreamOnce = async (req: Request): Promise<Response> => {
    const spare = req.clone();
    const decorated = api.session.decorate(req, tenant);
    const res = await globalThis.fetch(decorated);
    if (res.status === 401) {
      void res.body?.cancel().catch(() => undefined);
      return api.session.send(spare);
    }
    return res;
  };

  const drainJsonPages = async (
    attemptSignal: AbortSignal,
    firstPage?: BuildLogJsonPage,
  ): Promise<boolean> => {
    let page = firstPage;
    for (;;) {
      if (!page) {
        page = await api.customImages.getBuildLogs({
          headers: { "X-OpenGent-Tenant": tenant },
          path: { build: buildId },
          query: { after_seq: after, limit: PAGE_LIMIT },
          signal: attemptSignal,
        });
      }
      if (attemptSignal.aborted) return false;
      appendCatchup(page.items);
      if (page.complete) {
        dispatch({
          type: "end",
          chunks: takePending(),
          status: page.status,
          truncated: page.truncated === true,
        });
        return true;
      }
      if (page.items.length < PAGE_LIMIT) {
        flush();
        return false;
      }
      page = undefined;
    }
  };

  dispatch({ type: "reset" });

  const run = async () => {
    let delay = MIN_RETRY_MS;
    let hasOpened = false;

    while (!signal.aborted) {
      if (isStreamPaused(pauseSignal)) {
        if (hasOpened) {
          dispatch({ type: "phase", phase: "reconnecting" });
        }
        await waitUntilActive(signal, pauseSignal);
        if (signal.aborted) return;
        delay = MIN_RETRY_MS;
        continue;
      }

      const attemptCtrl = new AbortController();
      let pausedThisAttempt = false;
      const forwardAbort = () => attemptCtrl.abort();
      const onPauseCheck = () => {
        if (isStreamPaused(pauseSignal)) {
          pausedThisAttempt = true;
          attemptCtrl.abort();
        }
      };
      signal.addEventListener("abort", forwardAbort, { once: true });
      const unsubPause = subscribePauseEnvironment(pauseSignal, onPauseCheck);

      try {
        if (isStreamPaused(pauseSignal)) {
          pausedThisAttempt = true;
          attemptCtrl.abort();
          continue;
        }
        const { response } = await api.raw.GET("/custom-image-builds/{build}/logs", {
          params: {
            path: { build: buildId },
            query: { follow: true, after_seq: after },
            header: { "X-OpenGent-Tenant": tenant },
          },
          headers: { Accept: "text/event-stream" },
          parseAs: "stream",
          fetch: fetchStreamOnce,
          signal: attemptCtrl.signal,
        });
        if (attemptCtrl.signal.aborted) {
          void response.body?.cancel().catch(() => undefined);
        } else if (response.status === 406) {
          void response.body?.cancel().catch(() => undefined);
          hasOpened = true;
          const prevAfter = after;
          const completed = await drainJsonPages(attemptCtrl.signal);
          if (completed || signal.aborted) return;
          if (after > prevAfter) delay = MIN_RETRY_MS;
        } else if (!response.ok || !response.body) {
          throw await OpenGentApiError.fromResponse(response);
        } else {
          const contentType = response.headers.get("content-type")?.toLowerCase() ?? "";
          if (contentType.includes("application/json")) {
            const parsed: unknown = await response.json();
            if (!attemptCtrl.signal.aborted) {
              if (!isBuildLogJsonPage(parsed)) {
                throw new Error("Unexpected build log JSON payload");
              }
              hasOpened = true;
              const prevAfter = after;
              const completed = await drainJsonPages(attemptCtrl.signal, parsed);
              if (completed || signal.aborted) return;
              if (after > prevAfter) delay = MIN_RETRY_MS;
            }
          } else if (contentType && !contentType.includes("text/event-stream")) {
            await response.body.cancel().catch(() => undefined);
            throw new Error(`Unexpected build log content-type: ${contentType}`);
          } else {
            hasOpened = true;
            const openedAt = Date.now();
            let receivedChunk = false;
            dispatch({ type: "phase", phase: "live" });
            const stream = abortableStream(response.body, attemptCtrl.signal);
            for await (const e of parseSSE(stream)) {
              if (attemptCtrl.signal.aborted) break;
              if (e.type === "log") {
                receivedChunk = true;
                delay = MIN_RETRY_MS;
                appendBatched({ seq: Number(e.data.seq), text: String(e.data.text ?? "") });
              } else if (e.type === "end") {
                dispatch({
                  type: "end",
                  chunks: takePending(),
                  status: typeof e.data.status === "string" ? e.data.status : undefined,
                  truncated: e.data.truncated === true,
                });
                return;
              }
            }
            flush();
            if (receivedChunk || Date.now() - openedAt >= STABLE_STREAM_MS) {
              delay = MIN_RETRY_MS;
            }
          }
        }
      } catch (err) {
        flush();
        if (signal.aborted) return;
        if (!pausedThisAttempt && permanent(err)) throw err;
      } finally {
        signal.removeEventListener("abort", forwardAbort);
        unsubPause();
        attemptCtrl.abort();
      }

      if (signal.aborted) return;
      if (pausedThisAttempt || isStreamPaused(pauseSignal)) {
        delay = MIN_RETRY_MS;
        continue;
      }
      dispatch({ type: "phase", phase: "reconnecting" });
      const resumedFromPause = await pauseBeforeReconnect(jitterDelay(delay), signal, pauseSignal);
      if (signal.aborted) return;
      delay = resumedFromPause ? MIN_RETRY_MS : Math.min(MAX_RETRY_MS, delay * 2);
    }
  };

  run().catch((error: unknown) => {
    if (!signal.aborted) dispatch({ type: "error", error });
  });
  return () => {
    if (flushTimer !== null) {
      clearTimeout(flushTimer);
      flushTimer = null;
    }
    ctrl.abort();
  };
}

export function useBuildLog(
  tenant: string,
  buildId: string,
  options?: UseBuildLogOptions,
): BuildLogState {
  const paused = options?.paused ?? false;
  const [state, dispatch] = useReducer(reducer, INITIAL);
  const [pauseSignal] = useState(() => createPauseSignal(paused));

  useEffect(() => {
    pauseSignal.setPaused(paused);
  }, [pauseSignal, paused]);

  useEffect(
    () => startBuildLogStream(tenant, buildId, dispatch, pauseSignal),
    [tenant, buildId, pauseSignal],
  );

  return state;
}
