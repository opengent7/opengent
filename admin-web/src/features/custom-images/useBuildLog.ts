import { OpenGentApiError, parseSSE } from "@opengent/sdk";
import { useEffect, useReducer } from "react";

import { api } from "~/api/client";

export type LogChunk = { seq: number; text: string };

/** loading：读取已有日志；live：实时跟随；reconnecting：连接断开，正在重连；ended：构建结束且日志读完；error：无法读取。 */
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

function reducer(state: BuildLogState, action: Action): BuildLogState {
  switch (action.type) {
    case "append": {
      const last = state.chunks.at(-1)?.seq ?? -1;
      // 续传与重连可能重复送达同一个分块：按 seq 去重，只追加更大的序号。
      const fresh = action.chunks.filter((c) => c.seq > last).toSorted((a, b) => a.seq - b.seq);
      return fresh.length > 0 ? { ...state, chunks: [...state.chunks, ...fresh] } : state;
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
  return new Promise((resolve) => {
    const timer = setTimeout(resolve, ms);
    signal.addEventListener("abort", () => (clearTimeout(timer), resolve()), { once: true });
  });
}

/** 认证与权限等 4xx（429 除外）不会因重试而成功。 */
function permanent(err: unknown): boolean {
  return (
    err instanceof OpenGentApiError && err.status >= 400 && err.status < 500 && err.status !== 429
  );
}

/**
 * 构建日志（`getCustomImageBuildLogs`）：先按页读取已有的分块，构建仍在进行时改用 `follow=true` 的 SSE 实时跟随，
 * 断线后以最后一个 seq 续传并指数退避重连；收到 `end` 事件（构建结束且日志读完）后停止。
 */
export function useBuildLog(tenant: string, buildId: string): BuildLogState {
  const [state, dispatch] = useReducer(reducer, INITIAL);

  useEffect(() => {
    const ctrl = new AbortController();
    const { signal } = ctrl;
    let after = -1;
    const append = (chunks: LogChunk[]) => {
      if (chunks.length === 0) return;
      after = Math.max(after, ...chunks.map((c) => c.seq));
      dispatch({ type: "append", chunks });
    };
    dispatch({ type: "reset" });

    // 分页读取、SSE 与断线重连都必须按顺序进行。
    /* oxlint-disable no-await-in-loop */
    const run = async () => {
      // 1. 已有日志：按页读取，直到构建结束或没有更多分块。
      for (;;) {
        const page = await api.customImages.getBuildLogs({
          path: { build: buildId },
          query: { after_seq: after, limit: PAGE_LIMIT },
          signal,
        });
        append(page.items);
        if (page.complete) {
          dispatch({ type: "end", status: page.status, truncated: page.truncated });
          return;
        }
        if (page.items.length < PAGE_LIMIT) break;
      }

      // 2. 实时跟随：SSE，断线后从 after 续传。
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
          if (!response.ok || !response.body) throw await OpenGentApiError.fromResponse(response);
          dispatch({ type: "phase", phase: "live" });
          delay = MIN_RETRY_MS;
          for await (const e of parseSSE(response.body)) {
            if (e.type === "log") {
              append([{ seq: Number(e.data.seq), text: String(e.data.text ?? "") }]);
            } else if (e.type === "end") {
              dispatch({
                type: "end",
                status: typeof e.data.status === "string" ? e.data.status : undefined,
                truncated: e.data.truncated === true,
              });
              return;
            }
          }
        } catch (err) {
          if (signal.aborted) return;
          if (permanent(err)) throw err;
        }
        // 连接结束但没有收到 end：重连。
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
    return () => ctrl.abort();
  }, [tenant, buildId]);

  return state;
}
