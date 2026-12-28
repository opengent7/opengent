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

function fakeJwt(sub: string, sid = `ses_${sub}`): string {
  const payload = btoa(JSON.stringify({ sub, sid }))
    .replace(/\+/g, "-")
    .replace(/\//g, "_")
    .replace(/=+$/, "");
  return `eyJhbGciOiJFZERTQSJ9.${payload}.sig`;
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
      vi.spyOn(ac.signal, "addEventListener").mockImplementation(((
        ...args: Parameters<typeof origAdd>
      ) => {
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
    const randomSpy = vi.spyOn(Math, "random").mockReturnValue(1);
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
      await vi.advanceTimersByTimeAsync(100);
      expect(n).toBe(1);
      expect(opens).toBe(0);
      await vi.advanceTimersByTimeAsync(450);
      expect(n).toBe(2);
      expect(opens).toBe(1);
      await vi.advanceTimersByTimeAsync(500);
      expect(n).toBe(2);
      await vi.advanceTimersByTimeAsync(600);
      const first = await nextPromise;
      expect(first.done).toBe(false);
      expect(first.value).toMatchObject({ id: "10", type: "instance.updated" });
      expect(opens).toBe(2);
      await iter.return?.();
    } finally {
      randomSpy.mockRestore();
      vi.useRealTimers();
    }
  });

  it("parses long split lines, chunk-boundary CRLF, and multi-event chunks accurately", async () => {
    const bigText = "x".repeat(200_000);
    const fullPayload = [
      `id: 1\r\nevent: log\r\ndata: {"seq":1,"text":"${bigText}"}\r\n\r\n`,
      `: heartbeat\n\n`,
      `id: 2\nevent: log\ndata: {"seq":2,"text":"multi"}\n\n`,
      `id: 3\nevent: end\ndata: {"status":"built"}\n\n`,
    ].join("");
    const encoded = new TextEncoder().encode(fullPayload);
    const stream = new ReadableStream<Uint8Array>({
      start(c) {
        const firstCr = encoded.indexOf(13);
        c.enqueue(encoded.subarray(0, firstCr + 1));
        c.enqueue(encoded.subarray(firstCr + 1, firstCr + 2));
        for (let off = firstCr + 2; off < encoded.length; off += 1024) {
          c.enqueue(encoded.subarray(off, Math.min(encoded.length, off + 1024)));
        }
        c.close();
      },
    });
    const events = [];
    for await (const e of parseSSE(stream)) events.push(e);
    expect(events).toHaveLength(3);
    expect(events[0]).toEqual({ id: "1", type: "log", data: { seq: 1, text: bigText } });
    expect(events[1]).toEqual({ id: "2", type: "log", data: { seq: 2, text: "multi" } });
    expect(events[2]).toEqual({ id: "3", type: "end", data: { status: "built" } });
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
    const randomSpy = vi.spyOn(Math, "random").mockReturnValue(1);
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

      await vi.advanceTimersByTimeAsync(500);
      expect(attempt).toBe(2);
      await vi.advanceTimersByTimeAsync(1000);
      expect(attempt).toBe(3);

      await vi.advanceTimersByTimeAsync(1000);
      closeHealthy();
      await vi.advanceTimersByTimeAsync(500);
      expect(attempt).toBe(4);
      const first = await nextPromise;
      expect(first.done).toBe(false);
      expect(first.value).toMatchObject({ id: "11", type: "instance.updated" });
      await iter.return?.();
    } finally {
      randomSpy.mockRestore();
      vi.useRealTimers();
    }
  });

  it("pins initial tenant header across 503 retries and 401 token refreshes", async () => {
    let activeTenant: string | undefined = "tenant-a";
    let calls = 0;
    const seenTenants: (string | null)[] = [];
    const { fetch } = mockFetch((req) => {
      if (req.url.endsWith("/auth/refresh")) {
        return json(200, { access_token: "tok-2", refresh_token: "ref-2" });
      }
      calls++;
      seenTenants.push(req.headers.get("X-OpenGent-Tenant"));
      if (calls === 1) {
        activeTenant = "tenant-b";
        return new Response("busy", { status: 503 });
      }
      if (calls === 2) {
        return new Response("expired", { status: 401 });
      }
      return json(200, instance);
    });
    const client = createClient({
      baseUrl: "https://og.test",
      accessToken: "tok-1",
      refreshToken: "ref-1",
      tenant: () => activeTenant,
      retry: { attempts: 3, baseDelayMs: 1, maxDelayMs: 2 },
      fetch,
    });
    const got = await client.instances.get({ path: { instance: "ins_1" } });
    expect(got.id).toBe("ins_1");
    expect(seenTenants).toEqual(["tenant-a", "tenant-a", "tenant-a"]);

    activeTenant = undefined;
    let platformCalls = 0;
    const platformSeen: (string | null)[] = [];
    const { fetch: platformFetch } = mockFetch((req) => {
      platformCalls++;
      platformSeen.push(req.headers.get("X-OpenGent-Tenant"));
      if (platformCalls === 1) {
        activeTenant = "tenant-b";
        return new Response("busy", { status: 503 });
      }
      return json(200, instance);
    });
    const platformClient = createClient({
      baseUrl: "https://og.test",
      accessToken: "tok-1",
      tenant: () => activeTenant,
      retry: { attempts: 2, baseDelayMs: 1, maxDelayMs: 2 },
      fetch: platformFetch,
    });
    await platformClient.instances.get({ path: { instance: "ins_1" } });
    expect(platformSeen).toEqual([null, null]);
  });

  it("drops a stale in-flight 401 refresh after sign-out and new sign-in without overwriting the new token", async () => {
    let releaseRefresh!: () => void;
    let refreshStarted!: () => void;
    const refreshReady = new Promise<void>((r) => {
      refreshStarted = r;
    });
    const expired = vi.fn();
    let getCalls = 0;

    const { fetch } = mockFetch(async (req) => {
      const url = new URL(req.url);
      if (url.pathname.endsWith("/auth/refresh")) {
        refreshStarted();
        await new Promise<void>((r) => {
          releaseRefresh = r;
        });
        return json(200, { access_token: "stale-user-a-token" });
      }
      getCalls += 1;
      return new Response("expired", { status: 401 });
    });

    const client = createClient({
      baseUrl: "https://og.test",
      accessToken: "old-user-a",
      refreshToken: "ref-a",
      onSessionExpired: expired,
      fetch,
    });

    const staleReq = client.instances.get({ path: { instance: "ins_1" } });
    await refreshReady;

    client.session.accessToken = undefined;
    client.setTokens({ accessToken: "fresh-user-b", refreshToken: "ref-b" });

    releaseRefresh();
    await expect(staleReq).rejects.toBeInstanceOf(OpenGentApiError);

    expect(client.session.accessToken).toBe("fresh-user-b");
    expect(getCalls).toBe(1);
    expect(expired).not.toHaveBeenCalled();
  });

  it("never replays PATCH /me across a session switch on 503, network error, or post-refresh 503", async () => {
    const sentAuths: (string | null)[] = [];
    const { fetch: fetch503 } = mockFetch(async (req) => {
      sentAuths.push(req.headers.get("Authorization"));
      if (sentAuths.length === 1) {
        client503.setTokens({ accessToken: "tok-b" });
        return new Response("busy", { status: 503 });
      }
      return json(200, { user: { id: "usr_b" }, tenants: [] });
    });
    const client503 = createClient({
      baseUrl: "https://og.test",
      accessToken: "tok-a",
      retry: { attempts: 3, baseDelayMs: 1, maxDelayMs: 2 },
      fetch: fetch503,
    });
    await expect(client503.me.update({ body: { name: "A" } })).rejects.toBeInstanceOf(
      OpenGentApiError,
    );
    expect(sentAuths).toEqual(["Bearer tok-a"]);

    const netAuths: (string | null)[] = [];
    const { fetch: fetchNet } = mockFetch(async (req) => {
      netAuths.push(req.headers.get("Authorization"));
      clientNet.setTokens({ accessToken: "tok-b" });
      throw new TypeError("network down");
    });
    const clientNet = createClient({
      baseUrl: "https://og.test",
      accessToken: "tok-a",
      retry: { attempts: 3, baseDelayMs: 1, maxDelayMs: 2 },
      fetch: fetchNet,
    });
    await expect(clientNet.me.update({ body: { name: "A" } })).rejects.toThrow("network down");
    expect(netAuths).toEqual(["Bearer tok-a"]);

    const postAuths: (string | null)[] = [];
    let attempt = 0;
    const { fetch: fetchPost } = mockFetch(async (req) => {
      const url = new URL(req.url);
      if (url.pathname.endsWith("/auth/refresh")) {
        return json(200, { access_token: "tok-a-2" });
      }
      attempt += 1;
      postAuths.push(req.headers.get("Authorization"));
      if (attempt === 1) return new Response("expired", { status: 401 });
      clientPost.setTokens({ accessToken: "tok-b" });
      return new Response("busy", { status: 503 });
    });
    const clientPost = createClient({
      baseUrl: "https://og.test",
      accessToken: "tok-a-1",
      refreshToken: "ref-a",
      retry: { attempts: 3, baseDelayMs: 1, maxDelayMs: 2 },
      fetch: fetchPost,
    });
    await expect(clientPost.me.update({ body: { name: "A" } })).rejects.toBeInstanceOf(
      OpenGentApiError,
    );
    expect(postAuths).toEqual(["Bearer tok-a-1", "Bearer tok-a-2"]);
  });

  it("rejects cross-tab refresh cookie subject switch and clears stale body refreshToken on setTokens", async () => {
    const expired = vi.fn();
    const patchAuths: (string | null)[] = [];
    const { fetch } = mockFetch(async (req) => {
      const url = new URL(req.url);
      if (url.pathname.endsWith("/auth/refresh")) {
        return json(200, { access_token: fakeJwt("usr_b", "ses_1") });
      }
      patchAuths.push(req.headers.get("Authorization"));
      return new Response("expired", { status: 401 });
    });

    const client = createClient({
      baseUrl: "https://og.test",
      accessToken: fakeJwt("usr_a", "ses_1"),
      credentials: "include",
      onSessionExpired: expired,
      fetch,
    });

    await expect(client.me.update({ body: { name: "Admin A" } })).rejects.toBeInstanceOf(
      OpenGentApiError,
    );
    expect(patchAuths).toEqual([`Bearer ${fakeJwt("usr_a", "ses_1")}`]);
    expect(client.session.accessToken).toBeUndefined();
    expect(expired).toHaveBeenCalledTimes(1);

    const c2 = createClient({
      baseUrl: "https://og.test",
      accessToken: fakeJwt("usr_a", "ses_1"),
      refreshToken: "ogrt_old_a",
      fetch,
    });
    c2.setTokens({ accessToken: fakeJwt("usr_b", "ses_1") });
    expect(c2.session.refreshToken).toBeUndefined();

    let explicitRefreshCalls = 0;
    const explicitPatchAuths: (string | null)[] = [];
    const { fetch: explicitFetch } = mockFetch(async (req) => {
      const url = new URL(req.url);
      if (url.pathname.endsWith("/auth/refresh")) {
        explicitRefreshCalls += 1;
        return json(200, { access_token: fakeJwt("usr_b", "ses_1") });
      }
      explicitPatchAuths.push(req.headers.get("Authorization"));
      return new Response("expired", { status: 401 });
    });
    const c3 = createClient({
      baseUrl: "https://og.test",
      credentials: "include",
      fetch: explicitFetch,
    });
    await expect(
      c3.me.update({
        headers: { Authorization: `Bearer ${fakeJwt("usr_a", "ses_1")}` },
        body: { name: "Admin A" },
      }),
    ).rejects.toBeInstanceOf(OpenGentApiError);
    expect(explicitRefreshCalls).toBe(0);
    expect(explicitPatchAuths).toEqual([`Bearer ${fakeJwt("usr_a", "ses_1")}`]);

    const loginExpired = vi.fn();
    let loginRefreshCalls = 0;
    const { fetch: loginFetch } = mockFetch(async (req) => {
      const url = new URL(req.url);
      if (url.pathname.endsWith("/auth/refresh")) {
        loginRefreshCalls += 1;
        return new Response("unauthorized", { status: 401 });
      }
      return json(401, { error: { code: "INVALID_CREDENTIALS", message: "unauthorized" } });
    });
    const c4 = createClient({
      baseUrl: "https://og.test",
      credentials: "include",
      onSessionExpired: loginExpired,
      fetch: loginFetch,
    });
    await expect(
      c4.auth.login({
        body: { email: "a@acme.test", password: "wrong", device: "Web" },
      }),
    ).rejects.toMatchObject({ status: 401, code: "INVALID_CREDENTIALS" });
    await expect(c4.auth.verifyOIDCEmail({ body: { token: "bad" } })).rejects.toMatchObject({
      status: 401,
    });
    await expect(c4.auth.verifySignup({ body: { token: "bad" } })).rejects.toMatchObject({
      status: 401,
    });
    await expect(c4.auth.getOIDCVerificationInfo({ body: { token: "bad" } })).rejects.toMatchObject(
      { status: 401 },
    );
    await expect(
      c4.auth.exchangeNativeAuthorization({
        body: { code: "bad", code_verifier: "v", redirect_uri: "opengent://cb" },
      }),
    ).rejects.toMatchObject({ status: 401 });
    await expect(c4.desktopReleases.getPolicy()).rejects.toMatchObject({ status: 401 });
    await expect(c4.registry.issueToken()).rejects.toMatchObject({ status: 401 });
    await expect(c4.system.getHealth()).rejects.toMatchObject({ status: 401 });
    expect(loginRefreshCalls).toBe(0);
    expect(loginExpired).not.toHaveBeenCalled();

    const wireOrder: string[] = [];
    let refreshSignal: AbortSignal | undefined;
    let resolveAutoRefresh!: () => void;
    let autoRefreshStarted!: () => void;
    const autoRefreshReady = new Promise<void>((r) => {
      autoRefreshStarted = r;
    });
    const { fetch: serialFetch } = mockFetch(async (req) => {
      const url = new URL(req.url);
      expect(req.headers.has("X-OpenGent-Internal-Cookie-Lock")).toBe(false);
      if (url.pathname.endsWith("/auth/refresh")) {
        wireOrder.push("start:auto-refresh");
        refreshSignal = req.signal;
        autoRefreshStarted();
        await new Promise<void>((r) => {
          resolveAutoRefresh = r;
        });
        wireOrder.push("end:auto-refresh");
        return json(200, { access_token: fakeJwt("usr_a", "ses_1") });
      }
      if (url.pathname.endsWith("/auth/login")) {
        wireOrder.push("start:login-b");
        wireOrder.push("end:login-b");
        return json(200, { access_token: fakeJwt("usr_b", "ses_1"), must_change_password: false });
      }
      return new Response("expired", { status: 401 });
    });
    const c5 = createClient({
      baseUrl: "https://og.test",
      accessToken: fakeJwt("usr_a", "ses_1"),
      credentials: "include",
      fetch: serialFetch,
    });
    const staleCall = c5.instances.get({ path: { instance: "ins_1" } });
    await autoRefreshReady;

    const loginB = c5.login("b@acme.test", "secret-b");
    expect(refreshSignal?.aborted).toBe(true);
    await Promise.resolve();
    expect(wireOrder).toEqual(["start:auto-refresh"]);

    resolveAutoRefresh();
    await expect(staleCall).rejects.toBeInstanceOf(OpenGentApiError);
    await loginB;
    expect(wireOrder).toEqual([
      "start:auto-refresh",
      "end:auto-refresh",
      "start:login-b",
      "end:login-b",
    ]);
    expect(c5.session.accessToken).toBe(fakeJwt("usr_b", "ses_1"));

    const wireOrder2: string[] = [];
    let refreshSignal2: AbortSignal | undefined;
    let resolveAutoRefresh2!: () => void;
    let autoRefreshStarted2!: () => void;
    const autoRefreshReady2 = new Promise<void>((r) => {
      autoRefreshStarted2 = r;
    });
    const { fetch: serialFetch2 } = mockFetch(async (req) => {
      const url = new URL(req.url);
      expect(req.headers.has("X-OpenGent-Internal-Cookie-Lock")).toBe(false);
      if (url.pathname.endsWith("/auth/refresh")) {
        wireOrder2.push("start:auto-refresh");
        refreshSignal2 = req.signal;
        autoRefreshStarted2();
        await new Promise<void>((r) => {
          resolveAutoRefresh2 = r;
        });
        wireOrder2.push("end:auto-refresh");
        return json(200, { access_token: fakeJwt("usr_a", "ses_1") });
      }
      if (url.pathname.endsWith("/auth/login")) {
        wireOrder2.push("start:auth-login-b");
        wireOrder2.push("end:auth-login-b");
        return json(200, { access_token: fakeJwt("usr_b", "ses_1"), must_change_password: false });
      }
      return new Response("expired", { status: 401 });
    });
    const c6 = createClient({
      baseUrl: "https://og.test",
      accessToken: fakeJwt("usr_a", "ses_1"),
      credentials: "include",
      fetch: serialFetch2,
    });
    const staleCall2 = c6.instances.get({ path: { instance: "ins_1" } });
    await autoRefreshReady2;

    const directAuthLogin = c6.auth.login({
      body: { email: "b@acme.test", password: "secret-b", device: "Web" },
    });
    await Promise.resolve();
    expect(refreshSignal2?.aborted).toBe(true);
    expect(wireOrder2).toEqual(["start:auto-refresh"]);

    resolveAutoRefresh2();
    await expect(staleCall2).rejects.toBeInstanceOf(OpenGentApiError);
    await directAuthLogin;
    expect(wireOrder2).toEqual([
      "start:auto-refresh",
      "end:auto-refresh",
      "start:auth-login-b",
      "end:auth-login-b",
    ]);
    expect(c6.session.accessToken).toBeUndefined();
  });

  it("keeps memory aligned with latest committed login cookie when a queued login fails with 401", async () => {
    const tokA = fakeJwt("usr_a");
    const tokB = fakeJwt("usr_b");

    let resolveLoginB!: () => void;
    let loginBStarted!: () => void;
    const loginBReady = new Promise<void>((r) => {
      loginBStarted = r;
    });
    const wireOrder: string[] = [];
    const seenMeAuth: (string | null)[] = [];

    const { fetch } = mockFetch(async (req) => {
      const url = new URL(req.url);
      if (url.pathname.endsWith("/auth/login")) {
        const body = (await req.json()) as { email: string };
        if (body.email === "b@acme.test") {
          wireOrder.push("start:login-b");
          loginBStarted();
          await new Promise<void>((r) => {
            resolveLoginB = r;
          });
          wireOrder.push("end:login-b");
          return json(200, { access_token: tokB, must_change_password: false });
        }
        wireOrder.push("start:login-c");
        wireOrder.push("end:login-c");
        return json(401, { error: { code: "INVALID_CREDENTIALS", message: "bad credentials" } });
      }
      if (url.pathname.endsWith("/me")) {
        seenMeAuth.push(req.headers.get("Authorization"));
        return json(200, { user: { id: "usr_b" }, tenants: [] });
      }
      return new Response("not found", { status: 404 });
    });

    const client = createClient({
      baseUrl: "https://og.test",
      accessToken: tokA,
      credentials: "include",
      fetch,
    });

    const pB = client.login("b@acme.test", "good-pw");
    await loginBReady;
    const pC = client.login("c@acme.test", "wrong-pw");
    await Promise.resolve();
    expect(wireOrder).toEqual(["start:login-b"]);

    resolveLoginB();
    await expect(pB).resolves.toEqual({ accessToken: tokB, refreshToken: undefined });
    await expect(pC).rejects.toMatchObject({ status: 401, code: "INVALID_CREDENTIALS" });

    expect(wireOrder).toEqual(["start:login-b", "end:login-b", "start:login-c", "end:login-c"]);
    expect(client.session.accessToken).toBe(tokB);
    await client.me.get();
    expect(seenMeAuth).toEqual([`Bearer ${tokB}`]);
  });

  it("serializes raw GET OIDC callback behind in-flight auto-refresh, aborts refresh, and clears stale token", async () => {
    const wireOrder: string[] = [];
    let refreshSignal: AbortSignal | undefined;
    let resolveAutoRefresh!: () => void;
    let autoRefreshStarted!: () => void;
    const autoRefreshReady = new Promise<void>((r) => {
      autoRefreshStarted = r;
    });

    const { fetch } = mockFetch(async (req) => {
      const url = new URL(req.url);
      expect(req.headers.has("X-OpenGent-Internal-Cookie-Lock")).toBe(false);
      if (url.pathname.endsWith("/auth/refresh")) {
        wireOrder.push("start:auto-refresh");
        refreshSignal = req.signal;
        autoRefreshStarted();
        await new Promise<void>((r) => {
          resolveAutoRefresh = r;
        });
        wireOrder.push("end:auto-refresh");
        return json(200, { access_token: fakeJwt("usr_a") });
      }
      if (url.pathname === "/api/v1/auth/oidc/acme/callback") {
        wireOrder.push("start:oidc-callback");
        wireOrder.push("end:oidc-callback");
        return new Response(null, { status: 302, headers: { Location: "/admin" } });
      }
      return new Response("expired", { status: 401 });
    });

    const client = createClient({
      baseUrl: "https://og.test",
      accessToken: fakeJwt("usr_a"),
      credentials: "include",
      fetch,
    });

    const staleCall = client.instances.get({ path: { instance: "ins_1" } });
    await autoRefreshReady;

    const cbPromise = client.raw.GET("/auth/oidc/{tenant_slug}/callback", {
      params: { path: { tenant_slug: "acme" }, query: { code: "c1", state: "s1" } },
    });
    await Promise.resolve();
    expect(refreshSignal?.aborted).toBe(true);
    expect(wireOrder).toEqual(["start:auto-refresh"]);

    resolveAutoRefresh();
    await expect(staleCall).rejects.toBeInstanceOf(OpenGentApiError);
    await cbPromise;

    expect(wireOrder).toEqual([
      "start:auto-refresh",
      "end:auto-refresh",
      "start:oidc-callback",
      "end:oidc-callback",
    ]);
    expect(client.session.accessToken).toBeUndefined();
  });

  it("never deadlocks authCookieQueue if crypto.randomUUID throws or is unavailable", async () => {
    let loginCalls = 0;
    const { fetch } = mockFetch(async (req) => {
      const url = new URL(req.url);
      if (url.pathname.endsWith("/auth/login")) {
        loginCalls += 1;
        return json(200, { access_token: `tok-${loginCalls}`, must_change_password: false });
      }
      return new Response("not found", { status: 404 });
    });

    const client = createClient({
      baseUrl: "https://og.test",
      credentials: "include",
      fetch,
    });

    const spy = vi.spyOn(globalThis.crypto, "randomUUID").mockImplementationOnce(() => {
      throw new Error("randomUUID boom");
    });
    try {
      await expect(client.login("a@acme.test", "pw")).rejects.toThrow("randomUUID boom");
      await expect(client.login("b@acme.test", "pw")).resolves.toEqual({
        accessToken: "tok-1",
        refreshToken: undefined,
      });
      expect(loginCalls).toBe(1);
    } finally {
      spy.mockRestore();
    }

    const desc = Object.getOwnPropertyDescriptor(globalThis.crypto, "randomUUID");
    Object.defineProperty(globalThis.crypto, "randomUUID", {
      value: undefined,
      configurable: true,
      writable: true,
    });
    try {
      await expect(client.login("c@acme.test", "pw")).resolves.toEqual({
        accessToken: "tok-2",
        refreshToken: undefined,
      });
      expect(loginCalls).toBe(2);
    } finally {
      if (desc) Object.defineProperty(globalThis.crypto, "randomUUID", desc);
      else Reflect.deleteProperty(globalThis.crypto, "randomUUID");
    }
    expect(typeof globalThis.crypto.randomUUID).toBe("function");
  });

  it("clears stale tokens on login body-read error, blocks tokenless cookie auto-refresh, and never retries OIDC callback", async () => {
    const tokA = fakeJwt("usr_a");
    const tokB = fakeJwt("usr_b");

    let refreshCalls = 0;
    const seenMeAuths: (string | null)[] = [];
    let resolveLoginB!: () => void;
    let loginBStarted!: () => void;
    const loginBReady = new Promise<void>((r) => {
      loginBStarted = r;
    });
    const { fetch: fetch1 } = mockFetch(async (req) => {
      const url = new URL(req.url);
      if (url.pathname.endsWith("/auth/login")) {
        const body = (await req.json()) as { email: string };
        if (body.email === "b@acme.test") {
          loginBStarted();
          await new Promise<void>((r) => {
            resolveLoginB = r;
          });
          const brokenRes = new Response(
            new ReadableStream({
              start(controller) {
                controller.error(new TypeError("network stream interrupted"));
              },
            }),
            { status: 200, headers: { "Content-Type": "application/json" } },
          );
          return brokenRes;
        }
        return json(401, { error: { code: "INVALID_CREDENTIALS", message: "wrong pw" } });
      }
      if (url.pathname.endsWith("/auth/refresh")) {
        refreshCalls += 1;
        return json(200, { access_token: tokB });
      }
      if (url.pathname.endsWith("/me")) {
        seenMeAuths.push(req.headers.get("Authorization"));
        return json(401, { error: { code: "UNAUTHENTICATED", message: "missing token" } });
      }
      return new Response("not found", { status: 404 });
    });

    const c1 = createClient({
      baseUrl: "https://og.test",
      accessToken: tokA,
      credentials: "include",
      fetch: fetch1,
    });
    const pB = c1.login("b@acme.test", "pw-b");
    await loginBReady;
    const pC = c1.login("c@acme.test", "wrong-pw");
    resolveLoginB();
    await expect(pB).rejects.toThrow(TypeError);
    await expect(pC).rejects.toMatchObject({ status: 401 });
    expect(c1.session.accessToken).toBeUndefined();

    await expect(c1.me.update({ body: { name: "Hijack" } })).rejects.toMatchObject({ status: 401 });
    expect(seenMeAuths).toEqual([null]);
    expect(refreshCalls).toBe(0);
    expect(c1.session.accessToken).toBeUndefined();

    let resolveLoginB2!: () => void;
    let loginB2Started!: () => void;
    const loginB2Ready = new Promise<void>((r) => {
      loginB2Started = r;
    });
    const { fetch: fetch2 } = mockFetch(async (req) => {
      const body = (await req.json()) as { email: string };
      if (body.email === "b@acme.test") {
        loginB2Started();
        await new Promise<void>((r) => {
          resolveLoginB2 = r;
        });
        return json(200, { access_token: tokB, must_change_password: false });
      }
      return new Response(
        new ReadableStream({
          start(controller) {
            controller.error(new TypeError("truncated body C"));
          },
        }),
        { status: 200, headers: { "Content-Type": "application/json" } },
      );
    });
    const c2 = createClient({
      baseUrl: "https://og.test",
      accessToken: tokA,
      credentials: "include",
      fetch: fetch2,
    });
    const pB2 = c2.login("b@acme.test", "pw-b");
    await loginB2Ready;
    const pC2 = c2.login("c@acme.test", "pw-c");
    resolveLoginB2();
    await expect(pB2).resolves.toEqual({ accessToken: tokB, refreshToken: undefined });
    await expect(pC2).rejects.toThrow(TypeError);
    expect(c2.session.accessToken).toBeUndefined();

    let callbackAttempts = 0;
    const { fetch: fetch3 } = mockFetch(async () => {
      callbackAttempts += 1;
      if (callbackAttempts === 1) return new Response("landing error", { status: 500 });
      throw new TypeError("redirect landing network failure");
    });
    const c3 = createClient({
      baseUrl: "https://og.test",
      accessToken: tokA,
      credentials: "include",
      retry: { attempts: 3, baseDelayMs: 1, maxDelayMs: 2 },
      fetch: fetch3,
    });
    const cb500 = await c3.raw.GET("/auth/oidc/{tenant_slug}/callback", {
      params: { path: { tenant_slug: "acme" }, query: { code: "c1", state: "s1" } },
    });
    expect(cb500.response.status).toBe(500);
    expect(c3.session.accessToken).toBeUndefined();
    expect(callbackAttempts).toBe(1);

    c3.setTokens({ accessToken: tokA });
    await expect(
      c3.raw.GET("/auth/oidc/{tenant_slug}/callback", {
        params: { path: { tenant_slug: "acme" }, query: { code: "c2", state: "s2" } },
      }),
    ).rejects.toThrow("redirect landing network failure");
    expect(c3.session.accessToken).toBeUndefined();
    expect(callbackAttempts).toBe(2);

    const { fetch: fetch4 } = mockFetch(() => new Response(null, { status: 204 }));
    const c4 = createClient({
      baseUrl: "https://og.test",
      accessToken: tokA,
      credentials: "include",
      fetch: fetch4,
    });
    const spy = vi.spyOn(globalThis.crypto, "randomUUID").mockImplementationOnce(() => {
      throw new Error("lock boom");
    });
    try {
      await expect(c4.auth.logout({ body: {} })).rejects.toThrow("lock boom");
      expect(c4.session.accessToken).toBeUndefined();
      await expect(c4.auth.logout({ body: {} })).resolves.toBeUndefined();
    } finally {
      spy.mockRestore();
    }

    for (const kind of ["logout", "oidc-callback", "oidc-authorize"] as const) {
      let resolveB!: () => void;
      let bStarted!: () => void;
      const bReady = new Promise<void>((r) => {
        bStarted = r;
      });
      const patchAuths: (string | null)[] = [];
      const { fetch: fetch5 } = mockFetch(async (req) => {
        const url = new URL(req.url);
        if (url.pathname.endsWith("/auth/login")) {
          bStarted();
          await new Promise<void>((r) => {
            resolveB = r;
          });
          return json(200, { access_token: tokB, must_change_password: false });
        }
        if (url.pathname.endsWith("/me")) {
          patchAuths.push(req.headers.get("Authorization"));
          return json(401, { error: { code: "UNAUTHENTICATED", message: "missing" } });
        }
        return new Response(null, { status: 204 });
      });
      const c5 = createClient({
        baseUrl: "https://og.test",
        credentials: "include",
        fetch: fetch5,
      });
      const pLoginB = c5.login("b@acme.test", "pw-b");
      await bReady;

      const spyQueued = vi.spyOn(globalThis.crypto, "randomUUID").mockImplementationOnce(() => {
        throw new Error(`queued ${kind} nonce boom`);
      });
      try {
        const queuedOp =
          kind === "logout"
            ? c5.auth.logout({ body: {} })
            : kind === "oidc-callback"
              ? c5.raw.GET("/auth/oidc/{tenant_slug}/callback", {
                  params: { path: { tenant_slug: "acme" }, query: { code: "c", state: "s" } },
                })
              : c5.raw.GET("/auth/oidc/{tenant_slug}/authorize", {
                  params: { path: { tenant_slug: "acme" } },
                });
        resolveB();
        await expect(pLoginB).resolves.toEqual({ accessToken: tokB, refreshToken: undefined });
        await expect(queuedOp).rejects.toThrow(`queued ${kind} nonce boom`);
        expect(c5.session.accessToken).toBeUndefined();

        await expect(c5.me.update({ body: { name: "AfterFailedOp" } })).rejects.toMatchObject({
          status: 401,
        });
        expect(patchAuths).toEqual([null]);
      } finally {
        spyQueued.mockRestore();
      }
    }
  });

  it("injects Accept-Language from acceptLanguage option without overriding explicit headers", async () => {
    let lang = "zh-CN";
    const seen: (string | null)[] = [];
    const { fetch } = mockFetch((req) => {
      seen.push(req.headers.get("Accept-Language"));
      return json(200, instance);
    });
    const client = createClient({
      baseUrl: "https://og.test",
      accessToken: "tok-1",
      acceptLanguage: () => lang,
      fetch,
    });
    await client.instances.get({ path: { instance: "ins_1" } });
    lang = "en-US";
    await client.instances.get({ path: { instance: "ins_1" } });
    await client.instances.get({
      path: { instance: "ins_1" },
      headers: { "Accept-Language": "fr-FR" },
    });
    expect(seen).toEqual(["zh-CN", "en-US", "fr-FR"]);
  });

  it("sends expected_sid on auto-refresh and aborts replay on 409 SESSION_CHANGED or sid drift", async () => {
    const tokA1 = fakeJwt("usr_1", "ses_A");
    const tokA2SameUserNewSid = fakeJwt("usr_1", "ses_B");

    const refreshBodies: unknown[] = [];
    let writeCount = 0;
    const lockCalls: string[] = [];
    const onSessionChanged = vi.fn();
    const { fetch: fetch409 } = mockFetch(async (req) => {
      const path = new URL(req.url).pathname;
      if (path === "/api/v1/auth/refresh") {
        refreshBodies.push(await req.json());
        return json(409, { error: { code: "SESSION_CHANGED", message: "changed" } });
      }
      writeCount += 1;
      return json(401, { error: { code: "UNAUTHENTICATED", message: "expired" } });
    });
    const c1 = createClient({
      baseUrl: "https://og.test",
      credentials: "include",
      accessToken: tokA1,
      fetch: fetch409,
      onSessionChanged,
      withRefreshLock: async (fn) => {
        lockCalls.push("enter");
        try {
          return await fn();
        } finally {
          lockCalls.push("exit");
        }
      },
    });
    await expect(c1.me.update({ body: { name: "stale" } })).rejects.toMatchObject({ status: 401 });
    expect(refreshBodies).toEqual([{ expected_sid: "ses_A" }]);
    expect(writeCount).toBe(1);
    expect(lockCalls).toEqual(["enter", "exit"]);
    expect(onSessionChanged).toHaveBeenCalledOnce();
    expect(c1.session.accessToken).toBeUndefined();

    let writeCount2 = 0;
    const onSessionChanged2 = vi.fn();
    const { fetch: fetchSidDrift } = mockFetch(async (req) => {
      const path = new URL(req.url).pathname;
      if (path === "/api/v1/auth/refresh") {
        return json(200, {
          access_token: tokA2SameUserNewSid,
          token_type: "Bearer",
          expires_in: 900,
          must_change_password: false,
        });
      }
      writeCount2 += 1;
      return json(401, { error: { code: "UNAUTHENTICATED", message: "expired" } });
    });
    const c2 = createClient({
      baseUrl: "https://og.test",
      credentials: "include",
      accessToken: tokA1,
      fetch: fetchSidDrift,
      onSessionChanged: onSessionChanged2,
    });
    await expect(c2.me.update({ body: { name: "stale" } })).rejects.toMatchObject({ status: 401 });
    expect(writeCount2).toBe(1);
    expect(onSessionChanged2).toHaveBeenCalledOnce();
    expect(c2.session.accessToken).toBeUndefined();
  });

  it("raw getInstanceContentAccess respects per-request X-OpenGent-Tenant override and exposes support header", async () => {
    const seenTenants: (string | null)[] = [];
    const { fetch } = mockFetch((req) => {
      seenTenants.push(req.headers.get("X-OpenGent-Tenant"));
      return json(
        404,
        { error: { code: "NOT_FOUND", message: "missing" } },
        { "X-OpenGent-Content-Access": "1", "Cache-Control": "no-store" },
      );
    });
    const client = createClient({
      baseUrl: "https://og.test",
      accessToken: "tok",
      tenant: () => "tnt_current",
      fetch,
    });
    const { response, error } = await client.raw.GET("/instances/{instance}/content-access", {
      params: {
        path: { instance: "ins_1" },
        header: { "X-OpenGent-Tenant": "tnt_other" },
      },
    });
    expect(seenTenants).toEqual(["tnt_other"]);
    expect(response.status).toBe(404);
    expect(response.headers.get("X-OpenGent-Content-Access")).toBe("1");
    expect((error as { error?: { code?: string } })?.error?.code).toBe("NOT_FOUND");
  });

  it("AUTH-04: retains Bearer token snapshot on logout wire request while clearing memory token immediately", async () => {
    const seenAuthHeaders: (string | null)[] = [];
    const { fetch } = mockFetch((req) => {
      if (new URL(req.url).pathname.endsWith("/auth/logout")) {
        seenAuthHeaders.push(req.headers.get("Authorization"));
        return new Response(null, { status: 204 });
      }
      return json(200, {});
    });
    const client = createClient({
      baseUrl: "https://og.test",
      accessToken: "eyJhbGciOiJFZERTQSJ9.eyJzdWIiOiJ1c3JfMSIsInNpZCI6InNlc18xIn0.sig",
      fetch,
    });
    const logoutPromise = client.auth.logout({ body: {} });
    expect(client.session.accessToken).toBeUndefined();
    await logoutPromise;
    expect(seenAuthHeaders).toEqual([
      "Bearer eyJhbGciOiJFZERTQSJ9.eyJzdWIiOiJ1c3JfMSIsInNpZCI6InNlc18xIn0.sig",
    ]);
  });

  it("AUTH-04: non-cookie logout retains both Bearer and body refresh_token snapshot when access token may be expired", async () => {
    const seen: Array<{ auth: string | null; body: string }> = [];
    const { fetch } = mockFetch(async (req) => {
      if (new URL(req.url).pathname.endsWith("/auth/logout")) {
        seen.push({ auth: req.headers.get("Authorization"), body: await req.text() });
        return new Response(null, { status: 204 });
      }
      return json(200, {});
    });
    const client = createClient({
      baseUrl: "https://og.test",
      accessToken: "expired.access.token",
      refreshToken: "ogrt_valid_refresh_token_1234567890",
      fetch,
    });
    await client.auth.logout({ body: {} });
    expect(client.session.accessToken).toBeUndefined();
    expect(seen).toHaveLength(1);
    expect(seen[0]?.auth).toBe("Bearer expired.access.token");
    expect(JSON.parse(seen[0]?.body ?? "{}")).toEqual({
      refresh_token: "ogrt_valid_refresh_token_1234567890",
    });
  });

  it("preserves existing accessToken when verifySignup returns 200 pending_approval", async () => {
    const { fetch } = mockFetch((req) => {
      if (new URL(req.url).pathname.endsWith("/auth/signup:verify")) {
        return json(200, { status: "pending_approval", message: "awaiting admin review" });
      }
      return json(200, {});
    });
    const client = createClient({
      baseUrl: "https://og.test",
      credentials: "include",
      accessToken: "existing.active.token",
      fetch,
    });
    const res = await client.auth.verifySignup({ body: { token: "tok_123" } });
    expect((res as { status?: string }).status).toBe("pending_approval");
    expect(client.session.accessToken).toBe("existing.active.token");
  });

  it("clears existing accessToken when verifySignup returns 200 approved without access_token", async () => {
    const { fetch } = mockFetch((req) => {
      if (new URL(req.url).pathname.endsWith("/auth/signup:verify")) {
        return json(200, { status: "approved", tenant_slug: "acme" });
      }
      return json(200, {});
    });
    const client = createClient({
      baseUrl: "https://og.test",
      credentials: "include",
      accessToken: "previous.user.token",
      fetch,
    });
    const res = await client.auth.verifySignup({ body: { token: "tok_456" } });
    expect((res as { status?: string }).status).toBe("approved");
    expect(client.session.accessToken).toBeUndefined();
  });

  it("serializes direct cookie-auth operations and client.login through withRefreshLock", async () => {
    const events: string[] = [];
    let releaseLock!: () => void;
    let locked = false;
    const withRefreshLock = async <T>(fn: () => Promise<T>): Promise<T> => {
      events.push("lock:wait");
      while (locked) {
        await new Promise<void>((r) => {
          releaseLock = r;
        });
      }
      locked = true;
      events.push("lock:enter");
      try {
        return await fn();
      } finally {
        locked = false;
        events.push("lock:exit");
        releaseLock?.();
      }
    };
    const { fetch } = mockFetch((req) => {
      const path = new URL(req.url).pathname;
      events.push(`fetch:${path}`);
      if (path.endsWith("/auth/logout")) return new Response(null, { status: 204 });
      if (path.endsWith("/auth/login")) {
        return json(200, {
          access_token: "a-new",
          token_type: "Bearer",
          expires_in: 900,
          must_change_password: false,
        });
      }
      return json(200, {});
    });
    const client = createClient({
      baseUrl: "https://og.test",
      credentials: "include",
      accessToken: "a-old",
      withRefreshLock,
      fetch,
    });
    await client.auth.logout({ body: {} });
    await client.login("a@example.com", "pw");
    expect(events).toEqual([
      "lock:wait",
      "lock:enter",
      "fetch:/api/v1/auth/logout",
      "lock:exit",
      "lock:wait",
      "lock:enter",
      "fetch:/api/v1/auth/login",
      "lock:exit",
    ]);
  });
});

