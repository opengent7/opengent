import type { Page, Route } from "@playwright/test";

export type WriteLog = { key: string; body: unknown; tenant?: string }[];
export type HandlerResult = Promise<void> | void;
type Rec = Record<string, unknown>;
type Words<S extends string> = S extends `${infer H} ${infer T}` ? H | Words<T> : S;

export type MountOpts = {
  writes?: WriteLog;
  responses?: string[];
  recordTenant?: boolean;
  fallback?: boolean;
};

function makeCtx(route: Route, opts: MountOpts) {
  const req = route.request();
  const url = new URL(req.url());
  const path = url.pathname.replace(/^\/api\/v1/, "");
  const method = req.method();
  const key = `${method} ${path}`;
  const tenant = req.headers()["x-opengent-tenant"];
  const record = (payload?: unknown, withTenant = opts.recordTenant) => {
    opts.writes?.push(withTenant ? { key, body: payload, tenant } : { key, body: payload });
  };
  const rawBody = <T extends object = Rec>() => (req.postDataJSON() ?? {}) as T;
  const json = (status: number, payload?: unknown) => {
    const text = payload === undefined ? "" : JSON.stringify(payload);
    opts.responses?.push(text);
    return route.fulfill({ status, contentType: "application/json", body: text });
  };
  const err = (status: number, code: string, details?: Rec, message = code) =>
    json(status, {
      error: { code, message, ...(details ? { details } : {}), request_id: "req_test" },
    });
  return {
    route,
    req,
    url,
    method,
    path,
    key,
    params: [] as string[],
    tenant,
    q: (n: string) => url.searchParams.get(n),
    qAll: (n: string) => url.searchParams.getAll(n),
    header: (n: string) => req.headers()[n],
    rawBody,
    body: <T extends object = Rec>(withTenant?: boolean) => {
      const b = rawBody<T>();
      record(b, withTenant);
      return b;
    },
    record,
    json,
    ok: (p: unknown) => json(200, p),
    created: (p: unknown) => json(201, p),
    accepted: (p?: unknown) => (p === undefined ? route.fulfill({ status: 202 }) : json(202, p)),
    noContent: () => route.fulfill({ status: 204 }),
    list: <T>(items: T[], extra?: Rec) => json(200, { items, ...extra }),
    err,
    notFound: () => err(404, "NOT_FOUND"),
  };
}

export type ApiCtx = ReturnType<typeof makeCtx>;
export type RouteHandler = (c: ApiCtx) => HandlerResult;
export type RouteTable = Record<string, RouteHandler>;
export type RouteStage = RouteTable | ((c: ApiCtx) => HandlerResult | false);

