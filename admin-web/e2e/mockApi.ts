import type { Page, Route } from "@playwright/test";

/**
 * 模拟平台 API（只覆盖壳层用到的接口），让壳层与权限的 Playwright 用例不依赖后端。与后端联调的流程用例在 E1 中运行。
 */
export type Persona = "superAdmin" | "tenantAdmin" | "projectAdmin" | "auditor" | "member";

const acme = { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" as const };
const globex = { id: "tnt_globex", slug: "globex", name: "Globex", status: "active" as const };

const ROLE: Record<Persona, "tenant_admin" | "member" | "auditor" | null> = {
  superAdmin: null,
  tenantAdmin: "tenant_admin",
  projectAdmin: "member",
  auditor: "auditor",
  member: "member",
};

export type MockOptions = {
  persona: Persona;
  loggedIn?: boolean;
  mustChangePassword?: boolean;
  notifications?: { id: string; title: string; body: string; read: boolean }[];
};

export type MockState = {
  loggedIn: boolean;
  mustChangePassword: boolean;
  enterViewCalls: string[];
  passwordChanges: number;
  preferenceUpdates: unknown[];
  notifications: { id: string; title: string; body: string; read: boolean }[];
};

export const PASSWORD = "correct-horse-battery";

function json(route: Route, status: number, body?: unknown) {
  return route.fulfill({
    status,
    contentType: "application/json",
    body: body === undefined ? "" : JSON.stringify(body),
  });
}

function error(route: Route, status: number, code: string) {
  return json(route, status, { error: { code, message: code, request_id: "req_test" } });
}

export async function mockApi(page: Page, opts: MockOptions): Promise<MockState> {
  const state: MockState = {
    loggedIn: opts.loggedIn ?? true,
    mustChangePassword: opts.mustChangePassword ?? false,
    enterViewCalls: [],
    passwordChanges: 0,
    preferenceUpdates: [],
    notifications: opts.notifications ?? [],
  };
  const role = ROLE[opts.persona];
  const me = () => ({
    user: {
      id: "usr_1",
      email: "alice@example.com",
      name: "Alice Zhang",
      is_super_admin: opts.persona === "superAdmin",
      must_change_password: state.mustChangePassword,
    },
    tenants: role ? [{ ...acme, role }] : [],
    last_tenant_id: role ? acme.id : undefined,
  });
  const projects = [
    {
      id: "prj_web",
      slug: "web",
      name: "Web",
      description: "",
      status: "active",
      created_at: "2026-10-10T08:00:00Z",
      ...(opts.persona === "projectAdmin" ? { my_role: "project_admin" } : {}),
      ...(opts.persona === "member" ? { my_role: "project_member" } : {}),
    },
    {
      id: "prj_api",
      slug: "api",
      name: "API",
      description: "",
      status: "active",
      created_at: "2026-10-10T08:00:00Z",
      ...(opts.persona === "projectAdmin" ? { my_role: "project_member" } : {}),
    },
  ];
  const tenant = (t: typeof acme) => ({
    ...t,
    plan_id: "pln_default",
    default_locale: "zh-CN",
    default_timezone: "Asia/Shanghai",
    quota_overrides: {},
    quotas: {},
    branding: {},
    security_policy: { min_sandbox_level: "standard", allow_member_capabilities: true },
    created_at: "2026-10-10T08:00:00Z",
  });

  await page.route("**/api/v1/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.replace(/^\/api\/v1/, "");
    const method = req.method();
    const key = `${method} ${path}`;

    if (key === "GET /branding") {
      return json(route, 200, { branding: { display_name: "OpenGent" }, default_locale: "zh-CN" });
    }
    if (key === "POST /auth/login") {
      const body = req.postDataJSON() as { email: string; password: string };
      if (body.password !== PASSWORD) return error(route, 401, "INVALID_CREDENTIALS");
      state.loggedIn = true;
      return json(route, 200, {
        access_token: "at",
        token_type: "Bearer",
        expires_in: 900,
        must_change_password: state.mustChangePassword,
      });
    }
    if (key === "POST /auth/refresh") {
      if (!state.loggedIn) return error(route, 401, "UNAUTHENTICATED");
      return json(route, 200, {
        access_token: "at",
        token_type: "Bearer",
        expires_in: 900,
        must_change_password: state.mustChangePassword,
      });
    }
    if (key === "POST /auth/logout") {
      state.loggedIn = false;
      return route.fulfill({ status: 204 });
    }
    if (!state.loggedIn) return error(route, 401, "UNAUTHENTICATED");

    if (key === "GET /me") return json(route, 200, me());
    if (key === "PATCH /me") {
      state.preferenceUpdates.push(req.postDataJSON());
      return json(route, 200, me());
    }
    if (key === "PUT /me/password") {
      const body = req.postDataJSON() as { current_password: string };
      if (body.current_password !== PASSWORD) return error(route, 400, "INVALID_CURRENT_PASSWORD");
      state.passwordChanges++;
      state.mustChangePassword = false;
      return route.fulfill({ status: 204 });
    }
    if (key === "GET /me/notifications") {
      return json(route, 200, {
        items: state.notifications.map((n) => ({
          id: n.id,
          type: "member.joined",
          title: n.title,
          body: n.body,
          data: {},
          created_at: new Date(Date.now() - 5 * 60_000).toISOString(),
          ...(n.read ? { read_at: new Date().toISOString() } : {}),
        })),
        unread_count: state.notifications.filter((n) => !n.read).length,
      });
    }
    if (key === "POST /me/notifications:read-all") {
      for (const n of state.notifications) n.read = true;
      return route.fulfill({ status: 204 });
    }
    const read = /^POST \/me\/notifications\/([^/:]+):read$/.exec(key);
    if (read) {
      const n = state.notifications.find((x) => x.id === read[1]);
      if (n) n.read = true;
      return route.fulfill({ status: 204 });
    }
    if (key === "GET /tenants") {
      if (opts.persona !== "superAdmin") return error(route, 403, "PERMISSION_DENIED");
      return json(route, 200, { items: [tenant(acme), tenant(globex)] });
    }
    const getTenant = /^GET \/tenants\/([^/:]+)$/.exec(key);
    if (getTenant) {
      const t = [acme, globex].find((x) => x.slug === getTenant[1] || x.id === getTenant[1]);
      if (!t || (opts.persona !== "superAdmin" && t !== acme))
        return error(route, 404, "NOT_FOUND");
      return json(route, 200, tenant(t));
    }
    const enter = /^POST \/tenants\/([^/:]+):enter-view$/.exec(key);
    if (enter) {
      state.enterViewCalls.push(enter[1]!);
      return route.fulfill({ status: 204 });
    }
    if (key === "GET /projects") {
      const all = opts.persona === "superAdmin" || opts.persona === "tenantAdmin";
      const visible = all ? projects : projects.filter((p) => "my_role" in p);
      return json(route, 200, {
        items: req.headers()["x-opengent-tenant"] === "globex" ? [] : visible,
      });
    }
    return error(route, 404, "NOT_FOUND");
  });
  return state;
}
