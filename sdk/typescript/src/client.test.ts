import { describe, expect, it, vi } from "vite-plus/test";

import {
  collect,
  createClient,
  environmentIdApplied,
  ErrorCodes,
  OpenGentApiError,
  OpenGentOperationError,
  paginate,
  waitForOperation,
} from "./index";
import { parseSSE, streamEvents } from "./events";

type Handler = (req: Request) => Response | Promise<Response>;

const json = (status: number, body: unknown, headers: Record<string, string> = {}) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json", ...headers },
  });

function mockFetch(handler: Handler) {
  const calls: Request[] = [];
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const req = input instanceof Request ? input : new Request(input, init);
    calls.push(req.clone());
    return handler(req);
  });
  return { fetch: fetch as unknown as typeof globalThis.fetch, calls };
}

const instance = {
  id: "ins_1",
  project_id: "prj_1",
  owner_id: "usr_1",
  name: "dev",
  state: "running",
  desired_state: "running",
  instance_class: "small",
  resources: { cpu_millis: 1000, memory_bytes: 1, disk_bytes: 1 },
  runtime_version_id: "rtv_1",
  status_reason: "",
  status_message: "",
  pinned: false,
  created_at: "2026-10-12T00:00:00Z",
  updated_at: "2026-10-12T00:00:00Z",
};

