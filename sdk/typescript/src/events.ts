import { API_PREFIX, type OpenGentClient } from "./client";
import { OpenGentApiError } from "./errors";

export type PlatformEvent = {
  id?: string;
  type: string;
  data: Record<string, unknown>;
};

export type StreamOptions = {
  scope?: "mine" | "tenant";
  lastEventId?: string;
  signal?: AbortSignal;
  maxRetryDelayMs?: number;
  onOpen?: () => void;
};

function isEventStream(res: Response): boolean {
  const ct = res.headers.get("content-type");
  if (!ct) return false;
  return ct.split(";", 1)[0]?.trim().toLowerCase() === "text/event-stream";
}

export async function* streamEvents(
  client: OpenGentClient,
  options: StreamOptions = {},
): AsyncGenerator<PlatformEvent, void, undefined> {
  const { scope = "mine", signal, maxRetryDelayMs = 30_000 } = options;
  const initialDelay = Math.min(maxRetryDelayMs, 500);
  let lastId = options.lastEventId;
  let delay = initialDelay;
  while (!signal?.aborted) {
    const url = new URL(`${client.session.baseUrl}${API_PREFIX}/events/stream`);
    url.searchParams.set("scope", scope);
    const headers: Record<string, string> = { Accept: "text/event-stream" };
    if (lastId) headers["Last-Event-ID"] = lastId;
    const attemptAbort = new AbortController();
    const forwardAbort = () => attemptAbort.abort(signal?.reason);
    signal?.addEventListener("abort", forwardAbort, { once: true });
    let shouldRetry = false;
    try {
      let res: Response;
      try {
        res = await client.session.send(new Request(url, { headers, signal: attemptAbort.signal }));
      } catch {
        if (signal?.aborted) return;
        shouldRetry = true;
        res = undefined as never;
      }
      if (!shouldRetry) {
        if (!res.ok || !res.body) {
          const err = await OpenGentApiError.fromResponse(res);
          if (res.status >= 400 && res.status < 500 && res.status !== 429) throw err;
          shouldRetry = true;
        } else if (!isEventStream(res)) {
          attemptAbort.abort();
          void res.body.cancel().catch(() => undefined);
          shouldRetry = true;
        } else {
          options.onOpen?.();
          const connectedAt = Date.now();
          let receivedEvent = false;
          try {
            for await (const e of parseSSEStream(res.body, () => attemptAbort.abort())) {
              receivedEvent = true;
              if (e.id) lastId = e.id;
              yield e;
            }
          } catch {
            if (signal?.aborted) return;
          }
          if (signal?.aborted) return;
          if (receivedEvent || Date.now() - connectedAt >= initialDelay) delay = initialDelay;
          shouldRetry = true;
        }
      }
    } finally {
      signal?.removeEventListener("abort", forwardAbort);
      attemptAbort.abort();
    }
    if (shouldRetry && !signal?.aborted) {
      await pause(delay * (0.5 + Math.random() * 0.5), signal);
      delay = Math.min(maxRetryDelayMs, delay * 2);
    }
  }
}

function pause(ms: number, signal?: AbortSignal): Promise<void> {
  if (signal?.aborted) return Promise.resolve();
  return new Promise((resolve) => {
    const onAbort = () => {
      clearTimeout(t);
      resolve();
    };
    const t = setTimeout(() => {
      signal?.removeEventListener("abort", onAbort);
      resolve();
    }, ms);
    signal?.addEventListener("abort", onAbort, { once: true });
  });
}

export function parseSSE(
  body: ReadableStream<Uint8Array>,
): AsyncGenerator<PlatformEvent, void, undefined> {
  return parseSSEStream(body);
}

async function* parseSSEStream(
  body: ReadableStream<Uint8Array>,
  onTeardown?: () => void,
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
              const parsed: unknown = JSON.parse(cur.data.join("\n"));
              if (parsed !== null && typeof parsed === "object" && !Array.isArray(parsed)) {
                data = parsed as Record<string, unknown>;
              }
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
    // external: Aborting before cancelling avoids hanging when an upstream Fetch wrapper retained a response.clone() branch.
    onTeardown?.();
    void reader.cancel().catch(() => undefined);
    reader.releaseLock();
  }
}
