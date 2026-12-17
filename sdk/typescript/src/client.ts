import createFetchClient, { type Client } from "openapi-fetch";

import { OpenGentApiError } from "./errors";
import { idempotentWrites, publicOperations, refreshCookieOperations } from "./gen/idempotency";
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
  /** 请求语言（注入 Accept-Language）；可以是函数（例如从应用内 i18n 状态读取）。 */
  acceptLanguage?: string | (() => string | undefined);
  /** 登录或刷新得到新令牌时回调，用于持久化。 */
  onTokens?: (tokens: Tokens) => void;
  /** 刷新失败（会话已失效）时回调。 */
  onSessionExpired?: () => void;
  /** 跨标签页或外部切换了同源会话（409 SESSION_CHANGED 或 (sub, sid) 漂移）时回调；未提供时回退到 onSessionExpired。 */
  onSessionChanged?: () => void;
  /** 浏览器跨标签页互斥锁（如 navigator.locks("opengent:platform-refresh")），包裹 SDK 内部 401 自动刷新。 */
  withRefreshLock?: <T>(fn: () => Promise<T>) => Promise<T>;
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

function compileOperationMatchers(list: readonly (readonly [string, string])[]) {
  return list.map(([method, template]) => ({
    method,
    pattern: new RegExp(
      `^${template
        .split(/\{[^}]+\}/)
        .map((part) => part.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"))
        .join("[^/]+")}$`,
    ),
  }));
}

function apiPathOf(urlStr: string): string | undefined {
  const { pathname } = new URL(urlStr);
  const i = pathname.indexOf(`${API_PREFIX}/`);
  if (i < 0) return undefined;
  return pathname.slice(i + API_PREFIX.length);
}

/** 契约声明了 security: [] 的全部公开/无会话操作：返回 401 时绝不自动刷新会话或触发 onSessionExpired。 */
const PUBLIC_OPERATIONS = compileOperationMatchers(publicOperations);
const IDEMPOTENT_WRITES = compileOperationMatchers(idempotentWrites);
/** 契约声明通过 Set-Cookie 写入或清除 __Host-og_refresh 的认证操作（含 POST 与 GET OIDC 回调）。 */
const REFRESH_COOKIE_OPERATIONS = compileOperationMatchers(refreshCookieOperations);

function isPublicOperation(req: Request): boolean {
  const path = apiPathOf(req.url);
  if (!path) return false;
  const method = req.method.toUpperCase();
  return PUBLIC_OPERATIONS.some((o) => o.method === method && o.pattern.test(path));
}

function supportsIdempotency(req: Request): boolean {
  const path = apiPathOf(req.url);
  if (!path) return false;
  const method = req.method.toUpperCase();
  return IDEMPOTENT_WRITES.some((w) => w.method === method && w.pattern.test(path));
}

