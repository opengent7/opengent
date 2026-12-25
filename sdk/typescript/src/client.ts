import createFetchClient, { type Client } from "openapi-fetch";

import { OpenGentApiError } from "./errors";
import { idempotentWrites, publicOperations, refreshCookieOperations } from "./gen/idempotency";
import { operations } from "./gen/operations";
import type { paths } from "./gen/schema";
import type { Resources } from "./types";
import { SDK_VERSION } from "./version";

export type Tokens = { accessToken: string; refreshToken?: string };

export type ClientOptions = {
  baseUrl?: string;
  apiKey?: string;
  accessToken?: string;
  refreshToken?: string;
  credentials?: RequestCredentials;
  tenant?: string | (() => string | undefined);
  acceptLanguage?: string | (() => string | undefined);
  onTokens?: (tokens: Tokens) => void;
  onSessionExpired?: () => void;
  onSessionChanged?: () => void;
  withRefreshLock?: <T>(fn: (signal?: AbortSignal) => Promise<T>) => Promise<T>;
  fetch?: typeof fetch;
  timeoutMs?: number;
  refreshTimeoutMs?: number;
  retry?: { attempts?: number; baseDelayMs?: number; maxDelayMs?: number };
  autoIdempotency?: boolean;
};

export const API_PREFIX = "/api/v1";
const TENANT_HEADER = "X-OpenGent-Tenant";
const RETRY_STATUS = new Set([429, 502, 503, 504]);

function compileOperationMatchers(list: readonly (readonly [string, string])[]) {
  const byMethod = new Map<string, RegExp[]>();
  for (const [method, template] of list) {
    const patterns = byMethod.get(method) ?? [];
    patterns.push(
      new RegExp(
        `^${template
          .split(/\{[^}]+\}/)
          .map((part) => part.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"))
          .join("[^/]+")}$`,
      ),
    );
    byMethod.set(method, patterns);
  }
  return byMethod;
}

function apiPathOf(urlStr: string): string | undefined {
  const { pathname } = new URL(urlStr);
  const i = pathname.indexOf(`${API_PREFIX}/`);
  if (i < 0) return undefined;
  return pathname.slice(i + API_PREFIX.length);
}

const PUBLIC_OPERATIONS = compileOperationMatchers(publicOperations);
const IDEMPOTENT_WRITES = compileOperationMatchers(idempotentWrites);
const REFRESH_COOKIE_OPERATIONS = compileOperationMatchers(refreshCookieOperations);

function matchesOperation(req: Request, matchers: Map<string, RegExp[]>): boolean {
  const patterns = matchers.get(req.method.toUpperCase());
  if (!patterns) return false;
  const path = apiPathOf(req.url);
  return !!path && patterns.some((pattern) => pattern.test(path));
}

function replayable(req: Request): boolean {
  if (!req.body) return true;
  const type = req.headers.get("Content-Type")?.split(";")[0]?.trim().toLowerCase();
  return type === "application/json" || !!type?.endsWith("+json");
}

function deadline(
  signal: AbortSignal,
  ms: number,
  lock?: AbortSignal,
): { signal: AbortSignal; cleanup?: () => void } {
  if (signal.aborted || (ms <= 0 && !lock)) return { signal };
  if (typeof AbortSignal.timeout === "function" && typeof AbortSignal.any === "function") {
    const signals = [signal];
    if (lock) signals.push(lock);
    if (ms > 0) signals.push(AbortSignal.timeout(ms));
    return { signal: AbortSignal.any(signals) };
  }
  const controller = new AbortController();
  const forward = () => controller.abort(signal.reason);
  const cancelLock = () => controller.abort(lock?.reason);
  const timer =
    ms > 0
      ? setTimeout(
          () => controller.abort(new DOMException("Request timed out", "TimeoutError")),
          ms,
        )
      : undefined;
  const cleanup = () => {
    clearTimeout(timer);
    signal.removeEventListener("abort", forward);
    lock?.removeEventListener("abort", cancelLock);
    controller.signal.removeEventListener("abort", cleanup);
  };
  signal.addEventListener("abort", forward, { once: true });
  lock?.addEventListener("abort", cancelLock, { once: true });
  controller.signal.addEventListener("abort", cleanup, { once: true });
  if (lock?.aborted) cancelLock();
  return { signal: controller.signal, cleanup };
}

function finishAfterBody(response: Response, cleanup: () => void): Response {
  if (!response.body) {
    cleanup();
    return response;
  }
  const reader = response.body.getReader();
  void reader.closed.then(cleanup, cleanup);
  const body = new ReadableStream<Uint8Array>({
    async pull(controller) {
      const chunk = await reader.read();
      if (chunk.done) controller.close();
      else controller.enqueue(chunk.value);
    },
    cancel: (reason) => reader.cancel(reason),
  });
  const wrapped = new Response(body, response);
  for (const key of ["url", "redirected", "type"] as const) {
    Object.defineProperty(wrapped, key, { value: response[key] });
  }
  return wrapped;
}

