import createFetchClient, { type Client } from "openapi-fetch";

import { OpenGentApiError } from "./errors";
import { idempotentWrites } from "./gen/idempotency";
import { operations } from "./gen/operations";
import type { paths } from "./gen/schema";
import type { Resources } from "./types";
import { SDK_VERSION } from "./version";

/** 新的令牌（登录或刷新后）。 */
export type Tokens = { accessToken: string; refreshToken?: string };

export type ClientOptions = {
  /** 平台地址（不含 /api/v1）；默认读取环境变量 OPENGENT_BASE_URL。 */
  baseUrl?: string;
  /** 服务账号的 API Key（作为 Bearer 发送，不刷新）；默认读取 OPENGENT_API_KEY。 */
  apiKey?: string;
  /** 用户的 Access Token。 */
  accessToken?: string;
  /** Refresh Token（`refresh_token_delivery: body` 时由客户端自行保存）。 */
  refreshToken?: string;
  /** 浏览器中 Refresh Token 在 HttpOnly Cookie 中时设为 "include"，刷新请求会携带 Cookie。 */
  credentials?: RequestCredentials;
  /** 当前租户（ID 或 slug），注入 X-OpenGent-Tenant；可以是函数（例如从路由读取）。默认读取 OPENGENT_TENANT。 */
  tenant?: string | (() => string | undefined);
  /** 登录或刷新得到新令牌时回调，用于持久化。 */
  onTokens?: (tokens: Tokens) => void;
  /** 刷新失败（会话已失效）时回调。 */
  onSessionExpired?: () => void;
  /** 自定义 fetch（测试或特殊运行环境）。 */
  fetch?: typeof fetch;
  /**
   * 重试：网络错误与 429 / 502 / 503 / 504，只对 GET / HEAD，或契约声明了 Idempotency-Key 且带着它的写请求。
   */
  retry?: { attempts?: number; baseDelayMs?: number; maxDelayMs?: number };
  /**
   * 为契约声明了 Idempotency-Key 的已认证写请求自动生成幂等键（默认开启），重试时复用同一个，写请求不会重复执行。公开写接口
   * 与返回一次性凭据的接口（个人 API Token、服务账号 Key、注册令牌、Gateway 票据、实例配对、创建租户等）不声明，服务端不
   * 重放它们：不附加幂等键，即使调用方显式提供也不自动重试。
   */
  autoIdempotency?: boolean;
};

export const API_PREFIX = "/api/v1";
const TENANT_HEADER = "X-OpenGent-Tenant";
const RETRY_STATUS = new Set([429, 502, 503, 504]);
const IDEMPOTENT_WRITES = idempotentWrites.map(([method, template]) => ({
  method,
  pattern: new RegExp(
    `^${template
      .split(/\{[^}]+\}/)
      .map((part) => part.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"))
      .join("[^/]+")}$`,
  ),
}));

function supportsIdempotency(req: Request): boolean {
  const { pathname } = new URL(req.url);
  const i = pathname.indexOf(`${API_PREFIX}/`);
  if (i < 0) return false;
  const path = pathname.slice(i + API_PREFIX.length);
  return IDEMPOTENT_WRITES.some((w) => w.method === req.method && w.pattern.test(path));
}

function env(name: string): string | undefined {
  const p = (globalThis as { process?: { env?: Record<string, string | undefined> } }).process;
  return p?.env?.[name] || undefined;
}

const sleep = (ms: number, signal?: AbortSignal | null) =>
  new Promise<void>((resolve, reject) => {
    if (signal?.aborted) return reject(signal.reason);
    const onAbort = () => {
      clearTimeout(t);
      reject(signal?.reason);
    };
    const t = setTimeout(() => {
      signal?.removeEventListener("abort", onAbort);
      resolve();
    }, ms);
    signal?.addEventListener("abort", onAbort, { once: true });
  });

/** 内部状态：令牌、租户与底层 fetch，供封装层（分页、等待、事件流）共用。 */
export class Session {
  accessToken?: string;
  refreshToken?: string;
  private refreshing?: Promise<boolean>;
  readonly baseUrl: string;
  readonly fetch: typeof fetch;

