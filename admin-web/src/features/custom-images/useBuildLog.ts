import { OpenGentApiError, parseSSE } from "@opengent/sdk";
import { useEffect, useReducer } from "react";

import { api } from "~/api/client";

export type LogChunk = { seq: number; text: string };

export type LogPhase = "loading" | "live" | "reconnecting" | "ended" | "error";

export type BuildLogState = {
  chunks: LogChunk[];
  phase: LogPhase;
  truncated: boolean;
  status?: string;
  error?: unknown;
};

type Action =
  | { type: "append"; chunks: LogChunk[] }
  | { type: "phase"; phase: LogPhase }
  | { type: "end"; status?: string; truncated: boolean }
  | { type: "error"; error: unknown }
  | { type: "reset" };

const INITIAL: BuildLogState = { chunks: [], phase: "loading", truncated: false };
const MAX_LOG_CHUNKS = 5_000;
const SSE_BATCH_MS = 50;

function reducer(state: BuildLogState, action: Action): BuildLogState {
  switch (action.type) {
    case "append": {
      const last = state.chunks.at(-1)?.seq ?? -1;
      const fresh = action.chunks.filter((c) => c.seq > last).toSorted((a, b) => a.seq - b.seq);
      if (fresh.length === 0) return state;
      const merged = [...state.chunks, ...fresh];
      if (merged.length > MAX_LOG_CHUNKS) {
        return {
          ...state,
          chunks: merged.slice(merged.length - MAX_LOG_CHUNKS),
          truncated: true,
        };
      }
      return { ...state, chunks: merged };
    }
    case "phase":
      return state.phase === action.phase ? state : { ...state, phase: action.phase };
    case "end":
      return {
        ...state,
        phase: "ended",
        status: action.status ?? state.status,
        truncated: action.truncated || state.truncated,
      };
    case "error":
      return { ...state, phase: "error", error: action.error };
    case "reset":
      return INITIAL;
  }
}

const PAGE_LIMIT = 64;
const MIN_RETRY_MS = 500;
const MAX_RETRY_MS = 15_000;

function pause(ms: number, signal: AbortSignal): Promise<void> {
  if (signal.aborted) return Promise.resolve();
  return new Promise((resolve) => {
    const onAbort = () => {
      clearTimeout(timer);
      resolve();
    };
    const timer = setTimeout(() => {
      signal.removeEventListener("abort", onAbort);
      resolve();
    }, ms);
    signal.addEventListener("abort", onAbort, { once: true });
  });
}

function permanent(err: unknown): boolean {
  return (
    err instanceof OpenGentApiError && err.status >= 400 && err.status < 500 && err.status !== 429
  );
}

export function useBuildLog(tenant: string, buildId: string): BuildLogState {
  const [state, dispatch] = useReducer(reducer, INITIAL);

  useEffect(() => {
    const ctrl = new AbortController();
    const { signal } = ctrl;
    let after = -1;
    let pending: LogChunk[] = [];
    let flushTimer: ReturnType<typeof setTimeout> | null = null;

    const flush = () => {
      if (flushTimer !== null) {
        clearTimeout(flushTimer);
        flushTimer = null;
      }
      if (pending.length === 0) return;
      const batch = pending;
      pending = [];
      dispatch({ type: "append", chunks: batch });
    };

    const appendImmediate = (chunks: LogChunk[]) => {
      if (chunks.length === 0) return;
      for (const c of chunks) {
        if (c.seq > after) after = c.seq;
      }
      dispatch({ type: "append", chunks });
    };

    const appendBatched = (chunk: LogChunk) => {
      if (chunk.seq > after) after = chunk.seq;
      pending.push(chunk);
      if (pending.length >= PAGE_LIMIT) {
        flush();
      } else if (flushTimer === null) {
        flushTimer = setTimeout(flush, SSE_BATCH_MS);
      }
    };

    dispatch({ type: "reset" });

    // 分页读取、SSE 与断线重连都必须按顺序进行。
    /* oxlint-disable no-await-in-loop */
    const run = async () => {
      for (;;) {
        const page = await api.customImages.getBuildLogs({
          headers: { "X-OpenGent-Tenant": tenant },
          path: { build: buildId },
          query: { after_seq: after, limit: PAGE_LIMIT },
          signal,
        });
        appendImmediate(page.items);
        if (page.complete) {
          dispatch({ type: "end", status: page.status, truncated: page.truncated });
          return;
        }
        if (page.items.length < PAGE_LIMIT) break;
      }

      let delay = MIN_RETRY_MS;
      while (!signal.aborted) {
        try {
          const { response } = await api.raw.GET("/custom-image-builds/{build}/logs", {
            params: {
              path: { build: buildId },
              query: { follow: true, after_seq: after },
              header: { "X-OpenGent-Tenant": tenant },
            },
            headers: { Accept: "text/event-stream" },
            parseAs: "stream",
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
          dispatch({ type: "phase", phase: "live" });
          delay = MIN_RETRY_MS;
          try {
            for await (const e of parseSSE(response.body)) {
              if (e.type === "log") {
                appendBatched({ seq: Number(e.data.seq), text: String(e.data.text ?? "") });
              } else if (e.type === "end") {
                flush();
                dispatch({
                  type: "end",
                  status: typeof e.data.status === "string" ? e.data.status : undefined,
                  truncated: e.data.truncated === true,
                });
                return;
              }
            }
            flush();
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
        await pause(delay, signal);
        delay = Math.min(MAX_RETRY_MS, delay * 2);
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
  }, [tenant, buildId]);

  return state;
}