async function waitWithSignal<T>(signal: AbortSignal, run: () => Promise<T>): Promise<T> {
  signal.throwIfAborted();
  let rejectAbort!: (reason: unknown) => void;
  const aborted = new Promise<never>((_, reject) => {
    rejectAbort = reject;
  });
  const onAbort = () => rejectAbort(signal.reason);
  signal.addEventListener("abort", onAbort, { once: true });
  try {
    return await Promise.race([run(), aborted]);
  } finally {
    signal.removeEventListener("abort", onAbort);
  }
}

function env(name: string): string | undefined {
  const p = (globalThis as { process?: { env?: Record<string, string | undefined> } }).process;
  return p?.env?.[name] || undefined;
}

export const sleep = (ms: number, signal?: AbortSignal | null) =>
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

export type JwtIdentity = { sub?: string; sid?: string };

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

function jwtIdentityMatches(
  expectedSub: string | undefined,
  expectedSid: string | undefined,
  candidate: string | JwtIdentity | undefined,
): boolean {
  const next = typeof candidate === "object" ? candidate : jwtIdentity(candidate);
  if (expectedSub !== undefined && next.sub !== expectedSub) return false;
  if (expectedSid !== undefined && next.sid !== expectedSid) return false;
  return true;
}

export class Session {
  private static readonly COOKIE_LOCK_HEADER = "X-OpenGent-Internal-Cookie-Lock";
  private _accessToken?: string;
  private _subject?: string;
  private _sid?: string;
  refreshToken?: string;
  private tokenEpoch = 0;
  private loginGeneration = 0;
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
    let end = base.length;
    while (end > 0 && base.charCodeAt(end - 1) === 47) end -= 1;
    this.baseUrl = end === base.length ? base : base.slice(0, end);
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
    this.replaceAccessToken(value);
    this.invalidateSession();
  }

  private replaceAccessToken(value: string | undefined) {
    this._accessToken = value;
    const id = jwtIdentity(value);
    this._subject = id.sub;
    this._sid = id.sid;
    if (value === undefined) this.refreshToken = undefined;
  }

  get currentEpoch(): number {
    return this.tokenEpoch;
  }

  invalidateSession(): number {
    this.loginGeneration += 1;
    return this.advanceTokenEpoch();
  }

  private advanceTokenEpoch(): number {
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

  runLogin(
    request: (headers: Record<string, string>, signal?: AbortSignal) => Promise<Tokens>,
  ): Promise<Tokens> {
    if (this.accessToken || this.refreshToken) this.accessToken = undefined;
    const generation = this.loginGeneration;
    const checkGeneration = () => {
      if (generation !== this.loginGeneration) {
        throw new DOMException("Login superseded by a session change", "AbortError");
      }
    };
    const runWithLock =
      this.options.withRefreshLock ?? (<T>(fn: (signal?: AbortSignal) => Promise<T>) => fn());
    return this.runCookieAuth((headers) => {
      checkGeneration();
      return runWithLock(async (signal) => {
        signal?.throwIfAborted();
        checkGeneration();
        const tokens = await request(headers, signal);
        signal?.throwIfAborted();
        if (generation === this.loginGeneration) this.commitTokens(tokens);
        return tokens;
      });
    });
  }

  setTokens(tokens: Tokens): void {
    this.loginGeneration += 1;
    this.commitTokens(tokens);
  }

  private commitTokens(tokens: Tokens): void {
    this.replaceAccessToken(tokens.accessToken);
    this.advanceTokenEpoch();
    this.refreshToken = tokens.refreshToken;
    this.options.onTokens?.(tokens);
  }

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
    return this.options.credentials === "include" && Boolean(usedToken);
  }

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
    // external: Browsers forbid setting the User-Agent header in Fetch requests.
    headers.set("X-OpenGent-Client", `opengent-sdk-typescript/${SDK_VERSION}`);
    if (typeof (globalThis as { window?: unknown }).window === "undefined") {
      headers.set("User-Agent", `opengent-sdk-typescript/${SDK_VERSION}`);
    }
    return new Request(req, { headers, credentials: this.options.credentials ?? req.credentials });
  }

  async send(request: Request): Promise<Response> {
    const lock = request.headers.get(Session.COOKIE_LOCK_HEADER);
    const holdsCookieLock = lock !== null && lock === this.activeCookieLock;
    const method = request.method.toUpperCase();
    const apiPath = apiPathOf(request.url);
    const isRefreshOp = method === "POST" && apiPath === operations.auth.refreshToken.path;
    const isLogoutOp = method === "POST" && apiPath === operations.auth.logout.path;
    const isVerifySignupOp = method === "POST" && apiPath === operations.auth.verifySignup.path;
    if (matchesOperation(request, REFRESH_COOKIE_OPERATIONS) && !holdsCookieLock) {
      let outbound = request;
      if (isLogoutOp) {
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
          } catch {}
        }
      }
      if (!isRefreshOp && !isVerifySignupOp) {
        this.accessToken = undefined;
      }
      const clearOnAcquire = !isRefreshOp && !isVerifySignupOp && (isLogoutOp || method === "GET");
      const runWithLock =
        this.options.withRefreshLock ?? (<T>(fn: (signal?: AbortSignal) => Promise<T>) => fn());
      return this.enqueueCookieAuth(
        () => runWithLock((signal) => this.sendDirect(outbound, signal)),
        clearOnAcquire,
      );
    }
    return this.sendDirect(request);
  }

  private fetchRequest(request: Request) {
    return waitWithSignal(request.signal, () => this.fetch(request));
  }

  private get refreshTimeoutMs() {
    return this.options.refreshTimeoutMs ?? Math.min(this.options.timeoutMs ?? 30_000, 15_000);
  }

  private async sendDirect(request: Request, lock?: AbortSignal): Promise<Response> {
    const path = apiPathOf(request.url);
    const refresh = path === operations.auth.refreshToken.path;
    const transfer =
      (request.method === "GET" && path?.endsWith("/export")) ||
      !replayable(request) ||
      path === "/events/stream" ||
      request.headers.get("Accept")?.includes("text/event-stream");
    const timeout = refresh
      ? this.refreshTimeoutMs
      : transfer
        ? 0
        : (this.options.timeoutMs ?? 30_000);
    const { signal, cleanup } = deadline(request.signal, timeout, lock);
    try {
      const response = await this.sendWithAuth(
        signal === request.signal ? request : new Request(request, { signal }),
      );
      return cleanup ? finishAfterBody(response, cleanup) : response;
    } catch (error) {
      cleanup?.();
      throw error;
    }
  }

  private async sendWithAuth(request: Request): Promise<Response> {
    const pinnedTenant: string | null = request.headers.get(TENANT_HEADER) ?? this.tenant() ?? null;
    const idempotentSupported = matchesOperation(request, IDEMPOTENT_WRITES);
    const method = request.method.toUpperCase();
    const apiPath = apiPathOf(request.url);
    const isRefreshCookieOp = matchesOperation(request, REFRESH_COOKIE_OPERATIONS);
    const isRefreshOp = method === "POST" && apiPath === operations.auth.refreshToken.path;
    const isVerifySignupOp = method === "POST" && apiPath === operations.auth.verifySignup.path;
    const hasAuth = Boolean(
      this.accessToken ||
      this.options.credentials === "include" ||
      request.headers.has("Authorization"),
    );
    const original = hasAuth ? this.withIdempotencyKey(request, idempotentSupported) : request;
    const hasExplicitAuth = request.headers.has("Authorization");
    const used = this.accessToken;
    const canRetryAuth =
      !matchesOperation(original, PUBLIC_OPERATIONS) && !hasExplicitAuth && this.canRefresh(used);
    const spare = canRetryAuth && replayable(original) ? original.clone() : undefined;
    const sendEpoch = this.tokenEpoch;
    const res = await this.withRetry(
      original,
      idempotentSupported,
      !isRefreshCookieOp,
      pinnedTenant,
      sendEpoch,
      hasExplicitAuth ? null : (used ?? null),
    );
    if (
      isRefreshCookieOp &&
      !isRefreshOp &&
      (res.type === "opaqueredirect" || (res.status >= 200 && res.status < 400))
    ) {
      let shouldClear = true;
      if (isVerifySignupOp && res.status >= 200 && res.status < 300) {
        try {
          const parsed = (await waitWithSignal(original.signal, () => res.clone().json())) as {
            status?: unknown;
          };
          shouldClear = parsed?.status !== "pending_approval";
        } catch {
          shouldClear = true;
        }
      }
      original.signal.throwIfAborted();
      if (this.tokenEpoch !== sendEpoch) return res;
      if (shouldClear) {
        if (request.headers.get(Session.COOKIE_LOCK_HEADER) === this.activeCookieLock)
          this.replaceAccessToken(undefined);
        else this.accessToken = undefined;
      }
    }
    if (res.status !== 401 || !spare || this.tokenEpoch !== sendEpoch) return res;
    const refreshed = await waitWithSignal(original.signal, () => this.refresh(used, sendEpoch));
    original.signal.throwIfAborted();
    if (!refreshed) return res;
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
      replayable(req) &&
      (req.method === "GET" ||
        req.method === "HEAD" ||
        (req.headers.has("Idempotency-Key") && idempotentSupported));
    for (let attempt = 1; ; attempt++) {
      if (this.tokenEpoch !== sendEpoch) {
        throw new DOMException("Session changed before request attempt", "AbortError");
      }
      const last = !retryable || attempt >= attempts;
      try {
        const res = await this.fetchRequest(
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
    return jwtIdentityMatches(prev.sub ?? this._subject, prev.sid ?? this._sid, nextToken);
  }

  private clearAndNotifySessionChanged(): void {
    this._accessToken = undefined;
    this._subject = undefined;
    this._sid = undefined;
    this.refreshToken = undefined;
    this.loginGeneration += 1;
    this.tokenEpoch += 1;
    if (this.options.onSessionChanged) {
      this.options.onSessionChanged();
    } else {
      this.options.onSessionExpired?.();
    }
  }

  private refresh(used: string | undefined, reqEpoch: number): Promise<boolean> {
    if (this.tokenEpoch !== reqEpoch) return Promise.resolve(false);
    const usedId = jwtIdentity(used);
    const expectedSub = usedId.sub ?? this._subject;
    const expectedSid = usedId.sid ?? this._sid;
    if (this._accessToken && this._accessToken !== used) {
      if (!jwtIdentityMatches(expectedSub, expectedSid, this._accessToken)) {
        this.clearAndNotifySessionChanged();
        return Promise.resolve(false);
      }
      return Promise.resolve(true);
    }
    if (!this.refreshing) {
      const runWithLock =
        this.options.withRefreshLock ?? (<T>(fn: (signal?: AbortSignal) => Promise<T>) => fn());
      const p = this.runCookieAuth(() =>
        runWithLock(async (lockSignal) => {
          lockSignal?.throwIfAborted();
          if (this.tokenEpoch !== reqEpoch) return false;
          if (this._accessToken && this._accessToken !== used) {
            if (!jwtIdentityMatches(expectedSub, expectedSid, this._accessToken)) {
              this.clearAndNotifySessionChanged();
              return false;
            }
            return true;
          }
          const ac = new AbortController();
          this.refreshAbort = ac;
          const { signal, cleanup } = deadline(ac.signal, this.refreshTimeoutMs, lockSignal);
          try {
            const payload: Record<string, string> = {};
            if (this.refreshToken) payload.refresh_token = this.refreshToken;
            if (expectedSid) payload.expected_sid = expectedSid;
            const body = JSON.stringify(payload);
            const res = await this.fetchRequest(
              new Request(`${this.baseUrl}${API_PREFIX}/auth/refresh`, {
                method: "POST",
                headers: { "Content-Type": "application/json" },
                body,
                credentials: this.options.credentials,
                signal,
              }),
            );
            if (this.tokenEpoch !== reqEpoch) {
              void res.body?.cancel().catch(() => undefined);
              return false;
            }
            signal.throwIfAborted();
            if (!res.ok) {
              let errorCode: string | undefined;
              if (res.status === 409) {
                try {
                  const errBody = (await waitWithSignal(signal, () => res.clone().json())) as {
                    error?: { code?: unknown };
                  };
                  if (typeof errBody?.error?.code === "string") errorCode = errBody.error.code;
                } catch {}
              }
              void res.body?.cancel().catch(() => undefined);
              signal.throwIfAborted();
              if (this.tokenEpoch !== reqEpoch) return false;
              if (res.status === 409 && errorCode === "SESSION_CHANGED") {
                this.clearAndNotifySessionChanged();
                return false;
              }
              if (res.status === 401 || res.status === 403) {
                this._accessToken = undefined;
                this._subject = undefined;
                this._sid = undefined;
                this.refreshToken = undefined;
                this.loginGeneration += 1;
                this.tokenEpoch += 1;
                this.options.onSessionExpired?.();
              }
              return false;
            }
            const t = (await waitWithSignal(signal, () => res.json())) as {
              access_token: string;
              refresh_token?: string;
            };
            if (this.tokenEpoch !== reqEpoch) return false;
            signal.throwIfAborted();
            const nextId = jwtIdentity(t.access_token);
            if (!jwtIdentityMatches(expectedSub, expectedSid, nextId)) {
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
            cleanup?.();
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

export type OpenGentClient = Resources & {
  readonly raw: Client<paths>;
  readonly session: Session;
  login(email: string, password: string, device?: string): Promise<Tokens>;
  setTokens(tokens: Tokens): void;
};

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
      return session.runLogin(async (cookieHeaders, lockSignal) => {
        const res = (await call("post", operations.auth.login.path, {
          signal: lockSignal,
          headers: cookieHeaders,
          body: {
            email,
            password,
            device,
            refresh_token_delivery: options.credentials === "include" ? "cookie" : "body",
          },
        })) as { access_token: string; refresh_token?: string };
        return { accessToken: res.access_token, refreshToken: res.refresh_token };
      });
    },
  });
  return client;
}
