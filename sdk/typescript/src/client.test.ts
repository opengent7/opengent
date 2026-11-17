import { describe, expect, it, vi } from "vite-plus/test";

import {
  collect,
  createClient,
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
        });
      if (n === 2)
        return new Response(
          sse('id: 8\nevent: operation.updated\ndata: {"status":"succeeded"}\n\n'),
          { status: 200 },
        );
      return json(404, { error: { code: "NOT_FOUND", message: "tenant" } });
    });
    const client = createClient({ baseUrl: "https://og.test", tenant: "acme", fetch });
    const got: string[] = [];
    const err = await (async () => {
      for await (const e of streamEvents(client, { scope: "tenant" }))
        got.push(`${e.id}:${e.type}`);
    })().catch((e: unknown) => e);
    expect(got).toEqual(["7:instance.updated", "8:operation.updated"]);
    expect(err).toMatchObject({ code: "NOT_FOUND" });
    expect(calls[1]!.headers.get("Last-Event-ID")).toBe("7");
    expect(calls[2]!.headers.get("Last-Event-ID")).toBe("8");
    expect(new URL(calls[0]!.url).search).toBe("?scope=tenant");
  });
});