describe("request deadlines and upload replay", () => {
  const stalled: typeof fetch = async (input) => {
    const signal = (input as Request).signal;
    return new Promise<Response>((_, reject) => {
      if (signal.aborted) reject(signal.reason);
      else signal.addEventListener("abort", () => reject(signal.reason), { once: true });
    });
  };

  it("bounds normal requests, direct refresh and automatic refresh", async () => {
    const baseUrl = "https://og.test";
    const client = createClient({ baseUrl, fetch: stalled, timeoutMs: 20 });
    await expect(client.projects.list()).rejects.toMatchObject({ name: "TimeoutError" });
    await expect(client.auth.refreshToken({ body: {} })).rejects.toMatchObject({
      name: "TimeoutError",
    });
    const auto = createClient({
      baseUrl,
      accessToken: "old",
      credentials: "include",
      refreshTimeoutMs: 20,
      fetch: async (input) =>
        (input as Request).url.endsWith("/auth/refresh") ? stalled(input) : json(401, {}),
    });
    await expect(auto.projects.list()).rejects.toMatchObject({ name: "TimeoutError" });
    expect(auto.session.accessToken).toBe("old");
  });

  it("preserves caller cancellation without AbortSignal.any", async () => {
    const any = Object.getOwnPropertyDescriptor(AbortSignal, "any")!;
    Object.defineProperty(AbortSignal, "any", { ...any, value: undefined });
    try {
      const client = createClient({ baseUrl: "https://og.test", fetch: stalled, timeoutMs: 50 });
      const ac = new AbortController();
      const request = client.projects.list({ signal: ac.signal });
      ac.abort();
      await expect(request).rejects.toMatchObject({ name: "AbortError" });
      await expect(client.projects.list()).rejects.toMatchObject({ name: "TimeoutError" });
    } finally {
      Object.defineProperty(AbortSignal, "any", any);
    }
  });

  it("respects opt-out and long-lived event streams", async () => {
    const timeout = vi.spyOn(AbortSignal, "timeout");
    try {
      const baseUrl = "https://og.test";
      const fetch = async () => json(200, { items: [] });
      await createClient({ baseUrl, fetch, timeoutMs: 0 }).projects.list();
      await createClient({ baseUrl, fetch }).session.send(
        new Request(baseUrl + "/api/v1/events/stream"),
      );
      expect(timeout).not.toHaveBeenCalled();
    } finally {
      timeout.mockRestore();
    }
  });

  it("never clones or replays a 10 MiB or streaming upload, even on an idempotent path", async () => {
    const clone = vi.spyOn(Request.prototype, "clone");
    const fetch = vi.fn(async () => json(503, {}));
    try {
      const baseUrl = "https://og.test";
      const client = createClient({ baseUrl, accessToken: "old", credentials: "include", fetch });
      const bytes = new ArrayBuffer(10 * 1024 * 1024);
      const form = new FormData();
      form.append("file", new Blob(["zip"]));
      const bodies = [
        bytes,
        new Blob([bytes], { type: "application/zip" }),
        form,
        new ReadableStream({
          start(c) {
            c.close();
          },
        }),
      ];
      for (const body of bodies) {
        const request = new Request(baseUrl + "/api/v1/instances/ins_1:start", {
          method: "POST",
          body,
          duplex: "half",
        } as RequestInit);
        expect((await client.session.send(request)).status).toBe(503);
      }
      expect(fetch).toHaveBeenCalledTimes(bodies.length);
      expect(clone).not.toHaveBeenCalled();
    } finally {
      clone.mockRestore();
    }
  });
});