  constructor(readonly options: ClientOptions) {
    const base = options.baseUrl ?? env("OPENGENT_BASE_URL");
    if (!base)
      throw new Error("OpenGent baseUrl is required (option baseUrl or OPENGENT_BASE_URL)");
    this.baseUrl = base.replace(/\/+$/, "");
    this.accessToken = options.accessToken ?? options.apiKey ?? env("OPENGENT_API_KEY");
    this.refreshToken = options.refreshToken;
    const f = options.fetch ?? globalThis.fetch;
    this.fetch = (input, init) => f(input, init);
  }

  tenant(): string | undefined {
    const t = this.options.tenant ?? env("OPENGENT_TENANT");
    return typeof t === "function" ? t() : t;
  }

  setTokens(tokens: Tokens): void {
    this.accessToken = tokens.accessToken;
    if (tokens.refreshToken) this.refreshToken = tokens.refreshToken;
    this.options.onTokens?.(tokens);
  }

  private canRefresh(): boolean {
    return (
      !this.options.apiKey && (Boolean(this.refreshToken) || this.options.credentials === "include")
    );
  }

  /** 补充认证、租户与客户端标识。已显式设置的请求头不覆盖。 */
  decorate(req: Request): Request {
    const headers = new Headers(req.headers);
    if (this.accessToken && !headers.has("Authorization"))
      headers.set("Authorization", `Bearer ${this.accessToken}`);
    const tenant = this.tenant();
    if (tenant && !headers.has(TENANT_HEADER)) headers.set(TENANT_HEADER, tenant);
    // 浏览器禁止设置 User-Agent，改用自定义头标识 SDK。
    headers.set("X-OpenGent-Client", `opengent-sdk-typescript/${SDK_VERSION}`);
    if (typeof (globalThis as { window?: unknown }).window === "undefined") {
      headers.set("User-Agent", `opengent-sdk-typescript/${SDK_VERSION}`);
    }
    return new Request(req, { headers, credentials: this.options.credentials ?? req.credentials });
  }

  /** 发送请求：按需刷新令牌（401 时刷新一次后重试），并对幂等请求按退避重试。 */
  async send(request: Request): Promise<Response> {
    const idempotentSupported = supportsIdempotency(request);
    const hasAuth = Boolean(
      this.accessToken ||
        this.options.credentials === "include" ||
        request.headers.has("Authorization"),
    );
    const original = hasAuth ? this.withIdempotencyKey(request, idempotentSupported) : request;
    const isRefresh = new URL(original.url).pathname.endsWith(`${API_PREFIX}/auth/refresh`);
    const canRetryAuth = !isRefresh && this.canRefresh();
    // 第一次发送会消耗请求体，保留一份用于刷新令牌后的重试。
    const spare = canRetryAuth ? original.clone() : undefined;
    const used = this.accessToken;
    const res = await this.withRetry(original, idempotentSupported);
    if (res.status !== 401 || !spare) return res;
    if (!(await this.refresh(used))) return res;
    void res.body?.cancel().catch(() => undefined);
    spare.headers.delete("Authorization");
    return this.withRetry(spare, idempotentSupported);
  }

  private withIdempotencyKey(req: Request, idempotentSupported: boolean): Request {
    if (
      this.options.autoIdempotency === false ||
      req.headers.has("Idempotency-Key") ||
      !idempotentSupported
    )
      return req;
    const headers = new Headers(req.headers);
    headers.set("Idempotency-Key", crypto.randomUUID());
    return new Request(req, { headers });
  }

  private async withRetry(req: Request, idempotentSupported: boolean): Promise<Response> {
    const { attempts = 3, baseDelayMs = 200, maxDelayMs = 5000 } = this.options.retry ?? {};
    const retryable =
      req.method === "GET" ||
      req.method === "HEAD" ||
      (req.headers.has("Idempotency-Key") && idempotentSupported);
    for (let attempt = 1; ; attempt++) {
      const last = !retryable || attempt >= attempts;
      try {
        const res = await this.fetch(this.decorate(last ? req : req.clone()));
        if (last || !RETRY_STATUS.has(res.status)) return res;
        void res.body?.cancel().catch(() => undefined);
        const after = Number(res.headers.get("Retry-After"));
        const delayMs =
          Number.isFinite(after) && after > 0
            ? Math.min(after, 60) * 1000
            : Math.min(maxDelayMs, baseDelayMs * 2 ** (attempt - 1)) * (0.5 + Math.random() * 0.5);
        await sleep(delayMs, req.signal);
      } catch (err) {
        if (last || req.signal?.aborted) throw err;
        const delayMs =
          Math.min(maxDelayMs, baseDelayMs * 2 ** (attempt - 1)) * (0.5 + Math.random() * 0.5);
        await sleep(delayMs, req.signal);
      }
    }
  }

