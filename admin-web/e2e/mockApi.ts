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

type TargetRow = {
  id: string;
  name: string;
  type: "docker";
  visibility: "tenant" | "projects";
  project_ids: string[];
  min_sandbox_level: "standard";
  labels: Record<string, string>;
  status: "pending" | "ready" | "not_ready";
  nodes_total: number;
  nodes_ready: number;
  created_at: string;
};
type NodeRow = {
  id: string;
  hostname: string;
  status: "pending" | "ready" | "not_ready";
  agent_version: string;
  os: string;
  arch: string;
  kernel: string;
  form_factor: string;
  kvm: boolean;
  sandbox_runtimes: string[];
  cgroup_version: string;
  capacity: { cpu_millis: number; memory_bytes: number; disk_bytes: number };
  used: { cpu_millis: number; memory_bytes: number; disk_bytes: number };
  running_instances: number;
  cordoned: boolean;
  draining: boolean;
  last_heartbeat_at?: string;
  created_at: string;
};
type InstanceRow = {
  id: string;
  project_id: string;
  owner_id: string;
  name: string;
  state: string;
  desired_state: "running" | "stopped";
  instance_class: string;
  resources: { cpu_millis: number; memory_bytes: number; disk_bytes: number };
  target_id?: string;
  node_id?: string;
  runtime_version_id: string;
  status_reason: string;
  status_message: string;
  delete_after?: string;
  pinned: boolean;
  last_active_at?: string;
  created_at: string;
  updated_at: string;
};

const GiB = 1024 ** 3;
export function makeNode(id: string, over: Partial<NodeRow> = {}): NodeRow {
  return {
    id,
    hostname: `host-${id}`,
    status: "ready",
    agent_version: "0.3.0",
    os: "linux",
    arch: "amd64",
    kernel: "6.8.0",
    form_factor: "kvm-vm",
    kvm: true,
    sandbox_runtimes: ["runc"],
    cgroup_version: "2",
    capacity: { cpu_millis: 8000, memory_bytes: 16 * GiB, disk_bytes: 200 * GiB },
    used: { cpu_millis: 2000, memory_bytes: 4 * GiB, disk_bytes: 20 * GiB },
    running_instances: 1,
    cordoned: false,
    draining: false,
    last_heartbeat_at: new Date().toISOString(),
    created_at: "2026-10-10T08:00:00Z",
    ...over,
  };
}

/** 各操作完成后的状态（模拟控制器）。 */
const ACTION_RESULT: Record<string, string> = {
  start: "running",
  stop: "stopped",
  hibernate: "hibernated",
  wake: "running",
  restart: "running",
  retry: "running",
  undelete: "stopped",
};