describe("transfer and authentication deadlines", () => {
  const baseUrl = "https://og.test";
  const pause = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms));

  it("does not interrupt an export body after headers or a slow multipart upload", async () => {
    const client = createClient({
      baseUrl,
      timeoutMs: 10,
      fetch: async (input) => {
        const req = input as Request;
        if (req.method === "GET")
          return new Response(
            new ReadableStream({
              async start(controller) {
                await pause(35);
                if (req.signal.aborted) controller.error(req.signal.reason);
                else {
                  controller.enqueue(new TextEncoder().encode("csv"));
                  controller.close();
                }
              },
            }),
          );
        await pause(35);
        req.signal.throwIfAborted();
        return json(200, {});
      },
    });
    const exported = await client.raw.GET("/usage/report/export", {
      params: { header: { "X-OpenGent-Tenant": "acme" }, query: { group_by: "project" } },
      parseAs: "blob",
    });
    expect(exported.data).toBeInstanceOf(Blob);
    expect(await (exported.data as unknown as Blob).text()).toBe("csv");
    const form = new FormData();
    form.append("file", new Blob(["payload"]));
    const upload = (signal?: AbortSignal) =>
      client.session.send(
        new Request(baseUrl + "/api/v1/artifacts", { method: "POST", body: form, signal }),
      );
    expect((await upload()).ok).toBe(true);
    const cancel = new AbortController();
    const pending = upload(cancel.signal);
    cancel.abort();
    await expect(pending).rejects.toMatchObject({ name: "AbortError" });
  });

  it("stops a 20ms waiter without cancelling the shared refresh or replaying it", async () => {
    const token = fakeJwt("same");
    let unlocked = false;
    let refreshes = 0;
    const calls: string[] = [];
    let releaseLock!: () => void;
    const lockGate = new Promise<void>((resolve) => {
      releaseLock = resolve;
    });
    const client = createClient({
      baseUrl,
      timeoutMs: 20,
      refreshTimeoutMs: 500,
      credentials: "include",
      accessToken: token,
      withRefreshLock: async (run) => {
        await lockGate;
        unlocked = true;
        return run();
      },
      fetch: async (input) => {
        const request = input as Request;
        if (request.url.endsWith("/auth/refresh")) {
          refreshes++;
          return json(200, { access_token: token + "2" });
        }
        calls.push(new URL(request.url).pathname);
        return json(unlocked ? 200 : 401, {});
      },
    });
    const first = client.projects.list();
    const survivor = client.session.send(new Request(baseUrl + "/api/v1/usage/report/export"));
    await expect(first).rejects.toMatchObject({ name: "TimeoutError" });
    expect(unlocked).toBe(false);
    releaseLock();
    expect((await survivor).status).toBe(200);
    expect(refreshes).toBe(1);
    expect(calls.filter((path) => path.endsWith("/projects"))).toHaveLength(1);
    expect(calls).toHaveLength(3);
  });

  it.each(["abort", "epoch"])("discards late login bodies after %s", async (mode) => {
    const lock = new AbortController();
    let body!: ReadableStreamDefaultController<Uint8Array>;
    let entered!: () => void;
    const ready = new Promise<void>((resolve) => {
      entered = resolve;
    });
    const onTokens = vi.fn();
    const client = createClient({
      baseUrl,
      onTokens,
      withRefreshLock: (run) => run(lock.signal),
      fetch: async () =>
        new Response(
          new ReadableStream({
            start(controller) {
              body = controller;
              entered();
            },
          }),
        ),
    });
    const login = client.login("user@example.com", "pw");
    await ready;
    if (mode === "abort") lock.abort();
    else client.session.invalidateSession();
    const epoch = client.session.currentEpoch;
    body.enqueue(new TextEncoder().encode(JSON.stringify({ access_token: "late" })));
    body.close();
    if (mode === "abort") await expect(login).rejects.toMatchObject({ name: "AbortError" });
    else await login;
    expect(onTokens).not.toHaveBeenCalled();
    expect(client.session.accessToken).toBeUndefined();
    expect(client.session.currentEpoch).toBe(epoch);
  });

  it("cleans fallback deadlines on body completion and cancellation", async () => {
    const any = Object.getOwnPropertyDescriptor(AbortSignal, "any")!;
    Object.defineProperty(AbortSignal, "any", { ...any, value: undefined });
    vi.useFakeTimers();
    try {
      let body!: ReadableStreamDefaultController<Uint8Array>;
      const client = createClient({
        baseUrl,
        fetch: async () =>
          new Response(
            new ReadableStream({
              start(controller) {
                body = controller;
              },
            }),
          ),
      });
      for (const cancel of [false, true]) {
        const request = new Request(baseUrl + "/api/v1/projects");
        const remove = vi.spyOn(request.signal, "removeEventListener");
        const response = await client.session.send(request);
        expect(vi.getTimerCount()).toBe(1);
        if (cancel) await response.body?.cancel();
        else {
          body.close();
          await response.text();
        }
        expect(vi.getTimerCount()).toBe(0);
        expect(remove).toHaveBeenCalledWith("abort", expect.any(Function));
      }
    } finally {
      vi.useRealTimers();
      Object.defineProperty(AbortSignal, "any", any);
    }
  });
});