describe("resources", () => {
  it("maps tags and operationIds to typed methods with auth and tenant headers", async () => {
    const { fetch, calls } = mockFetch(() => json(200, instance));
    const client = createClient({
      baseUrl: "https://og.test/",
      accessToken: "tok",
      tenant: "acme",
      fetch,
    });
    const got = await client.instances.get({ path: { instance: "ins_1" } });
    expect(got.state).toBe("running");
    expect(got.environment_id).toBeUndefined();
    expect(got.environment_id_status).toBeUndefined();
    expect(got.environment_id_pending).toBeUndefined();
    const emptyLegacyView: import("./index").InstanceEnvironmentView = {};
    expect(environmentIdApplied(emptyLegacyView)).toBe(false);
    type ListItem = import("./index").ResultOf<"instances", "list">["items"][number];
    type CreatedInstance = import("./index").ResultOf<"instances", "create">["instance"];
    type UpgradedInstance = import("./index").ResultOf<"instances", "upgrade">["instance"];
    const checkOptionalAcrossShapes = (
      single: typeof got,
      item: ListItem,
      created: CreatedInstance,
      upgraded: UpgradedInstance,
    ) => {
      // @ts-expect-error N-1 responses may omit environment_id_status on single Instance
      void single.environment_id_status.toUpperCase();
      // @ts-expect-error N-1 responses may omit environment_id_pending on single Instance
      const mustCheckPending: boolean = single.environment_id_pending;
      // @ts-expect-error N-1 list items may omit environment_id_status
      void item.environment_id_status.toUpperCase();
      // @ts-expect-error N-1 create response instance may omit environment_id_status
      void created.environment_id_status.toUpperCase();
      // @ts-expect-error N-1 upgrade response instance may omit environment_id_pending
      const p: boolean = upgraded.environment_id_pending;
      void mustCheckPending;
      void p;
      return (
        environmentIdApplied(single) ||
        environmentIdApplied(item) ||
        environmentIdApplied(created) ||
        environmentIdApplied(upgraded)
      );
    };
    void checkOptionalAcrossShapes;
    expect(environmentIdApplied(got)).toBe(false);
    expect(
      environmentIdApplied({
        environment_id: "ea59a095-3a71-56f1-bba3-3f5fb120672c",
        environment_id_status: "applied",
        environment_id_pending: false,
      }),
    ).toBe(true);
    const req = calls[0]!;
    expect(req.method).toBe("GET");
    expect(req.url).toBe("https://og.test/api/v1/instances/ins_1");
    expect(req.headers.get("Authorization")).toBe("Bearer tok");
    expect(req.headers.get("X-OpenGent-Tenant")).toBe("acme");
    expect(req.headers.get("X-OpenGent-Client")).toMatch(/^opengent-sdk-typescript\//);
  });

  it("sends bodies, queries and action paths", async () => {
    const { fetch, calls } = mockFetch(() => json(202, { instance, operation: { id: "op_1" } }));
    const client = createClient({
      baseUrl: "https://og.test",
      accessToken: "tok",
      tenant: () => "acme",
      fetch,
    });
    await client.instances.create({
      body: { name: "dev", project_id: "prj_1" },
      headers: { "Idempotency-Key": "k1" },
    });
    expect(calls[0]!.method).toBe("POST");
    expect(await calls[0]!.json()).toEqual({ name: "dev", project_id: "prj_1" });
    expect(calls[0]!.headers.get("Idempotency-Key")).toBe("k1");
    await client.instances.keepAwake({ path: { instance: "ins_1" }, body: { hours: 2 } });
    expect(new URL(calls[1]!.url).pathname).toBe("/api/v1/instances/ins_1:keep-awake");
    await client.instances.list({ query: { scope: "tenant", page_size: 10 } });
    expect(new URL(calls[2]!.url).search).toBe("?scope=tenant&page_size=10");
  });

  it("rejects wrong arguments at compile time", () => {
    const client = createClient({
      baseUrl: "https://og.test",
      fetch: mockFetch(() => json(200, {})).fetch,
    });
    const typeOnly = () => {
      // @ts-expect-error 缺少路径参数
      void client.instances.get({});
      // @ts-expect-error 请求体字段类型错误
      void client.instances.keepAwake({ path: { instance: "x" }, body: { hours: "2" } });
      // @ts-expect-error 不存在的方法
      void client.instances.explode();
    };
    expect(typeOnly).toBeTypeOf("function");
  });

  it("throws OpenGentApiError with code, details and request id", async () => {
    const { fetch } = mockFetch(() =>
      json(422, {
        error: {
          code: "QUOTA_EXCEEDED",
          message: "too many",
          details: { scope: "member" },
          request_id: "r1",
        },
      }),
    );
    const client = createClient({ baseUrl: "https://og.test", fetch });
    const err = await client.instances.list().catch((e: unknown) => e);
    expect(err).toBeInstanceOf(OpenGentApiError);
    expect(err).toMatchObject({
      status: 422,
      code: ErrorCodes.QUOTA_EXCEEDED,
      details: { scope: "member" },
      requestId: "r1",
    });
  });
});

describe("authentication", () => {
  it("logs in with body delivery and refreshes once on 401", async () => {
    let token = "a1";
    const { fetch, calls } = mockFetch(async (req) => {
      const path = new URL(req.url).pathname;
      if (path === "/api/v1/auth/login")
        return json(200, {
          access_token: "a1",
          refresh_token: "r1",
          token_type: "Bearer",
          expires_in: 900,
          must_change_password: false,
        });
      if (path === "/api/v1/auth/refresh") {
        expect(await req.json()).toEqual({ refresh_token: "r1" });
        token = "a2";
        return json(200, {
          access_token: "a2",
          refresh_token: "r2",
          token_type: "Bearer",
          expires_in: 900,
          must_change_password: false,
        });
      }
      return req.headers.get("Authorization") === `Bearer ${token}` && token === "a2"
        ? json(200, { items: [] })
        : json(401, { error: { code: "UNAUTHENTICATED", message: "expired" } });
    });
    const onTokens = vi.fn();
    const client = createClient({ baseUrl: "https://og.test", fetch, onTokens });
    await client.login("a@example.com", "pw");
    expect(
      ((await calls[0]!.json()) as { refresh_token_delivery: string }).refresh_token_delivery,
    ).toBe("body");
    // 两个并发请求同时 401，只刷新一次。
    await Promise.all([client.projects.list(), client.projects.list()]);
    expect(calls.filter((c) => c.url.endsWith("/auth/refresh"))).toHaveLength(1);
    expect(onTokens).toHaveBeenLastCalledWith({ accessToken: "a2", refreshToken: "r2" });
  });

  it("reports an expired session when refresh fails", async () => {
    const { fetch } = mockFetch((req) =>
      new URL(req.url).pathname.endsWith("/auth/refresh")
        ? json(401, { error: { code: "UNAUTHENTICATED", message: "revoked" } })
        : json(401, { error: { code: "UNAUTHENTICATED", message: "expired" } }),
    );
    const onSessionExpired = vi.fn();
    const client = createClient({
      baseUrl: "https://og.test",
      accessToken: "a",
      refreshToken: "r",
      fetch,
      onSessionExpired,
    });
    await expect(client.projects.list()).rejects.toMatchObject({ code: "UNAUTHENTICATED" });
    expect(onSessionExpired).toHaveBeenCalledOnce();
  });

  it("keeps the session when refresh fails with transient 503", async () => {
    const { fetch } = mockFetch((req) =>
      new URL(req.url).pathname.endsWith("/auth/refresh")
        ? json(503, { error: { code: "UNAVAILABLE", message: "rolling restart" } })
        : json(401, { error: { code: "UNAUTHENTICATED", message: "expired" } }),
    );
    const onSessionExpired = vi.fn();
    const client = createClient({
      baseUrl: "https://og.test",
      accessToken: "a",
      refreshToken: "r",
      fetch,
      onSessionExpired,
    });
    await expect(client.projects.list()).rejects.toMatchObject({ code: "UNAUTHENTICATED" });
    expect(onSessionExpired).not.toHaveBeenCalled();
    expect(client.session.accessToken).toBe("a");
  });

  it("adds Idempotency-Key for cookie-authenticated writes without an accessToken", async () => {
    const { fetch, calls } = mockFetch(() => json(202, { instance, operation: { id: "op_1" } }));
    const client = createClient({
      baseUrl: "https://og.test",
      credentials: "include",
      fetch,
    });
    await client.instances.start({ path: { instance: "ins_1" } });
    expect(calls[0]!.headers.get("Idempotency-Key")).toBeTruthy();
  });

  it("does not refresh API keys", async () => {
    const { fetch, calls } = mockFetch(() =>
      json(401, { error: { code: "UNAUTHENTICATED", message: "bad key" } }),
    );
    const client = createClient({ baseUrl: "https://og.test", apiKey: "sk", fetch });
    await expect(client.projects.list()).rejects.toBeInstanceOf(OpenGentApiError);
    expect(calls).toHaveLength(1);
    expect(calls[0]!.headers.get("Authorization")).toBe("Bearer sk");
  });
});

describe("retries", () => {
  it("retries idempotent requests on 503 and honours the attempt limit", async () => {
    let n = 0;
    const { fetch, calls } = mockFetch(() =>
      ++n < 3
        ? json(503, { error: { code: "UNAVAILABLE", message: "x" } })
        : json(200, { items: [] }),
    );
    const client = createClient({
      baseUrl: "https://og.test",
      fetch,
      retry: { attempts: 3, baseDelayMs: 1 },
    });
    await client.projects.list();
    expect(calls).toHaveLength(3);
  });

  it("adds one Idempotency-Key to writes and reuses it across retries", async () => {
    const { fetch, calls } = mockFetch(() =>
      json(503, { error: { code: "UNAVAILABLE", message: "x" } }),
    );
    const client = createClient({
      baseUrl: "https://og.test",
      apiKey: "ogsa_test",
      fetch,
      retry: { attempts: 3, baseDelayMs: 1 },
    });
    await expect(client.instances.start({ path: { instance: "ins_1" } })).rejects.toBeInstanceOf(
      OpenGentApiError,
    );
    expect(calls).toHaveLength(3);
    const key = calls[0]!.headers.get("Idempotency-Key");
    expect(key).toBeTruthy();
    expect(calls.map((c) => c.headers.get("Idempotency-Key"))).toEqual([key, key, key]);
  });

  it("does not add an Idempotency-Key to unauthenticated writes", async () => {
    const { fetch, calls } = mockFetch(() =>
      json(503, { error: { code: "INTERNAL", message: "x" } }),
    );
    const client = createClient({
      baseUrl: "https://og.test",
      fetch,
      retry: { attempts: 3, baseDelayMs: 1 },
    });
    await expect(
      client.auth.login({
        body: { email: "a@b.c", password: "p", refresh_token_delivery: "body" },
      }),
    ).rejects.toBeInstanceOf(OpenGentApiError);
    expect(calls).toHaveLength(1);
    expect(calls[0]!.headers.has("Idempotency-Key")).toBe(false);
  });

  it("retries POST only with an Idempotency-Key", async () => {
    const { fetch, calls } = mockFetch(() =>
      json(503, { error: { code: "UNAVAILABLE", message: "x" } }),
    );
    const client = createClient({
      baseUrl: "https://og.test",
      fetch,
      retry: { attempts: 2, baseDelayMs: 1 },
      autoIdempotency: false,
    });
    await expect(client.instances.start({ path: { instance: "ins_1" } })).rejects.toMatchObject({
      code: "UNAVAILABLE",
    });
    expect(calls).toHaveLength(1);
    await expect(
      client.instances.start({ path: { instance: "ins_1" }, headers: { "Idempotency-Key": "k" } }),
    ).rejects.toBeInstanceOf(OpenGentApiError);
    expect(calls).toHaveLength(3);
  });
});

describe("idempotency follows the contract", () => {
  const unavailable = () => json(503, { error: { code: "UNAVAILABLE", message: "x" } });
  const token = { name: "ci", scopes: ["read" as const], expires_in_days: 30 };

  it("does not add a key to or retry writes that return one-time credentials", async () => {
    const { fetch, calls } = mockFetch(unavailable);
    const client = createClient({
      baseUrl: "https://og.test",
      apiKey: "ogsa_test",
      fetch,
      retry: { attempts: 3, baseDelayMs: 1 },
    });
    await expect(client.me.createMyAPIToken({ body: token })).rejects.toBeInstanceOf(
      OpenGentApiError,
    );
    expect(calls).toHaveLength(1);
    expect(calls[0]!.headers.has("Idempotency-Key")).toBe(false);

    // 显式提供的键不会让服务端不重放的接口变为可重试。
    await expect(
      client.me.createMyAPIToken({ body: token, headers: { "Idempotency-Key": "k" } }),
    ).rejects.toBeInstanceOf(OpenGentApiError);
    expect(calls).toHaveLength(2);
  });

  it("adds a key to and retries PATCH and DELETE declared in the contract", async () => {
    const { fetch, calls } = mockFetch(unavailable);
    const client = createClient({
      baseUrl: "https://og.test/",
      apiKey: "ogsa_test",
      fetch,
      retry: { attempts: 2, baseDelayMs: 1 },
    });
    await expect(
      client.projects.update({ path: { project: "prj_1" }, body: { name: "x" } }),
    ).rejects.toBeInstanceOf(OpenGentApiError);
    await expect(client.projects.delete({ path: { project: "prj_1" } })).rejects.toBeInstanceOf(
      OpenGentApiError,
    );
    expect(calls.map((c) => [c.method, c.headers.has("Idempotency-Key")])).toEqual([
      ["PATCH", true],
      ["PATCH", true],
      ["DELETE", true],
      ["DELETE", true],
    ]);
  });
});

describe("helpers", () => {
  it("paginates through next_page_token", async () => {
    const pages: Record<string, { items: number[]; next_page_token?: string }> = {
      "": { items: [1, 2], next_page_token: "p2" },
      p2: { items: [3], next_page_token: "p3" },
      p3: { items: [] },
    };
    const seen: (string | undefined)[] = [];
    const all = await collect(async (token) => {
      seen.push(token);
      return pages[token ?? ""]!;
    });
    expect(all).toEqual([1, 2, 3]);
    expect(seen).toEqual([undefined, "p2", "p3"]);
    const first: number[] = [];
    for await (const x of paginate(async (t) => pages[t ?? ""]!)) {
      first.push(x);
      if (x === 2) break;
    }
    expect(first).toEqual([1, 2]);
  });

  it("waits for operations and surfaces failures", async () => {
    let polls = 0;
    const { fetch } = mockFetch((req) => {
      const id = new URL(req.url).pathname.split("/").pop();
      if (id === "op_ok") return json(200, { id, status: ++polls < 2 ? "running" : "succeeded" });
      return json(200, {
        id,
        status: "failed",
        error_code: "NO_CAPACITY",
        error_message: "no node",
      });
    });
    const client = createClient({ baseUrl: "https://og.test", fetch });
    await expect(waitForOperation(client, "op_ok", { intervalMs: 1 })).resolves.toMatchObject({
      status: "succeeded",
    });
    const err = await waitForOperation(client, "op_bad", { intervalMs: 1 }).catch(
      (e: unknown) => e,
    );
    expect(err).toBeInstanceOf(OpenGentOperationError);
    expect(err).toMatchObject({ code: "NO_CAPACITY", operationId: "op_bad" });
  });
});

const sse = (text: string) =>
  new ReadableStream<Uint8Array>({
    start(c) {
      // 分块写入，验证跨块解析。
      const bytes = new TextEncoder().encode(text);
      for (let i = 0; i < bytes.length; i += 7) c.enqueue(bytes.slice(i, i + 7));
      c.close();
    },
  });

describe("events", () => {
  it("parses SSE frames and skips comments", async () => {
    const out = [];
    for await (const e of parseSSE(
      sse(
        ': connected\n\nid: 5\nevent: instance.updated\ndata: {"id":"ins_1"}\n\n: heartbeat\n\nevent: resync\ndata: {}\n\n',
      ),
    )) {
      out.push(e);
    }
    expect(out).toEqual([
      { id: "5", type: "instance.updated", data: { id: "ins_1" } },
      { id: undefined, type: "resync", data: {} },
    ]);
  });

  it("reconnects with Last-Event-ID and stops on client errors", async () => {
    let n = 0;
    const { fetch, calls } = mockFetch(() => {
      n++;
      if (n === 1)
        return new Response(sse('id: 7\nevent: instance.updated\ndata: {"state":"running"}\n\n'), {
          status: 200,
          headers: { "Content-Type": "text/event-stream" },
        });
      if (n === 2)
        return new Response(
          sse('id: 8\nevent: operation.updated\ndata: {"status":"succeeded"}\n\n'),
          { status: 200, headers: { "Content-Type": "text/event-stream; charset=utf-8" } },
        );
      return json(404, { error: { code: "NOT_FOUND", message: "tenant" } });
    });
    const client = createClient({ baseUrl: "https://og.test", tenant: "acme", fetch });
    const got: string[] = [];
    const err = await (async () => {
      for await (const e of streamEvents(client, { scope: "tenant", maxRetryDelayMs: 1 }))
        got.push(`${e.id}:${e.type}`);
    })().catch((e: unknown) => e);
    expect(got).toEqual(["7:instance.updated", "8:operation.updated"]);
    expect(err).toMatchObject({ code: "NOT_FOUND" });
    expect(calls[1]!.headers.get("Last-Event-ID")).toBe("7");
    expect(calls[2]!.headers.get("Last-Event-ID")).toBe("8");
    expect(new URL(calls[0]!.url).search).toBe("?scope=tenant");
  });

  it("retries 429 without leaking abort listeners and invokes onOpen when connected", async () => {
    vi.useFakeTimers();
    try {
      let attempts = 0;
      const { fetch } = mockFetch(() => {
        attempts += 1;
        if (attempts <= 10) {
          return json(429, { error: { code: "RATE_LIMITED", message: "slow down" } });
        }
        return new Response(sse('id: 9\nevent: instance.updated\ndata: {"state":"running"}\n\n'), {
          status: 200,
          headers: { "Content-Type": "text/event-stream" },
        });
      });
      const client = createClient({
        baseUrl: "https://og.test",
        tenant: "acme",
        retry: { attempts: 1 },
        fetch,
      });
      const ac = new AbortController();
      let activeListeners = 0;
      const origAdd = ac.signal.addEventListener.bind(ac.signal);
      const origRemove = ac.signal.removeEventListener.bind(ac.signal);
      vi.spyOn(ac.signal, "addEventListener").mockImplementation(((...args: Parameters<typeof origAdd>) => {
        if (args[0] === "abort") activeListeners += 1;
        return origAdd(...args);
      }) as typeof origAdd);
      vi.spyOn(ac.signal, "removeEventListener").mockImplementation(((
        ...args: Parameters<typeof origRemove>
      ) => {
        if (args[0] === "abort") activeListeners -= 1;
        return origRemove(...args);
      }) as typeof origRemove);

      let opens = 0;
      const iter = streamEvents(client, {
        signal: ac.signal,
        maxRetryDelayMs: 50,
        onOpen: () => {
          opens += 1;
        },
      });
      const nextPromise = iter.next();
      await vi.runAllTimersAsync();
      const first = await nextPromise;
      expect(first.done).toBe(false);
      expect(first.value).toMatchObject({ id: "9", type: "instance.updated" });
      expect(opens).toBe(1);
      // Only the single active connection holds an abort listener; all 10 prior 429 retries cleaned up.
      expect(activeListeners).toBe(1);
      await iter.return?.();
      expect(activeListeners).toBe(0);
      ac.abort();
    } finally {
      vi.useRealTimers();
    }
  });

  it("aborts the underlying request and cancels the body when breaking out of the iterator", async () => {
    let requestSignal: AbortSignal | undefined;
    let bodyCancelled = false;
    const { fetch } = mockFetch((req) => {
      requestSignal = req.signal;
      const stream = new ReadableStream<Uint8Array>({
        start(c) {
          c.enqueue(
            new TextEncoder().encode(
              'id: 1\nevent: instance.updated\ndata: {"state":"running"}\n\n',
            ),
          );
        },
        cancel() {
          bodyCancelled = true;
        },
      });
      return new Response(stream, {
        status: 200,
        headers: { "Content-Type": "text/event-stream" },
      });
    });
    const client = createClient({ baseUrl: "https://og.test", tenant: "acme", fetch });
    const ac = new AbortController();
    for await (const e of streamEvents(client, { signal: ac.signal })) {
      expect(e.id).toBe("1");
      break;
    }
    expect(bodyCancelled).toBe(true);
    expect(requestSignal?.aborted).toBe(true);
  });

  it("does not hang on break when a fetch wrapper returns response.clone() and retains the original", async () => {
    let requestSignal: AbortSignal | undefined;
    let retainedOriginal: Response | undefined;
    const { fetch } = mockFetch((req) => {
      requestSignal = req.signal;
      const stream = new ReadableStream<Uint8Array>({
        start(c) {
          c.enqueue(
            new TextEncoder().encode(
              'id: 1\nevent: instance.updated\ndata: {"state":"running"}\n\n',
            ),
          );
        },
        pull() {
          return new Promise(() => undefined);
        },
      });
      const orig = new Response(stream, {
        status: 200,
        headers: { "Content-Type": "text/event-stream" },
      });
      retainedOriginal = orig;
      return orig.clone();
    });
    const client = createClient({ baseUrl: "https://og.test", tenant: "acme", fetch });
    const ac = new AbortController();
    for await (const e of streamEvents(client, { signal: ac.signal })) {
      expect(e.id).toBe("1");
      break;
    }
    expect(requestSignal?.aborted).toBe(true);
    expect(retainedOriginal).toBeDefined();
  });

  it("rejects non-SSE 200 responses without calling onOpen and backs off on immediate comment-only EOF", async () => {
    vi.useFakeTimers();
    try {
      let n = 0;
      const { fetch } = mockFetch(() => {
        n += 1;
        if (n === 1) {
          return new Response("<html>login</html>", {
            status: 200,
            headers: { "Content-Type": "text/html; charset=utf-8" },
          });
        }
        if (n === 2) {
          return new Response(sse(": connected\n\n"), {
            status: 200,
            headers: { "Content-Type": "text/event-stream" },
          });
        }
        return new Response(sse('id: 10\nevent: instance.updated\ndata: {"state":"running"}\n\n'), {
          status: 200,
          headers: { "Content-Type": "text/event-stream" },
        });
      });
      const client = createClient({
        baseUrl: "https://og.test",
        tenant: "acme",
        retry: { attempts: 1 },
        fetch,
      });
      const ac = new AbortController();
      let opens = 0;
      const iter = streamEvents(client, {
        signal: ac.signal,
        onOpen: () => {
          opens += 1;
        },
      });
      const nextPromise = iter.next();
      // Attempt 1 (200 text/html) must NOT invoke onOpen and must wait 500ms before attempt 2.
      await vi.advanceTimersByTimeAsync(100);
      expect(n).toBe(1);
      expect(opens).toBe(0);
      // After 500ms, attempt 2 (comment-only SSE EOF) invokes onOpen once and backs off 1000ms before attempt 3.
      await vi.advanceTimersByTimeAsync(450);
      expect(n).toBe(2);
      expect(opens).toBe(1);
      await vi.advanceTimersByTimeAsync(500);
      expect(n).toBe(2);
      // After the 1000ms backoff, attempt 3 delivers event 10.
      await vi.advanceTimersByTimeAsync(600);
      const first = await nextPromise;
      expect(first.done).toBe(false);
      expect(first.value).toMatchObject({ id: "10", type: "instance.updated" });
      expect(opens).toBe(2);
      await iter.return?.();
    } finally {
      vi.useRealTimers();
    }
  });

  it("resets backoff after a long-lived quiet heartbeat stream and normalizes non-object SSE payloads to {}", async () => {
    const parsed = [];
    for await (const e of parseSSE(
      sse("event: instance.updated\ndata: null\n\nevent: resync\ndata: [1,2]\n\n"),
    )) {
      parsed.push(e);
    }
    expect(parsed).toEqual([
      { id: undefined, type: "instance.updated", data: {} },
      { id: undefined, type: "resync", data: {} },
    ]);

    vi.useFakeTimers();
    try {
      let attempt = 0;
      let closeHealthy!: () => void;
      const { fetch } = mockFetch(() => {
        attempt += 1;
        if (attempt <= 2) {
          return new Response(sse(": connected\n\n"), {
            status: 200,
            headers: { "Content-Type": "text/event-stream" },
          });
        }
        if (attempt === 3) {
          const stream = new ReadableStream<Uint8Array>({
            start(c) {
              c.enqueue(new TextEncoder().encode(": heartbeat\n\n"));
              closeHealthy = () => c.close();
            },
          });
          return new Response(stream, {
            status: 200,
            headers: { "Content-Type": "text/event-stream" },
          });
        }
        return new Response(sse('id: 11\nevent: instance.updated\ndata: {"state":"running"}\n\n'), {
          status: 200,
          headers: { "Content-Type": "text/event-stream" },
        });
      });
      const client = createClient({
        baseUrl: "https://og.test",
        tenant: "acme",
        retry: { attempts: 1 },
        fetch,
      });
      const ac = new AbortController();
      const iter = streamEvents(client, { signal: ac.signal });
      const nextPromise = iter.next();

      // Attempt 1 -> 500ms -> Attempt 2 -> 1000ms -> Attempt 3 (healthy heartbeat stream held for 1000ms).
      await vi.advanceTimersByTimeAsync(500);
      expect(attempt).toBe(2);
      await vi.advanceTimersByTimeAsync(1000);
      expect(attempt).toBe(3);

      // Hold the healthy quiet stream for >= 500ms, then close it; delay must reset to 500ms (not 2000ms).
      await vi.advanceTimersByTimeAsync(1000);
      closeHealthy();
      await vi.advanceTimersByTimeAsync(500);
      expect(attempt).toBe(4);
      const first = await nextPromise;
      expect(first.done).toBe(false);
      expect(first.value).toMatchObject({ id: "11", type: "instance.updated" });
      await iter.return?.();
    } finally {
      vi.useRealTimers();
    }
  });
});