export type MockState = {
  targets: TargetRow[];
  nodes: Record<string, NodeRow[]>;
  instances: InstanceRow[];
  /** 生成注册令牌后，节点在第几次查询节点列表时出现（模拟主机执行安装命令）。 */
  registerAfterPolls: number;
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
    targets: [],
    nodes: {},
    instances: [],
    registerAfterPolls: 2,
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
  state.targets = [
    {
      id: "tgt_main",
      name: "main",
      type: "docker",
      visibility: "tenant",
      project_ids: [],
      min_sandbox_level: "standard",
      labels: { env: "prod" },
      status: "ready",
      nodes_total: 1,
      nodes_ready: 1,
      created_at: now,
    },
  ];
  state.nodes = { tgt_main: [makeNode("nod_1", { hostname: "worker-1" })] };
  const instance = (id: string, over: Partial<InstanceRow>): InstanceRow => ({
    id,
    project_id: "prj_web",
    owner_id: "usr_2",
    name: id.replace("ins_", ""),
    state: "running",
    desired_state: "running",
    instance_class: "standard-2c4g",
    resources: { cpu_millis: 2000, memory_bytes: 4 * GiB, disk_bytes: 20 * GiB },
    target_id: "tgt_main",
    node_id: "nod_1",
    runtime_version_id: "rtv_1",
    status_reason: "",
    status_message: "",
    pinned: false,
    last_active_at: new Date(Date.now() - 10 * 60_000).toISOString(),
    created_at: now,
    updated_at: now,
    ...over,
  });
  state.instances = [
    instance("ins_bob-dev", {}),
    instance("ins_bob-old", { state: "stopped", desired_state: "stopped" }),
    instance("ins_carol-api", { project_id: "prj_api", owner_id: "usr_3", state: "hibernated" }),
  ];
  const operations = new Map<
    string,
    { id: string; instance_id: string; type: string; polls: number }
  >();
  let nodePolls = 0;
  let tokenIssued = false;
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
    // 机器与节点。
    if (key === "GET /targets") {
      const project = url.searchParams.get("project_id");
      const items = project
        ? state.targets.filter((x) => x.visibility === "tenant" || x.project_ids.includes(project))
        : state.targets;
      return json(route, 200, { items });
    }
    if (key === "POST /targets") {
      const body = req.postDataJSON() as { name: string; labels: Record<string, string> };
      const x: TargetRow = {
        id: `tgt_${body.name}`,
        name: body.name,
        type: "docker",
        visibility: "tenant",
        project_ids: [],
        min_sandbox_level: "standard",
        labels: body.labels ?? {},
        status: "pending",
        nodes_total: 0,
        nodes_ready: 0,
        created_at: now,
      };
      state.targets.push(x);
      state.nodes[x.id] = [];
      return json(route, 201, x);
    }
    const tgt = /^(GET|PATCH|DELETE) \/targets\/([^/:]+)$/.exec(key);
    if (tgt) {
      const x = state.targets.find((t) => t.id === tgt[2]);
      if (!x) return error(route, 404, "NOT_FOUND");
      if (tgt[1] === "PATCH") Object.assign(x, req.postDataJSON());
      if (tgt[1] === "DELETE") {
        if ((state.nodes[x.id] ?? []).length > 0) return error(route, 409, "INVALID_STATE");
        state.targets = state.targets.filter((t) => t !== x);
        return route.fulfill({ status: 204 });
      }
      return json(route, 200, x);
    }
    const vis = /^PUT \/targets\/([^/:]+)\/visibility$/.exec(key);
    if (vis) {
      const x = state.targets.find((t) => t.id === vis[1])!;
      const body = req.postDataJSON() as { mode: TargetRow["visibility"]; project_ids?: string[] };
      x.visibility = body.mode;
      x.project_ids = body.mode === "projects" ? (body.project_ids ?? []) : [];
      return json(route, 200, x);
    }
    const tok = /^POST \/targets\/([^/:]+)\/registration-tokens$/.exec(key);
    if (tok) {
      tokenIssued = true;
      nodePolls = 0;
      return json(route, 201, {
        token: "ogn_test",
        expires_at: "2099-01-01T00:00:00Z",
        install_command: `curl -fsSL https://opengent.example.com/install/node.sh | sudo bash -s -- --token ogn_test --target ${tok[1]}`,
      });
    }
    const nodes = /^GET \/targets\/([^/:]+)\/nodes$/.exec(key);
    if (nodes) {
      const list = (state.nodes[nodes[1]!] ??= []);
      if (tokenIssued && list.length === 0 && ++nodePolls >= state.registerAfterPolls) {
        list.push(makeNode("nod_new", { hostname: "fresh-host", status: "pending" }));
      } else if (tokenIssued && list.length > 0 && list[0]!.status === "pending") {
        list[0]!.status = "ready";
        const x = state.targets.find((t) => t.id === nodes[1]);
        if (x) Object.assign(x, { status: "ready", nodes_total: 1, nodes_ready: 1 });
      }
      return json(route, 200, { items: list });
    }
    const nodeOp =
      /^(POST|DELETE) \/targets\/([^/:]+)\/nodes\/([^/:]+)(?::(cordon|uncordon|drain))?$/.exec(key);
    if (nodeOp) {
      const list = state.nodes[nodeOp[2]!] ?? [];
      const n = list.find((x) => x.id === nodeOp[3]);
      if (!n) return error(route, 404, "NOT_FOUND");
      if (nodeOp[1] === "DELETE") {
        state.nodes[nodeOp[2]!] = list.filter((x) => x !== n);
        return route.fulfill({ status: 204 });
      }
      if (nodeOp[4] === "cordon") n.cordoned = true;
      if (nodeOp[4] === "uncordon") n.cordoned = false;
      if (nodeOp[4] === "drain") Object.assign(n, { cordoned: true, draining: true });
      return json(route, 200, n);
    }
    // 实例与操作。
    if (key === "GET /instances") {
      const q = url.searchParams;
      const states = q.getAll("state");
      const items = state.instances.filter(
        (i) =>
          (!q.get("project_id") || i.project_id === q.get("project_id")) &&
          (states.length === 0 || states.includes(i.state)) &&
          (!q.get("owner_id") || i.owner_id === q.get("owner_id")) &&
          (!q.get("target_id") || i.target_id === q.get("target_id")) &&
          (!q.get("q") || i.name.toLowerCase().includes(q.get("q")!.toLowerCase())),
      );
      return json(route, 200, { items });
    }
    const getInst = /^GET \/instances\/([^/:]+)$/.exec(key);
    if (getInst) {
      const i = state.instances.find((x) => x.id === getInst[1]);
      return i ? json(route, 200, i) : error(route, 404, "NOT_FOUND");
    }
    const instAct = /^(POST|DELETE) \/instances\/([^/:]+)(?::([a-z-]+))?$/.exec(key);
    if (instAct) {
      const i = state.instances.find((x) => x.id === instAct[2]);
      if (!i) return error(route, 404, "NOT_FOUND");
      const action =
        instAct[1] === "DELETE"
          ? url.searchParams.get("force") === "true"
            ? "purge"
            : "delete"
          : instAct[3]!;
      if (action === "pin" || action === "unpin") {
        i.pinned = action === "pin";
        return json(route, 200, i);
      }
      if (action === "purge") {
        state.instances = state.instances.filter((x) => x !== i);
        return route.fulfill({ status: 202, contentType: "application/json", body: "{}" });
      }
      if (action === "delete") {
        i.state = "delete_pending";
        i.delete_after = new Date(Date.now() + 24 * 3600_000).toISOString();
      } else if (ACTION_RESULT[action]) {
        i.state = ACTION_RESULT[action];
      }
      const op = { id: `op_${operations.size + 1}`, instance_id: i.id, type: action, polls: 0 };
      operations.set(op.id, op);
      return json(route, 202, {
        instance: i,
        operation: { ...op, status: "running", error_code: "", error_message: "", created_at: now },
      });
    }
    const getOp = /^GET \/operations\/([^/:]+)$/.exec(key);
    if (getOp) {
      const op = operations.get(getOp[1]!);
      if (!op) return error(route, 404, "NOT_FOUND");
      op.polls++;
      return json(route, 200, {
        id: op.id,
        instance_id: op.instance_id,
        type: op.type,
        status: op.polls >= 1 ? "succeeded" : "running",
        error_code: "",
        error_message: "",
        created_at: now,
      });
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