it("aborts an automatic refresh with delayed body without committing tokens or advancing the epoch", async () => {
  const lock = new AbortController();
  const onTokens = vi.fn();
  let entered!: () => void;
  const ready = new Promise<void>((resolve) => {
    entered = resolve;
  });
  let body!: ReadableStreamDefaultController<Uint8Array>;
  const token = fakeJwt("original");
  const client = createClient({
    baseUrl: "https://og.test",
    credentials: "include",
    accessToken: token,
    onTokens,
    withRefreshLock: (run) => run(lock.signal),
    fetch: async (input) =>
      (input as Request).url.endsWith("/auth/refresh")
        ? new Response(
            new ReadableStream({
              start(controller) {
                body = controller;
                entered();
              },
            }),
          )
        : json(401, {}),
  });
  const epoch = client.session.currentEpoch;
  const request = client.projects.list();
  await ready;
  lock.abort(new DOMException("Lock expired", "TimeoutError"));
  body.enqueue(new TextEncoder().encode(JSON.stringify({ access_token: token + "2" })));
  body.close();
  await expect(request).rejects.toMatchObject({ name: "TimeoutError" });
  expect(onTokens).not.toHaveBeenCalled();
  expect(client.session.currentEpoch).toBe(epoch);
  expect(client.session.accessToken).toBe(token);
});

