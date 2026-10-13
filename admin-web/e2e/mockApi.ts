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

type ProjectRow = {
  id: string;
  slug: string;
  name: string;
  description: string;
  status: "active" | "archived";
  created_at: string;
  my_role?: "project_admin" | "project_member";
};
type TenantMemberRow = {
  user_id: string;
  email: string;
  name: string;
  role: "tenant_admin" | "member" | "auditor";
  status: "active" | "disabled";
  joined_at: string;
};
type ProjectMemberRow = {
  user_id: string;
  email: string;
  name: string;
  role: "project_admin" | "project_member";
  added_at: string;
};

export type MockState = {
  projects: ProjectRow[];
  members: TenantMemberRow[];
  projectMembers: Record<string, ProjectMemberRow[]>;
  invitations: {
    id: string;
    email: string;
    role: string;
    project_ids: string[];
    expires_at: string;
    created_at: string;
  }[];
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
    projects: [],
    members: [],
    projectMembers: {},
    invitations: [],
    loggedIn: opts.loggedIn ?? true,
    mustChangePassword: opts.mustChangePassword ?? false,
    enterViewCalls: [],
    passwordChanges: 0,
    preferenceUpdates: [],
    notifications: opts.notifications ?? [],
  };
  const role = ROLE[opts.persona];
  const now = "2026-10-10T08:00:00Z";
  state.members = [
    {
      user_id: "usr_1",
      email: "alice@example.com",
      name: "Alice Zhang",
      role: role ?? "tenant_admin",
      status: "active",
      joined_at: now,
    },
    {
      user_id: "usr_2",
      email: "bob@example.com",
      name: "Bob Li",
      role: "member",
      status: "active",
      joined_at: now,
    },
    {
      user_id: "usr_3",
      email: "carol@example.com",
      name: "Carol",
      role: "member",
      status: "active",
      joined_at: now,
    },
  ];
  state.invitations = [
    {
      id: "inv_1",
      email: "dave@example.com",
      role: "member",
      project_ids: ["prj_web"],
      expires_at: "2099-01-01T00:00:00Z",
      created_at: now,
    },
  ];
  state.projectMembers = {
    prj_web: [
      {
        user_id: "usr_2",
        email: "bob@example.com",
        name: "Bob Li",
        role: "project_member",
        added_at: now,
      },
    ],
    prj_api: [],
  };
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
  state.projects = [
    {
      id: "prj_web",
      slug: "web",
      name: "Web",
      description: "",
      status: "active",
      created_at: now,
      ...(opts.persona === "projectAdmin" ? { my_role: "project_admin" as const } : {}),
      ...(opts.persona === "member" ? { my_role: "project_member" as const } : {}),
    },
    {
      id: "prj_api",
      slug: "api",
      name: "API",
      description: "",
      status: "active",
      created_at: now,
      ...(opts.persona === "projectAdmin" ? { my_role: "project_member" as const } : {}),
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
      const visible = all ? state.projects : state.projects.filter((p) => p.my_role);
      return json(route, 200, {
        items: req.headers()["x-opengent-tenant"] === "globex" ? [] : visible,
      });
    }
    if (key === "POST /projects") {
      const body = req.postDataJSON() as { name: string; slug: string; description: string };
      if (state.projects.some((p) => p.slug === body.slug)) return error(route, 409, "CONFLICT");
      const p: ProjectRow = { id: `prj_${body.slug}`, ...body, status: "active", created_at: now };
      state.projects.push(p);
      state.projectMembers[p.id] = [];
      return json(route, 201, p);
    }
    const proj = /^(GET|PATCH|DELETE) \/projects\/([^/:]+)$/.exec(key);
    if (proj) {
      const p = state.projects.find((x) => x.id === proj[2]);
      if (!p) return error(route, 404, "NOT_FOUND");
      if (proj[1] === "PATCH") Object.assign(p, req.postDataJSON());
      if (proj[1] === "DELETE") {
        state.projects = state.projects.filter((x) => x !== p);
        return route.fulfill({ status: 204 });
      }
      return json(route, 200, p);
    }
    const arch = /^POST \/projects\/([^/:]+):(archive|unarchive)$/.exec(key);
    if (arch) {
      const p = state.projects.find((x) => x.id === arch[1]);
      if (!p) return error(route, 404, "NOT_FOUND");
      p.status = arch[2] === "archive" ? "archived" : "active";
      return json(route, 200, p);
    }
    const pm = /^(GET|POST) \/projects\/([^/:]+)\/members$/.exec(key);
    if (pm) {
      const list = state.projectMembers[pm[2]!] ?? [];
      if (pm[1] === "GET") return json(route, 200, { items: list });
      const body = req.postDataJSON() as { user_id: string; role: ProjectMemberRow["role"] };
      const m = state.members.find((x) => x.user_id === body.user_id)!;
      const row = {
        user_id: m.user_id,
        email: m.email,
        name: m.name,
        role: body.role,
        added_at: now,
      };
      list.push(row);
      state.projectMembers[pm[2]!] = list;
      return json(route, 201, row);
    }
    const pmu = /^(PATCH|DELETE) \/projects\/([^/:]+)\/members\/([^/:]+)$/.exec(key);
    if (pmu) {
      const list = state.projectMembers[pmu[2]!] ?? [];
      if (pmu[1] === "DELETE")
        state.projectMembers[pmu[2]!] = list.filter((x) => x.user_id !== pmu[3]);
      else
        Object.assign(
          list.find((x) => x.user_id === pmu[3])!,
          req.postDataJSON(),
        );
      return route.fulfill({ status: 204 });
    }
    const tm = /^(GET|POST) \/tenants\/acme\/members$/.exec(key);
    if (tm) {
      if (tm[1] === "GET") return json(route, 200, { items: state.members });
      const body = req.postDataJSON() as { email: string; role: string; project_ids: string[] };
      const inv = {
        id: `inv_${state.invitations.length + 2}`,
        email: body.email,
        role: body.role,
        project_ids: body.project_ids,
        expires_at: "2099-01-01T00:00:00Z",
        created_at: now,
      };
      state.invitations.push(inv);
      return json(route, 201, {
        status: "invited",
        invitation: inv,
        invitation_token: "ogi_test+token",
        email_sent: false,
      });
    }
    const tmu = /^PATCH \/tenants\/acme\/members\/([^/:]+)$/.exec(key);
    if (tmu) {
      const m = state.members.find((x) => x.user_id === tmu[1])!;
      Object.assign(m, req.postDataJSON());
      return json(route, 200, m);
    }
    if (key === "GET /tenants/acme/invitations")
      return json(route, 200, { items: state.invitations });
    const inv = /^DELETE \/tenants\/acme\/invitations\/([^/:]+)$/.exec(key);
    if (inv) {
      state.invitations = state.invitations.filter((x) => x.id !== inv[1]);
      return route.fulfill({ status: 204 });
    }
    return error(route, 404, "NOT_FOUND");
  });
  return state;
}