function isRefreshCookieOperation(req: Request): boolean {
  const path = apiPathOf(req.url);
  if (!path) return false;
  const method = req.method.toUpperCase();
  return REFRESH_COOKIE_OPERATIONS.some((o) => o.method === method && o.pattern.test(path));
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

/** JWT payload 中的主体与会话族标识（无签名校验，仅用于客户端防串号；真实鉴权完全由服务端负责）。 */
export type JwtIdentity = { sub?: string; sid?: string };

/** 从无签名校验的 JWT payload 读取 (sub, sid)，仅用于同会话防串号。 */
export function jwtIdentity(token: string | undefined): JwtIdentity {
  if (!token) return {};
  const parts = token.split(".");
  if (parts.length !== 3 || !parts[1]) return {};
  try {
    const b64 = parts[1].replace(/-/g, "+").replace(/_/g, "/");
    const padded = b64 + "=".repeat((4 - (b64.length % 4)) % 4);
    const bytes = Uint8Array.from(atob(padded), (c) => c.charCodeAt(0));
    const jsonStr = new TextDecoder().decode(bytes);
    const payload = JSON.parse(jsonStr) as { sub?: unknown; sid?: unknown };
    const sub = typeof payload.sub === "string" && payload.sub.length > 0 ? payload.sub : undefined;
    const sid = typeof payload.sid === "string" && payload.sid.length > 0 ? payload.sid : undefined;
    return { sub, sid };
  } catch {
    return {};
  }
}

export class Session {
  private static readonly COOKIE_LOCK_HEADER = "X-OpenGent-Internal-Cookie-Lock";
  private _accessToken?: string;
  private _subject?: string;
  private _sid?: string;
  refreshToken?: string;
  private tokenEpoch = 0;
  private refreshing?: Promise<boolean>;
  private refreshAbort?: AbortController;
  private authCookieQueue: Promise<void> = Promise.resolve();
  private activeCookieLock?: string;
  private cookieLockSeq = 0;
  readonly baseUrl: string;
  readonly fetch: typeof fetch;

  constructor(readonly options: ClientOptions) {
    const base = options.baseUrl ?? env("OPENGENT_BASE_URL");
    if (!base)
      throw new Error("OpenGent baseUrl is required (option baseUrl or OPENGENT_BASE_URL)");
    this.baseUrl = base.replace(/\/+$/, "");
    this._accessToken = options.accessToken ?? options.apiKey ?? env("OPENGENT_API_KEY");
    const id = jwtIdentity(this._accessToken);
    this._subject = id.sub;
    this._sid = id.sid;
    this.refreshToken = options.refreshToken;
    const f = options.fetch ?? globalThis.fetch;
    this.fetch = (input, init) => f(input, init);
  }

  get accessToken(): string | undefined {
    return this._accessToken;
  }

  get subject(): string | undefined {
    return this._subject;
  }

  get sessionId(): string | undefined {
    return this._sid;
  }

  set accessToken(value: string | undefined) {
    this._accessToken = value;
    const id = jwtIdentity(value);
    this._subject = id.sub;
    this._sid = id.sid;
    if (value === undefined) this.refreshToken = undefined;
    this.invalidateSession();
  }

  get currentEpoch(): number {
    return this.tokenEpoch;
  }

  /** 作废当前会话代数并立即中止在途自动刷新，阻止旧会话继续触发刷新或写回令牌。 */
  invalidateSession(): number {
    this.tokenEpoch += 1;
    this.refreshing = undefined;
    this.refreshAbort?.abort();
    this.refreshAbort = undefined;
    return this.tokenEpoch;
  }

  private nextCookieLock(): string {
    this.cookieLockSeq += 1;
    const c = globalThis.crypto;
    if (typeof c?.randomUUID === "function") {
      return `${this.cookieLockSeq}:${c.randomUUID()}`;
    }
    if (typeof c?.getRandomValues === "function") {
      const bytes = new Uint8Array(16);
      c.getRandomValues(bytes);
      const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("");
      return `${this.cookieLockSeq}:${hex}`;
    }
    return `${this.cookieLockSeq}:${Math.random().toString(36).slice(2)}:${Date.now().toString(36)}`;
  }

  /**
   * 串行执行写入共享 HttpOnly Refresh Cookie 的认证操作（含 SDK 401 自动刷新与显式登录/验证/退出/恢复），
   * 保证不会因响应乱序导致旧 Set-Cookie 覆盖新会话 Cookie。回调参数提供内部重入锁头，供内层认证请求透传（发出前自动剥离）。
   */
  runCookieAuth<T>(fn: (cookieHeaders: Record<string, string>) => Promise<T>): Promise<T> {
    return this.enqueueCookieAuth(fn, false);
  }

  private enqueueCookieAuth<T>(
    fn: (cookieHeaders: Record<string, string>) => Promise<T>,
    clearTokensOnAcquire: boolean,
  ): Promise<T> {
    const prev = this.authCookieQueue;
    let release!: () => void;
    this.authCookieQueue = new Promise<void>((resolve) => {
      release = resolve;
    });
    return (async () => {
      await prev;
      let lock: string | undefined;
      try {
        if (clearTokensOnAcquire) {
          this.accessToken = undefined;
        }
        lock = this.nextCookieLock();
        this.activeCookieLock = lock;
        return await fn({ [Session.COOKIE_LOCK_HEADER]: lock });
      } finally {
        if (lock !== undefined && this.activeCookieLock === lock) {
          this.activeCookieLock = undefined;
        }
        release();
      }
    })();
  }

  tenant(): string | undefined {
    const t = this.options.tenant ?? env("OPENGENT_TENANT");
    return typeof t === "function" ? t() : t;
  }

  acceptLanguage(): string | undefined {
    const lang = this.options.acceptLanguage;
    return typeof lang === "function" ? lang() : lang;
  }

  setTokens(tokens: Tokens): void {
    this.accessToken = tokens.accessToken;
    // 切换或设置新 accessToken 时同步覆盖/清空旧 body refreshToken，防止上一账号的 refreshToken 残留导致反向串号。
    this.refreshToken = tokens.refreshToken;
    this.options.onTokens?.(tokens);
  }

  /**
   * 仅在同一会话身份 `(sub, sid)` 内提交刷新后的新 Access Token，不推进 `tokenEpoch`，
   * 避免与本客户端并发在途的 SDK 请求发生 `tokenEpoch` 自失效（D-151 §9.19）。
   * 若当前不存在同身份会话则回退为 `setTokens`。
   */
  commitRefreshedToken(tokens: Tokens): void {
    const next = tokens.accessToken;
    if (
      this._accessToken !== undefined &&
      next !== undefined &&
      this.identityMatches(this._accessToken, next)
    ) {
      const nextId = jwtIdentity(next);
      this._accessToken = next;
      this._subject = nextId.sub;
      this._sid = nextId.sid;
      if (tokens.refreshToken !== undefined) this.refreshToken = tokens.refreshToken;
      this.options.onTokens?.(tokens);
      return;
    }
    this.setTokens(tokens);
  }

  private canRefresh(usedToken: string | undefined): boolean {
    if (this.options.apiKey) return false;
    if (this.refreshToken) return true;
    // 浏览器共享 HttpOnly Cookie 模式下，仅当请求发出时已持有内存 accessToken（存在会话身份）才允许 401 自动刷新；
    // 防止未登录或切换账号过渡期发出的无令牌请求被浏览器残留/新提交 Cookie 自动刷新并冒用另一账号重放。
    return this.options.credentials === "include" && Boolean(usedToken);
  }

  /** 补充认证、租户与客户端标识。已显式设置的请求头不覆盖；tenantOverride / tokenOverride 传入时固定使用请求发起时的快照，防止重试跨租户或跨账号漂移。 */
  decorate(req: Request, tenantOverride?: string | null, tokenOverride?: string | null): Request {
    const headers = new Headers(req.headers);
    headers.delete(Session.COOKIE_LOCK_HEADER);
    const token = tokenOverride !== undefined ? (tokenOverride ?? undefined) : this.accessToken;
    if (token && !headers.has("Authorization")) headers.set("Authorization", `Bearer ${token}`);
    const tenant = tenantOverride !== undefined ? (tenantOverride ?? undefined) : this.tenant();
    if (tenant && !headers.has(TENANT_HEADER)) headers.set(TENANT_HEADER, tenant);
    const acceptLanguage = this.acceptLanguage();
    if (acceptLanguage && !headers.has("Accept-Language")) {
      headers.set("Accept-Language", acceptLanguage);
    }
    // 浏览器禁止设置 User-Agent，改用自定义头标识 SDK。
    headers.set("X-OpenGent-Client", `opengent-sdk-typescript/${SDK_VERSION}`);
    if (typeof (globalThis as { window?: unknown }).window === "undefined") {
      headers.set("User-Agent", `opengent-sdk-typescript/${SDK_VERSION}`);
    }
    return new Request(req, { headers, credentials: this.options.credentials ?? req.credentials });
  }

  /** 发送请求：写入共享 Cookie 的认证请求自动纳入 FIFO 队列并中止在途刷新；其余请求按需刷新令牌并对幂等请求按退避重试。 */
  async send(request: Request): Promise<Response> {
    const lock = request.headers.get(Session.COOKIE_LOCK_HEADER);
    const holdsCookieLock = lock !== null && lock === this.activeCookieLock;
    const method = request.method.toUpperCase();
    const apiPath = apiPathOf(request.url);
    const isRefreshOp = method === "POST" && apiPath === operations.auth.refreshToken.path;
    const isLogoutOp = method === "POST" && apiPath === operations.auth.logout.path;
    if (isRefreshCookieOperation(request) && !holdsCookieLock) {
      let outbound = request;
      if (isLogoutOp) {
        // AUTH-04: 清空内存令牌前捕获本次登出所需的 Bearer / Refresh 凭据快照，
        // 避免无 Cookie 场景发出空凭据登出请求（401）导致服务端会话未吊销，同时立刻阻止后续并发请求复用旧令牌。
        const logoutAccessToken = this._accessToken;
        const logoutRefreshToken = this.refreshToken;
        if (logoutAccessToken && !outbound.headers.has("Authorization")) {
          const headers = new Headers(outbound.headers);
          headers.set("Authorization", `Bearer ${logoutAccessToken}`);
          outbound = new Request(outbound, { headers });
        }
        if (logoutRefreshToken && this.options.credentials !== "include") {
          try {
            const raw = await outbound.clone().text();
            const parsed = raw.trim() ? (JSON.parse(raw) as Record<string, unknown>) : {};
            if (typeof parsed === "object" && parsed !== null && !("refresh_token" in parsed)) {
              const headers = new Headers(outbound.headers);
              if (!headers.has("Content-Type")) headers.set("Content-Type", "application/json");
              outbound = new Request(outbound.url, {
                method: outbound.method,
                headers,
                body: JSON.stringify({ ...parsed, refresh_token: logoutRefreshToken }),
                signal: outbound.signal,
              });
            }
          } catch {
            // 非 JSON 请求体保持原样透传。
          }
        }
      }
      if (!isRefreshOp) {
        // 进入队列前立即清空旧账号内存令牌并中止在途自动刷新，即使后续锁生成或重定向落地页失败也不会残留旧身份。
        this.accessToken = undefined;
      }
      // 退出与 GET OIDC 重定向端点在等待前置操作结束拿到队列所有权后、生成锁 nonce 之前再次清空令牌，
      // 防止前置排队 login(B) 刚写入的令牌因后续锁 nonce 生成抛错或重定向落地页失败而滞留内存。
      const clearOnAcquire = !isRefreshOp && (isLogoutOp || method === "GET");
      return this.enqueueCookieAuth(() => this.sendDirect(outbound), clearOnAcquire);
    }
    return this.sendDirect(request);
  }

  private async sendDirect(request: Request): Promise<Response> {
    // 在请求首次发出前固定租户与会话代数快照，确保 5xx/网络重试与 401 刷新重试不会因中途切租户或切账号而漂移。
    const pinnedTenant: string | null = request.headers.get(TENANT_HEADER) ?? this.tenant() ?? null;
    const idempotentSupported = supportsIdempotency(request);
    const method = request.method.toUpperCase();
    const apiPath = apiPathOf(request.url);
    const isRefreshCookieOp = isRefreshCookieOperation(request);
    const isRefreshOp = method === "POST" && apiPath === operations.auth.refreshToken.path;
    const hasAuth = Boolean(
      this.accessToken ||
      this.options.credentials === "include" ||
      request.headers.has("Authorization"),
    );
    const original = hasAuth ? this.withIdempotencyKey(request, idempotentSupported) : request;
    const hasExplicitAuth = request.headers.has("Authorization");
    const used = this.accessToken;
    // 调用方显式传入 Authorization、访问契约声明 security: [] 的公开接口，或 Cookie 模式下请求本身未携带 accessToken 时，
    // 401 绝不自动刷新共享会话或触发会话过期。
    const canRetryAuth = !isPublicOperation(original) && !hasExplicitAuth && this.canRefresh(used);
    // 第一次发送会消耗请求体，保留一份用于刷新令牌后的重试。
    const spare = canRetryAuth ? original.clone() : undefined;
    const sendEpoch = this.tokenEpoch;
    const res = await this.withRetry(
      original,
      idempotentSupported,
      !isRefreshCookieOp,
      pinnedTenant,
      sendEpoch,
      hasExplicitAuth ? null : (used ?? null),
    );
    // 非刷新 Cookie 写端点一旦收到 2xx/3xx/opaqueredirect 响应头（浏览器此时已提交 Set-Cookie），
    // 在调用方读取响应体之前立即清空旧内存令牌，避免响应体解析抛错时残留旧账号身份。
    if (
      isRefreshCookieOp &&
      !isRefreshOp &&
      (res.type === "opaqueredirect" || (res.status >= 200 && res.status < 400))
    ) {
      this.accessToken = undefined;
    }
    if (res.status !== 401 || !spare || this.tokenEpoch !== sendEpoch) return res;
    if (!(await this.refresh(used, sendEpoch))) return res;
    if (this.tokenEpoch !== sendEpoch) return res;
    const refreshedToken = this._accessToken;
    if (!this.identityMatches(used, refreshedToken)) return res;
    void res.body?.cancel().catch(() => undefined);
    spare.headers.delete("Authorization");
    return this.withRetry(
      spare,
      idempotentSupported,
      !isRefreshCookieOp,
      pinnedTenant,
      sendEpoch,
      refreshedToken ?? null,
    );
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

  private async withRetry(
    req: Request,
    idempotentSupported: boolean,
    allowRetry: boolean,
    pinnedTenant: string | null | undefined,
    sendEpoch: number,
    pinnedToken: string | null,
  ): Promise<Response> {
    const { attempts = 3, baseDelayMs = 200, maxDelayMs = 5000 } = this.options.retry ?? {};
    const retryable =
      allowRetry &&
      (req.method === "GET" ||
        req.method === "HEAD" ||
        (req.headers.has("Idempotency-Key") && idempotentSupported));
    for (let attempt = 1; ; attempt++) {
      if (this.tokenEpoch !== sendEpoch) {
        throw new DOMException("Session changed before request attempt", "AbortError");
      }
      const last = !retryable || attempt >= attempts;
      try {
        const res = await this.fetch(
          this.decorate(last ? req : req.clone(), pinnedTenant, pinnedToken),
        );
        if (last || !RETRY_STATUS.has(res.status)) return res;
        if (this.tokenEpoch !== sendEpoch) return res;
        void res.body?.cancel().catch(() => undefined);
        const after = Number(res.headers.get("Retry-After"));
        const delayMs =
          Number.isFinite(after) && after > 0
            ? Math.min(after, 60) * 1000
            : Math.min(maxDelayMs, baseDelayMs * 2 ** (attempt - 1)) * (0.5 + Math.random() * 0.5);
        await sleep(delayMs, req.signal);
        if (this.tokenEpoch !== sendEpoch) {
          throw new DOMException("Session changed before retry", "AbortError");
        }
      } catch (err) {
        if (last || req.signal?.aborted || this.tokenEpoch !== sendEpoch) throw err;
        const delayMs =
          Math.min(maxDelayMs, baseDelayMs * 2 ** (attempt - 1)) * (0.5 + Math.random() * 0.5);
        await sleep(delayMs, req.signal);
        if (this.tokenEpoch !== sendEpoch) throw err;
      }
    }
  }

  private identityMatches(
    previousToken: string | undefined,
    nextToken: string | undefined,
  ): boolean {
    const prev = jwtIdentity(previousToken);
    const expectedSub = prev.sub ?? this._subject;
    const expectedSid = prev.sid ?? this._sid;
    const next = jwtIdentity(nextToken);
    if (expectedSub !== undefined && next.sub !== expectedSub) return false;
    if (expectedSid !== undefined && next.sid !== expectedSid) return false;
    return true;
  }

  private clearAndNotifySessionChanged(): void {
    this._accessToken = undefined;
    this._subject = undefined;
    this._sid = undefined;
    this.refreshToken = undefined;
    this.tokenEpoch += 1;
    if (this.options.onSessionChanged) {
      this.options.onSessionChanged();
    } else {
      this.options.onSessionExpired?.();
    }
  }

  // 并发 401 共用单次刷新，且与显式认证请求共用 authCookieQueue 串行化 Set-Cookie；
  // 若会话已被外部清空/切换（tokenEpoch 变化）、服务端返回 409 SESSION_CHANGED 或跨标签页 Cookie 切换到不同 (sub, sid)，
  // 则绝不以新会话身份重放原请求，立即中止并触发 onSessionChanged / onSessionExpired。
  private refresh(used: string | undefined, reqEpoch: number): Promise<boolean> {
    if (this.tokenEpoch !== reqEpoch) return Promise.resolve(false);
    const usedId = jwtIdentity(used);
    const expectedSub = usedId.sub ?? this._subject;
    const expectedSid = usedId.sid ?? this._sid;
    const matchesExpected = (candidate: string | undefined): boolean => {
      const next = jwtIdentity(candidate);
      if (expectedSub !== undefined && next.sub !== expectedSub) return false;
      if (expectedSid !== undefined && next.sid !== expectedSid) return false;
      return true;
    };
    if (this._accessToken && this._accessToken !== used) {
      if (!matchesExpected(this._accessToken)) {
        this.clearAndNotifySessionChanged();
        return Promise.resolve(false);
      }
      return Promise.resolve(true);
    }
    if (!this.refreshing) {
      const runWithLock = this.options.withRefreshLock ?? (<T>(fn: () => Promise<T>) => fn());
      const p = this.runCookieAuth(() =>
        runWithLock(async () => {
          if (this.tokenEpoch !== reqEpoch) return false;
          if (this._accessToken && this._accessToken !== used) {
            if (!matchesExpected(this._accessToken)) {
              this.clearAndNotifySessionChanged();
              return false;
            }
            return true;
          }
          const ac = new AbortController();
          this.refreshAbort = ac;
          try {
            const payload: Record<string, string> = {};
            if (this.refreshToken) payload.refresh_token = this.refreshToken;
            if (expectedSid) payload.expected_sid = expectedSid;
            const body = JSON.stringify(payload);
            const res = await this.fetch(
              new Request(`${this.baseUrl}${API_PREFIX}/auth/refresh`, {
                method: "POST",
                headers: { "Content-Type": "application/json" },
                body,
                credentials: this.options.credentials,
                signal: ac.signal,
              }),
            );
            if (this.tokenEpoch !== reqEpoch) {
              void res.body?.cancel().catch(() => undefined);
              return false;
            }
            if (!res.ok) {
              let errorCode: string | undefined;
              if (res.status === 409) {
                try {
                  const errBody = (await res.clone().json()) as { error?: { code?: unknown } };
                  if (typeof errBody?.error?.code === "string") errorCode = errBody.error.code;
                } catch {
                  // ignore non-JSON error body
                }
              }
              void res.body?.cancel().catch(() => undefined);
              if (res.status === 409 && errorCode === "SESSION_CHANGED") {
                this.clearAndNotifySessionChanged();
                return false;
              }
              if (res.status === 401 || res.status === 403) {
                this._accessToken = undefined;
                this._subject = undefined;
                this._sid = undefined;
                this.refreshToken = undefined;
                this.tokenEpoch += 1;
                this.options.onSessionExpired?.();
              }
              return false;
            }
            const t = (await res.json()) as { access_token: string; refresh_token?: string };
            if (this.tokenEpoch !== reqEpoch) return false;
            const nextId = jwtIdentity(t.access_token);
            if (
              (expectedSub !== undefined && nextId.sub !== expectedSub) ||
              (expectedSid !== undefined && nextId.sid !== expectedSid)
            ) {
              this.clearAndNotifySessionChanged();
              return false;
            }
            this._accessToken = t.access_token;
            this._subject = nextId.sub;
            this._sid = nextId.sid;
            if (t.refresh_token) this.refreshToken = t.refresh_token;
            this.options.onTokens?.({
              accessToken: t.access_token,
              refreshToken: t.refresh_token,
            });
            return true;
          } catch (err) {
            if (ac.signal.aborted || this.tokenEpoch !== reqEpoch) return false;
            throw err;
          } finally {
            if (this.refreshAbort === ac) this.refreshAbort = undefined;
          }
        }),
      ).finally(() => {
        if (this.refreshing === p) this.refreshing = undefined;
      });
      this.refreshing = p;
    }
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
      // 登录启动即清空旧内存令牌并作废旧会话代数，避免响应头已提交 Cookie 但响应体读取抛错时残留旧账号身份。
      session.accessToken = undefined;
      return session.runCookieAuth(async (cookieHeaders) => {
        const res = (await call("post", operations.auth.login.path, {
          headers: cookieHeaders,
          body: {
            email,
            password,
            device,
            refresh_token_delivery: options.credentials === "include" ? "cookie" : "body",
          },
        })) as { access_token: string; refresh_token?: string };
        const tokens = { accessToken: res.access_token, refreshToken: res.refresh_token };
        // runCookieAuth 保证写 Cookie 认证请求严格按 FIFO 串行执行：当前请求在锁内成功更新了 Cookie，
        // 必须同步写入内存令牌（即使后续排队登录失败返回 401，内存仍与最新生效的 Cookie 保持一致，绝不回退到旧账号）。
        session.setTokens(tokens);
        return tokens;
      });
    },
  });
  return client;
}
