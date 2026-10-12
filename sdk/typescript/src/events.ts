import { API_PREFIX, type OpenGentClient } from "./client";
import { OpenGentApiError } from "./errors";

/** 事件流中的一个事件（GET /events/stream，见 docs/runtime/spec-instance-state-machine.md "事件流"）。 */
export type PlatformEvent = {
  /** 事件 ID（续传位置）；resync 事件没有 ID。 */
  id?: string;
  /** instance.updated、operation.updated 或 resync。 */
  type: string;
  data: Record<string, unknown>;
};

export type StreamOptions = {
  /** mine（默认）或 tenant。 */
  scope?: "mine" | "tenant";
  /** 从该位置之后续传。 */
  lastEventId?: string;
  signal?: AbortSignal;
  /** 断线重连的最大间隔（毫秒），默认 30 秒。 */
  maxRetryDelayMs?: number;
};

/**
 * 订阅实例事件。断线后自动重连并用 Last-Event-ID 续传；收到 resync 时应重新拉取列表。
 * 认证或权限错误（4xx）不重连，直接抛出 OpenGentApiError。通过 signal 结束订阅。
 *
 * ```ts
 * for await (const e of streamEvents(client, { signal })) { … }
 * ```
 */
export async function* streamEvents(
  client: OpenGentClient,
  options: StreamOptions = {},
): AsyncGenerator<PlatformEvent, void, undefined> {
  const { scope = "mine", signal, maxRetryDelayMs = 30_000 } = options;
  let lastId = options.lastEventId;
  let delay = 500;
  while (!signal?.aborted) {
    const url = new URL(`${client.session.baseUrl}${API_PREFIX}/events/stream`);
    url.searchParams.set("scope", scope);
    const headers: Record<string, string> = { Accept: "text/event-stream" };
    if (lastId) headers["Last-Event-ID"] = lastId;
    let res: Response;
    try {
      res = await client.session.send(new Request(url, { headers, signal }));
    } catch {
      if (signal?.aborted) return;
      await pause(delay, signal);
      delay = Math.min(maxRetryDelayMs, delay * 2);
      continue;
    }
    if (!res.ok || !res.body) {
      const err = await OpenGentApiError.fromResponse(res);
      if (res.status >= 400 && res.status < 500 && res.status !== 429) throw err;
      await pause(delay, signal);
      delay = Math.min(maxRetryDelayMs, delay * 2);
      continue;
    }
    delay = 500;
    try {
      for await (const e of parseSSE(res.body)) {
        if (e.id) lastId = e.id;
        yield e;
      }
    } catch {
      if (signal?.aborted) return;
    }
  }
}

function pause(ms: number, signal?: AbortSignal): Promise<void> {
  return new Promise((resolve) => {
    const t = setTimeout(resolve, ms);
    signal?.addEventListener("abort", () => (clearTimeout(t), resolve()), { once: true });
  });
}

/** 解析 text/event-stream：忽略注释（心跳），按空行分隔事件。 */
export async function* parseSSE(
  body: ReadableStream<Uint8Array>,
): AsyncGenerator<PlatformEvent, void, undefined> {
  const reader = body.getReader();
  const decoder = new TextDecoder();
  let buf = "";
  let cur: { id?: string; type?: string; data: string[] } = { data: [] };
  try {
    for (;;) {
      const { value, done } = await reader.read();
      if (done) return;
      buf += decoder.decode(value, { stream: true });
      let nl: number;
      while ((nl = buf.indexOf("\n")) >= 0) {
        const line = buf.slice(0, nl).replace(/\r$/, "");
        buf = buf.slice(nl + 1);
        if (line === "") {
          if (cur.type && cur.data.length > 0) {
            let data: Record<string, unknown> = {};
            try {
              data = JSON.parse(cur.data.join("\n")) as Record<string, unknown>;
            } catch {
              data = {};
            }
            yield { id: cur.id, type: cur.type, data };
          }
          cur = { data: [] };
        } else if (!line.startsWith(":")) {
          const i = line.indexOf(":");
          const field = i < 0 ? line : line.slice(0, i);
          const value = i < 0 ? "" : line.slice(i + 1).replace(/^ /, "");
          if (field === "id") cur.id = value;
          else if (field === "event") cur.type = value;
          else if (field === "data") cur.data.push(value);
        }
      }
    }
  } finally {
    reader.releaseLock();
  }
}