describe.each(["cookie queue", "cross-tab lock", "HTTP response"])(
  "login waiting for %s",
  (stage) => {
    it.each(["invalidateSession", "setTokens"])(
      "preserves the session after %s",
      async (change) => {
        let release!: () => void;
        const gate = new Promise<void>((resolve) => {
          release = resolve;
        });
        let entered!: () => void;
        const ready = new Promise<void>((resolve) => {
          entered = resolve;
        });
        const wait = () => {
          entered();
          return gate;
        };
        const onTokens = vi.fn();
        const fetch = vi.fn(async () => {
          if (stage === "HTTP response") await wait();
          return json(200, { access_token: "stale", refresh_token: "stale-refresh" });
        });
        const client = createClient({
          baseUrl: "https://og.test",
          onTokens,
          fetch,
          withRefreshLock: async (run) => {
            if (stage === "cross-tab lock") await wait();
            return run();
          },
        });
        const queued = stage === "cookie queue" ? client.session.runCookieAuth(wait) : undefined;
        const login = client.login("user@example.com", "pw");
        await ready;
        if (change === "invalidateSession") client.session.invalidateSession();
        else client.setTokens({ accessToken: "new", refreshToken: "new-refresh" });
        const epoch = client.session.currentEpoch;
        onTokens.mockClear();
        release();
        await queued;
        if (stage === "HTTP response") await login;
        else await expect(login).rejects.toMatchObject({ name: "AbortError" });
        expect(fetch).toHaveBeenCalledTimes(stage === "HTTP response" ? 1 : 0);
        expect(onTokens).not.toHaveBeenCalled();
        expect(client.session.currentEpoch).toBe(epoch);
        expect(client.session.accessToken).toBe(change === "setTokens" ? "new" : undefined);
        expect(client.session.refreshToken).toBe(
          change === "setTokens" ? "new-refresh" : undefined,
        );
      },
    );
  },
);

it("commits two queued logins in order when no external session change intervenes", async () => {
  const onTokens = vi.fn();
  const fetch = vi
    .fn()
    .mockResolvedValueOnce(json(200, { access_token: "first" }))
    .mockResolvedValueOnce(json(200, { access_token: "second" }));
  const client = createClient({ baseUrl: "https://og.test", fetch, onTokens });
  await Promise.all([
    client.login("first@example.com", "pw"),
    client.login("second@example.com", "pw"),
  ]);
  expect(onTokens.mock.calls.map(([tokens]) => tokens.accessToken)).toEqual(["first", "second"]);
  expect(client.session.accessToken).toBe("second");
});
