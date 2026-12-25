import { OpenGentApiError, parseSSE } from "@opengent/sdk";
import { useEffect, useReducer } from "react";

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

type Action =
  | { type: "append"; chunks: LogChunk[] }
  | { type: "phase"; phase: LogPhase }
  | { type: "end"; chunks?: LogChunk[]; status?: string; truncated: boolean }
  | { type: "error"; error: unknown }
  | { type: "reset" };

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

function isPausedEnvironment(): boolean {
  if (typeof document !== "undefined" && document.hidden) return true;
  if (typeof navigator !== "undefined" && navigator.onLine === false) return true;
  return false;
}

function waitUntilActive(signal: AbortSignal): Promise<void> {
  if (signal.aborted || !isPausedEnvironment()) return Promise.resolve();
  return new Promise((resolve) => {
    const done = () => {
      signal.removeEventListener("abort", done);
      if (typeof document !== "undefined") {
        document.removeEventListener("visibilitychange", onChange);
      }
      if (typeof window !== "undefined") {
        window.removeEventListener("online", onChange);
      }
      resolve();
    };
    const onChange = () => {
      if (!isPausedEnvironment()) done();
    };
    signal.addEventListener("abort", done, { once: true });
    if (typeof document !== "undefined") {
      document.addEventListener("visibilitychange", onChange);
    }
    if (typeof window !== "undefined") {
      window.addEventListener("online", onChange);
    }
    if (!isPausedEnvironment()) done();
  });
}

function pauseBeforeReconnect(ms: number, signal: AbortSignal): Promise<boolean> {
  if (signal.aborted) return Promise.resolve(false);
  if (isPausedEnvironment()) {
    return waitUntilActive(signal).then(() => true);
  }
  return new Promise((resolve) => {
    let timer: ReturnType<typeof setTimeout> | null = null;
    let paused = false;

    const cleanup = () => {
      if (timer !== null) {
        clearTimeout(timer);
        timer = null;
      }
      signal.removeEventListener("abort", onAbort);
      if (typeof document !== "undefined") {
        document.removeEventListener("visibilitychange", onEnvChange);
      }
      if (typeof window !== "undefined") {
        window.removeEventListener("offline", onEnvChange);
        window.removeEventListener("online", onEnvChange);
      }
    };

    const finish = (resumedFromPause: boolean) => {
      cleanup();
      resolve(resumedFromPause);
    };

    const onAbort = () => finish(false);

    const onEnvChange = () => {
      if (isPausedEnvironment()) {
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
    if (typeof document !== "undefined") {
      document.addEventListener("visibilitychange", onEnvChange);
    }
    if (typeof window !== "undefined") {
      window.addEventListener("offline", onEnvChange);
      window.addEventListener("online", onEnvChange);
    }

    timer = setTimeout(() => {
      timer = null;
      if (isPausedEnvironment()) {
        paused = true;
        return;
      }
      finish(false);
    }, ms);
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

function startBuildLogStream(
  tenant: string,
  buildId: string,
  dispatch: (action: Action) => void,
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
    const batch = takePending();
    if (batch.length > 0) dispatch({ type: "append", chunks: batch });
  };

  const appendCatchup = (chunks: LogChunk[]) => {
    if (chunks.length === 0) return;
    for (const c of chunks) {
      if (c.seq > after) after = c.seq;
      pending.push(c);
    }
    if (flushTimer === null) {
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

  dispatch({ type: "reset" });

  /* oxlint-disable no-await-in-loop */
  const run = async () => {
    for (;;) {
      const page = await api.customImages.getBuildLogs({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { build: buildId },
        query: { after_seq: after, limit: PAGE_LIMIT },
        signal,
      });
      appendCatchup(page.items);
      if (page.complete) {
        dispatch({
          type: "end",
          chunks: takePending(),
          status: page.status,
          truncated: page.truncated,
        });
        return;
      }
      if (page.items.length < PAGE_LIMIT) {
        flush();
        break;
      }
    }

    let delay = MIN_RETRY_MS;
    while (!signal.aborted) {
      if (isPausedEnvironment()) {
        dispatch({ type: "phase", phase: "reconnecting" });
        await waitUntilActive(signal);
        if (signal.aborted) return;
        delay = MIN_RETRY_MS;
      }
      try {
        const { response } = await api.raw.GET("/custom-image-builds/{build}/logs", {
          params: {
            path: { build: buildId },
            query: { follow: true, after_seq: after },
            header: { "X-OpenGent-Tenant": tenant },
          },
          headers: { Accept: "text/event-stream" },
          parseAs: "stream",
          fetch: fetchStreamOnce,
          signal,
        });
        if (!response.ok || !response.body) {
          throw await OpenGentApiError.fromResponse(response);
        }
        const contentType = response.headers.get("content-type")?.toLowerCase() ?? "";
        if (contentType && !contentType.includes("text/event-stream")) {
          await response.body.cancel().catch(() => {});
          throw new Error(`Unexpected build log content-type: ${contentType}`);
        }
        const openedAt = Date.now();
        let receivedChunk = false;
        dispatch({ type: "phase", phase: "live" });
        try {
          for await (const e of parseSSE(response.body)) {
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
        } finally {
          if (signal.aborted) {
            void response.body.cancel().catch(() => {});
          }
        }
      } catch (err) {
        flush();
        if (signal.aborted) return;
        if (permanent(err)) throw err;
      }
      if (signal.aborted) return;
      dispatch({ type: "phase", phase: "reconnecting" });
      const resumedFromPause = await pauseBeforeReconnect(jitterDelay(delay), signal);
      if (signal.aborted) return;
      delay = resumedFromPause ? MIN_RETRY_MS : Math.min(MAX_RETRY_MS, delay * 2);
    }
  };
  /* oxlint-enable no-await-in-loop */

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

export function useBuildLog(tenant: string, buildId: string): BuildLogState {
  const [state, dispatch] = useReducer(reducer, INITIAL);

  useEffect(() => startBuildLogStream(tenant, buildId, dispatch), [tenant, buildId]);

  return state;
}