  // 并发 401 共用单次刷新；若令牌已被其他请求更新则直接重试。
  private refresh(used: string | undefined): Promise<boolean> {
    if (this.accessToken && this.accessToken !== used) return Promise.resolve(true);
    this.refreshing ??= (async () => {
      try {
        const body = this.refreshToken
          ? JSON.stringify({ refresh_token: this.refreshToken })
          : "{}";
        const res = await this.fetch(
          new Request(`${this.baseUrl}${API_PREFIX}/auth/refresh`, {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body,
            credentials: this.options.credentials,
          }),
        );
        if (!res.ok) {
          void res.body?.cancel().catch(() => undefined);
          if (res.status === 401 || res.status === 403) {
            this.accessToken = undefined;
            this.options.onSessionExpired?.();
          }
          return false;
        }
        const t = (await res.json()) as { access_token: string; refresh_token?: string };
        this.setTokens({ accessToken: t.access_token, refreshToken: t.refresh_token });
        return true;
      } finally {
        this.refreshing = undefined;
      }
    })();
    return this.refreshing;
  }
}

type RawRequest = (
  method: string,
  path: string,
  init: Record<string, unknown>,
) => Promise<{ data?: unknown; error?: unknown; response: Response }>;

type CallInit = {
  path?: Record<string, unknown>;
  query?: Record<string, unknown>;
  headers?: Record<string, string>;
  body?: unknown;
  signal?: AbortSignal;
};

/** OpenGent 平台客户端。 */
export type OpenGentClient = Resources & {
  /** 底层的 openapi-fetch 客户端（已带认证、租户与重试）。 */
  readonly raw: Client<paths>;
  /** 内部会话（令牌与租户），供封装层使用。 */
  readonly session: Session;
  /** 以邮箱与密码登录（令牌以响应体下发并保存在客户端中）。 */
  login(email: string, password: string, device?: string): Promise<Tokens>;
  /** 设置令牌（例如从持久化存储恢复）。 */
  setTokens(tokens: Tokens): void;
};

/** 创建客户端。 */
export function createClient(options: ClientOptions = {}): OpenGentClient {
  const session = new Session(options);
  const raw = createFetchClient<paths>({
    baseUrl: `${session.baseUrl}${API_PREFIX}`,
    fetch: (req: Request) => session.send(req),
  });
  const request = (raw.request as unknown as RawRequest).bind(raw);

  const call = async (method: string, path: string, init: CallInit = {}): Promise<unknown> => {
    const { data, error, response } = await request(method, path, {
      params: { path: init.path, query: init.query, header: init.headers },
      body: init.body,
      signal: init.signal,
    });
    if (error !== undefined || !response.ok)
      throw await OpenGentApiError.fromResponse(response, error);
    return data;
  };

  const resources = {} as Record<string, Record<string, (args?: CallInit) => Promise<unknown>>>;
  for (const [ns, methods] of Object.entries(operations)) {
    const group: Record<string, (args?: CallInit) => Promise<unknown>> = {};
    for (const [name, def] of Object.entries(methods)) {
      group[name] = (args?: CallInit) => call(def.method, def.path, args);
    }
    resources[ns] = group;
  }

  const client = Object.assign(resources as unknown as Resources, {
    raw,
    session,
    setTokens: (t: Tokens) => session.setTokens(t),
    async login(email: string, password: string, device?: string): Promise<Tokens> {
      const res = (await call("post", "/auth/login", {
        body: {
          email,
          password,
          device,
          refresh_token_delivery: options.credentials === "include" ? "cookie" : "body",
        },
      })) as { access_token: string; refresh_token?: string };
      const tokens = { accessToken: res.access_token, refreshToken: res.refresh_token };
      session.setTokens(tokens);
      return tokens;
    },
  });
  return client;
}