const compileRoute = (pattern: string): ((key: string) => string[] | null) => {
  if (!/[{(]/.test(pattern)) return (key) => (key === pattern ? [] : null);
  const re = new RegExp(`^${pattern.replace(/\./g, "\\.").replace(/\{[^}]+\}/g, "([^/:]+)")}$`);
  return (key) => re.exec(key)?.slice(1) ?? null;
};

export const withItem = <T>(
  c: ApiCtx,
  items: T[],
  pred: string | ((item: T) => boolean),
  fn: (item: T) => HandlerResult,
): HandlerResult => {
  const item =
    typeof pred === "string"
      ? items.find((x) => (x as { id?: string }).id === pred)
      : items.find(pred);
  return item ? fn(item) : c.notFound();
};

export const itemOf =
  <T>(getItems: (c: ApiCtx) => T[], match?: (item: T, c: ApiCtx) => boolean) =>
  (fn: (item: T, c: ApiCtx) => HandlerResult): RouteHandler =>
  (c) =>
    withItem(c, getItems(c), match ? (x) => match(x, c) : c.params[0]!, (x) => fn(x, c));

export const okItem = (item: unknown, c: ApiCtx) => c.ok(item);
export const patchItem = (item: object, c: ApiCtx) => c.ok(Object.assign(item, c.body()));

export const listProps = <S extends Rec>(state: S, spec: string): RouteTable =>
  Object.fromEntries(
    spec.split(" ").map((entry) => {
      const [path, prop] = entry.split(":");
      return [`GET ${path}`, (c: ApiCtx) => c.list(state[prop!] as unknown[])];
    }),
  );

export const singletonProp = <S extends Rec, K extends keyof S>(
  path: string,
  method: "PUT" | "PATCH",
  state: S,
  prop: K,
  after?: (patch: Partial<S[K]>) => void,
): RouteTable => ({
  [`GET ${path}`]: (c) => c.ok(state[prop]),
  [`${method} ${path}`]: (c) => {
    const patch = c.body<Partial<S[K]> & object>();
    state[prop] = { ...(state[prop] as object), ...patch } as S[K];
    after?.(patch);
    return c.ok(state[prop]);
  },
});

export const singletons = <S extends Rec>(
  state: S,
  specs: [string, "PUT" | "PATCH", keyof S][],
): RouteTable => Object.assign({}, ...specs.map(([p, m, k]) => singletonProp(p, m, state, k)));

export const removeById =
  <S extends Rec, K extends keyof S>(
    state: S,
    prop: K,
    requireFound = false,
    record = false,
  ): RouteHandler =>
  (c) => {
    const arr = state[prop] as { id?: string }[];
    const idx = arr.findIndex((x) => x.id === c.params[0]);
    if (requireFound && idx === -1) return c.notFound();
    if (idx !== -1) state[prop] = arr.filter((_, i) => i !== idx) as S[K];
    if (record) c.record(undefined);
    return c.noContent();
  };

export const createIn =
  <T>(arr: T[], build: (b: Rec, c: ApiCtx) => NoInfer<T>, unshift = false): RouteHandler =>
  (c) => {
    const item = build(c.body(), c);
    if (unshift) arr.unshift(item);
    else arr.push(item);
    return c.created(item);
  };

export const filterBy = <T extends Rec>(items: T[], c: ApiCtx, keys: string) => {
  const ks = keys.split(" ");
  return items.filter((x) => ks.every((k) => !c.q(k) || x[k] === c.q(k)));
};

const mapKeys = <S extends string, V>(keys: S, fn: (k: string) => V) =>
  Object.fromEntries(keys.split(" ").map((k) => [k, fn(k)])) as Record<Words<S>, V>;

export const fill = <S extends string, V>(val: V, keys: S) => mapKeys(keys, () => val);
export const emptyArrays = <S extends string>(keys: S) => mapKeys(keys, () => [] as never[]);
export const emptyObjects = <S extends string>(keys: S) =>
  mapKeys(keys, () => ({}) as Record<string, never>);
export const strFields = <S extends string>(b: Rec, keys: S) =>
  mapKeys(keys, (k) => String(b[k] ?? ""));
export const pick = <T extends object, S extends string>(obj: T, keys: S) =>
  mapKeys(keys, (k) => obj[k as keyof T]) as unknown as Pick<T, Extract<Words<S>, keyof T>>;

export const table = <T = Rec>(cols: string, rows: (string | unknown[])[], base: Rec = {}): T[] => {
  const ks = cols.split(" ");
  return rows.map((row) => {
    const cells = typeof row === "string" ? row.split("|") : row;
    return {
      ...base,
      ...Object.fromEntries(ks.flatMap((k, i) => (cells[i] === undefined ? [] : [[k, cells[i]]]))),
    } as T;
  });
};

export function paginate<T>(
  items: T[],
  url: URL,
  opts: { size?: number; fallbackSize?: number; includeTotal?: boolean } = {},
) {
  const q = url.searchParams;
  const size = opts.size ?? Number(q.get("page_size") ?? opts.fallbackSize ?? 0);
  const offset = Number(q.get("page_token")?.replace("off_", "") ?? 0);
  const next = size > 0 && offset + size < items.length ? `off_${offset + size}` : undefined;
  return {
    items: size > 0 ? items.slice(offset, offset + size) : items,
    ...(next ? { next_page_token: next } : {}),
    ...(opts.includeTotal && q.get("include_total") === "true" ? { total: items.length } : {}),
  };
}

export const matchesQuery = (q: string | null, ...fields: (string | undefined | null)[]) =>
  !q || fields.some((f) => (f ?? "").toLowerCase().includes(q.toLowerCase()));

export const inMs = (ms: number) => new Date(Date.now() + ms).toISOString();
export const pastDays = (days: number) =>
  Array.from({ length: days }, (_, i) => inMs(-(days - 1 - i) * 86_400_000).slice(0, 10));
export const makeIdGen =
  (seq = 0) =>
  (prefix: string) =>
    `${prefix}_${++seq}`;
export const last4 = (v: unknown) => (typeof v === "string" ? v.slice(-4) : "");

export const makeRuntime = (over: Rec) => ({
  t3_version: "0.0.46",
  ...fill("0.3.0", "runtime_agent_version min_client_version"),
  agent_constraints: {},
  features: [],
  status: "testing",
  is_default: false,
  blocked_reason: "",
  ...over,
});

export async function mountRoutes(page: Page, stages: RouteStage[], opts: MountOpts = {}) {
  const compiled = stages.map((s) =>
    typeof s === "function"
      ? s
      : Object.entries(s).map(([p, run]) => [compileRoute(p), run] as const),
  );
  await page.route("**/api/v1/**", async (route) => {
    const ctx = makeCtx(route, opts);
    for (const stage of compiled) {
      if (typeof stage === "function") {
        const res = stage(ctx);
        if (res !== false) return res;
        continue;
      }
      for (const [match, run] of stage) {
        const params = match(ctx.key);
        if (params) {
          ctx.params = params;
          return run(ctx);
        }
      }
    }
    return opts.fallback ? route.fallback() : ctx.notFound();
  });
}
