import type { Page, Route } from "@playwright/test";
import type { components } from "@opengent/sdk";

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
  signupMode?: "disabled" | "open" | "approval";
  runtimeGate?: boolean;
  runtimeVerificationStatus?: "passed" | "failed";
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
  member_count: number;
  instance_count: number;
  my_role?: "project_admin" | "project_member";
};
type TenantMemberRow = {
  user_id: string;
  email: string;
  name: string;
  role: "tenant_admin" | "member" | "auditor";
  status: "active" | "disabled";
  joined_at: string;
  last_login_at?: string;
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
  type: "docker" | "kubernetes" | "sandbox" | "ssh";
  access_mode?: "agent" | "api";
  sandbox?: Record<string, unknown> & { key_last4: string; check?: Record<string, unknown> };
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
  firewall_healthy: boolean;
  firewall_status: "unknown" | "healthy" | "unhealthy";
  last_heartbeat_at?: string;
  cluster?: {
    version?: string;
    nodes?: {
      name: string;
      ready: boolean;
      arch: string;
      os_image: string;
      kernel: string;
      container_runtime: string;
      allocatable: { cpu_millis: number; memory_bytes: number; disk_bytes: number };
    }[];
    storage_classes?: {
      name: string;
      provisioner: string;
      is_default: boolean;
      allow_expansion: boolean;
    }[];
    runtime_classes?: { name: string; handler: string }[];
  };
  created_at: string;
};
type InstanceRow = {
  id: string;
  project_id: string;
  owner_id: string;
  name: string;
  state: string;
  desired_state: "running" | "hibernated" | "stopped";
  instance_class: string;
  resources: { cpu_millis: number; memory_bytes: number; disk_bytes: number };
  target_id?: string;
  node_id?: string;
  runtime_version_id: string;
  pending_runtime_version_id?: string;
  custom_image_id?: string;
  custom_image_build_id?: string;
  pending_image?: { custom_image_id: string | null };
  image_warning?: {
    code: "custom_image_unavailable";
    custom_image_id: string;
    runtime_version_id?: string;
    reason: string;
    occurred_at: string;
  };
  status_reason: string;
  status_message: string;
  session_deadline?: string;
  planned_restart_at?: string;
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
    firewall_healthy: true,
    firewall_status: "healthy",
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
  rebuild: "running",
};

export type MockState = {
  rollouts: components["schemas"]["RuntimeRollout"][];
  domains: components["schemas"]["TenantDomain"][];
  domainVerificationReady: boolean;
  ssoRequiredTenant?: string;
  ssoConfig: Record<string, unknown> | null;
  exportRequests: { params: Record<string, string>; authorization?: string }[];
  usageRequests: {
    path: string;
    params: Record<string, string>;
    tenant?: string;
    authorization?: string;
  }[];
  usageReports: Record<
    components["schemas"]["UsageReport"]["group_by"],
    components["schemas"]["UsageReportRow"][]
  >;
  /** 覆盖资源用量报表的每页行数（界面固定请求 50），用于在少量数据上验证游标分页。 */
  usagePageSize?: number;
  breakGlassGrants: components["schemas"]["BreakGlassGrant"][];
  securityPolicy: components["schemas"]["TenantSecurityPolicy"];
  personalTokens: components["schemas"]["ApiToken"][];
  serviceAccounts: components["schemas"]["ServiceAccount"][];
  serviceAccountKeys: Record<string, components["schemas"]["ApiToken"][]>;
  skills: Record<string, unknown>[];
  mcps: Record<string, unknown>[];
  mcpProxyRequests: components["schemas"]["McpProxyRequest"][];
  plugins: Record<string, unknown>[];
  pluginVersions: Record<string, unknown>[];
  assignments: Record<string, unknown>[];
  uploads: { path: string; contentType: string; size: number }[];
  classes: Record<string, unknown>[];
  lifecycle: {
    level: string;
    scope_id: string;
    settings: Record<string, unknown>;
    bounded: boolean;
    updated_at: string;
  }[];
  memberDefaults: Record<string, number>;
  projectQuotas: Record<string, Record<string, number>>;
  memberQuotas: Record<string, Record<string, number>>;
  providers: Record<string, unknown>[];
  secrets: Record<string, unknown>[];
  rules: Record<string, unknown>[];
  presets: { key: string; enabled: boolean; domains: string[] }[];
  requests: Record<string, unknown>[];
  /** 写操作的请求体（按 "METHOD path" 记录），供用例断言。 */
  writes: { key: string; body: unknown }[];
  targets: TargetRow[];
  nodes: Record<string, NodeRow[]>;
  instances: InstanceRow[];
  /** 目标 ID → K8s API 直连凭据摘要。 */
  k8sCredentials: Record<string, { check: Record<string, unknown> } & Record<string, unknown>>;
  /** 实例 ID → 快照（最新的在前）。 */
  snapshots: Record<string, Record<string, unknown>[]>;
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
  userTimezone?: string;
  notifications: { id: string; title: string; body: string; read: boolean }[];
  /** 平台区（超级管理员）。 */
  tenants: Record<string, unknown>[];
  plans: Record<string, unknown>[];
  signupMode: "disabled" | "open" | "approval";
  signupError?: string;
  signupRequests: components["schemas"]["SignupRequestRecord"][];
  runtimeGate: boolean;
  runtimeVerificationStatus: "passed" | "failed";
  runtimeVerifications: components["schemas"]["RuntimeVerification"][];
  verificationSettings?: components["schemas"]["RuntimeVerificationSettings"];
  runtimes: Record<string, unknown>[];
  desktopReleases: Record<string, unknown>[];
  desktopPolicies: {
    channel: "stable" | "beta";
    recommended_version: string;
    minimum_version: string;
    update_url: string;
  }[];
  agentVersions: Record<string, unknown>[];
  // 公网中继的平台开关与证书续期申请（确认事项 34/53、49）。
  relaySettings: components["schemas"]["RelaySettings"];
  /** 模型网关的平台设置（D-084 第 148、150、152、155 项）。 */
  modelGatewaySettings: components["schemas"]["ModelGatewaySettings"];
  relayRenewals: components["schemas"]["RelayCertRenewal"][];
  // 平台提供的沙箱驱动（D-084，第 119 / 126 项）。
  sandboxDriverSettings: components["schemas"]["SandboxDriverSettings"];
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

/** 沙箱目标与驱动的能力（M7-1）：现有驱动休眠为暂停，没有单实例上限。 */
function sandboxCapabilities(persistence: "disk" | "pause") {
  return {
    persistence,
    hibernate: "pause",
    egress: "tunnel",
    hosting: "self-hosted",
    user_isolation: true,
    custom_image: false,
    max_run_seconds: 0,
  };
}

const noLimits = { max_cpu_millis: 0, max_memory_bytes: 0, max_disk_bytes: 0 };

export async function mockApi(page: Page, opts: MockOptions): Promise<MockState> {
  const state: MockState = {
    signupMode: opts.signupMode ?? "disabled",
    signupRequests: [],
    runtimeGate: opts.runtimeGate ?? false,
    runtimeVerificationStatus: opts.runtimeVerificationStatus ?? "passed",
    runtimeVerifications: [],
    rollouts: [],
    domains: [],
    domainVerificationReady: true,
    ssoConfig: null,
    exportRequests: [],
    breakGlassGrants: [],
    securityPolicy: {
      min_sandbox_level: "standard",
      allow_member_capabilities: true,
      break_glass_approval: "notify",
    },
    usageRequests: [],
    usageReports: {
      project: [
        {
          key: "prj_web",
          label: "Web",
          metrics: {
            instance_running_seconds: 5400,
            vcpu_seconds: 10800,
            memory_gib_seconds: 21600,
            storage_gib_hours: 12.5,
            snapshot_storage_gib_hours: 2,
            wake_count: 3,
            image_build_seconds: 1800,
            image_storage_gib_hours: 4,
          },
        },
        {
          key: "prj_api",
          label: "API",
          metrics: {
            instance_running_seconds: 8100,
            vcpu_seconds: 16200,
            memory_gib_seconds: 32400,
            storage_gib_hours: 7.5,
            snapshot_storage_gib_hours: 1,
            wake_count: 2,
            image_build_seconds: 0,
            image_storage_gib_hours: 0,
          },
        },
      ],
      member: [
        {
          key: "usr_1",
          label: "Alice Zhang",
          metrics: {
            instance_running_seconds: 13500,
            vcpu_seconds: 27000,
            memory_gib_seconds: 54000,
            storage_gib_hours: 20,
            snapshot_storage_gib_hours: 3,
            wake_count: 5,
            image_build_seconds: 1800,
            image_storage_gib_hours: 4,
          },
        },
      ],
      instance: [],
      target: [],
      instance_class: [],
      target_scope: [],
      // 按自定义镜像分组（D-084 第 90 项）：只有两项镜像指标
      custom_image: [
        {
          key: "cim_web",
          label: "Web toolchain",
          metrics: {
            instance_running_seconds: 0,
            vcpu_seconds: 0,
            memory_gib_seconds: 0,
            storage_gib_hours: 0,
            snapshot_storage_gib_hours: 0,
            wake_count: 0,
            image_build_seconds: 1800,
            image_storage_gib_hours: 4,
          },
        },
      ],
    },
    personalTokens: [],
    serviceAccounts: [],
    serviceAccountKeys: {},
    skills: [],
    mcps: [],
    mcpProxyRequests: [],
    plugins: [],
    pluginVersions: [],
    assignments: [],
    uploads: [],
    classes: [],
    lifecycle: [],
    memberDefaults: {},
    projectQuotas: {},
    memberQuotas: {},
    providers: [],
    secrets: [],
    rules: [],
    presets: [],
    requests: [],
    writes: [],
    targets: [],
    nodes: {},
    instances: [],
    k8sCredentials: {},
    snapshots: {},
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
    userTimezone: undefined,
    tenants: [],
    plans: [],
    runtimes: [],
    desktopReleases: [],
    desktopPolicies: ["stable", "beta"].map((channel) => ({
      channel: channel as "stable" | "beta",
      recommended_version: "",
      minimum_version: "",
      update_url: `/downloads/desktop/${channel}/`,
    })),
    agentVersions: [],
    modelGatewaySettings: {
      new_tenant_allow_model_virtual_keys: false,
      personal_tokens_manage_model_keys: false,
      audit_virtual_key_requests: false,
      effort_rounding: "up",
    },
    relaySettings: {
      platform_entry_chooser: "tenant_admin",
      cert_renewal: "auto",
      relay_available: true,
    },
    relayRenewals: [],
    sandboxDriverSettings: {
      hidden_drivers: [],
      registered_drivers: ["daytona", "e2b", "opensandbox", "vercel"],
    },
    notifications: opts.notifications ?? [],
  };
  const role = ROLE[opts.persona];
  const now = "2026-10-10T08:00:00Z";
  let credentialSequence = 0;
  let serviceAccountSequence = 0;
  const serviceAccountTenants = new Map<string, string>();
  const makeCredential = (
    request: components["schemas"]["CreateApiTokenRequest"],
    prefix: "ogt" | "ogk",
  ): components["schemas"]["CreatedApiToken"] => {
    const sequence = ++credentialSequence;
    const last4 = sequence.toString().padStart(4, "0");
    return {
      id: `tok_${sequence}`,
      name: request.name,
      prefix: `${prefix}_test`,
      last4,
      scopes: request.scopes,
      expires_at: new Date(Date.now() + request.expires_in_days * 86_400_000).toISOString(),
      created_at: new Date().toISOString(),
      token: `${prefix}_test_only_shown_once_${last4}`,
    };
  };
  state.members = [
    {
      user_id: "usr_1",
      email: "alice@example.com",
      name: "Alice Zhang",
      role: role ?? "tenant_admin",
      status: "active",
      joined_at: now,
      last_login_at: now,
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
    instance("ins_bob-dev", {
      session_deadline: "2026-10-25T08:00:00Z",
      planned_restart_at: "2026-10-25T07:35:00Z",
    }),
    instance("ins_bob-old", { state: "stopped", desired_state: "stopped" }),
    instance("ins_carol-api", { project_id: "prj_api", owner_id: "usr_3", state: "hibernated" }),
  ];
  state.snapshots = {
    "ins_bob-old": [
      {
        id: "snp_2",
        instance_id: "ins_bob-old",
        type: "pre_rebuild",
        status: "failed",
        size_bytes: 0,
        error: "pack volumes: disk read error",
        created_at: now,
      },
      {
        id: "snp_1",
        instance_id: "ins_bob-old",
        type: "manual",
        status: "available",
        size_bytes: 3 * 1024 * 1024 * 1024,
        format_version: 2,
        referenced_bytes: 5 * 1024 * 1024 * 1024,
        created_at: now,
        completed_at: now,
      },
    ],
  };
  state.classes = [
    {
      id: "icl_std",
      key: "standard-2c4g",
      name: "Standard",
      cpu_millis: 2000,
      memory_bytes: 4 * GiB,
      disk_bytes: 20 * GiB,
      sandbox_level: "standard",
      allowed_target_types: ["docker"],
      allowed_project_ids: [],
      default: true,
    },
  ];
  state.presets = [
    { key: "package_managers", enabled: true, domains: ["registry.npmjs.org", "pypi.org"] },
    { key: "git_hosting", enabled: true, domains: ["github.com"] },
  ];
  state.requests = [
    {
      id: "egr_1",
      project_id: "prj_web",
      requested_by: "usr_2",
      domain: "*.internal.example.com",
      cidr: "",
      ports: [443],
      reason: "需要访问内部制品库",
      status: "pending",
      private: false,
      decision_reason: "",
      created_at: now,
    },
    {
      id: "egr_2",
      project_id: "prj_api",
      requested_by: "usr_3",
      domain: "api.example.org",
      cidr: "",
      ports: [],
      reason: "调用第三方 API",
      status: "pending",
      private: false,
      decision_reason: "",
      created_at: now,
    },
  ];
  const usage = {
    instances: 2,
    running_instances: 1,
    cpu_millis: 2000,
    memory_bytes: 4 * GiB,
    disk_bytes: 40 * GiB,
  };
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
      timezone: state.userTimezone,
    },
    tenants: role
      ? [
          {
            ...acme,
            status: state.tenants.find((t) => t.slug === acme.slug)?.status ?? "active",
            role,
          },
        ]
      : [],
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
      member_count: 1,
      instance_count: 2,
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
      member_count: 0,
      instance_count: 1,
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
    security_policy: state.securityPolicy,
    created_at: "2026-10-10T08:00:00Z",
  });

  state.tenants = [tenant(acme), { ...tenant(globex), status: "suspended" }];
  state.plans = [
    {
      id: "pln_default",
      key: "default",
      name: "标准版",
      default_quotas: { instances: 20, running_instances: 10 },
      is_default: true,
    },
    { id: "pln_pro", key: "pro", name: "专业版", default_quotas: {}, is_default: false },
  ];
  state.runtimes = [
    {
      id: "rtv_1",
      version: "0.3.0",
      image: `registry.example.com/opengent/runtime@sha256:${"a".repeat(64)}`,
      t3_version: "0.0.46",
      runtime_agent_version: "0.3.0",
      min_client_version: "0.3.0",
      agent_constraints: {},
      features: [],
      status: "published",
      is_default: true,
      blocked_reason: "",
      created_at: now,
    },
    {
      id: "rtv_2",
      version: "0.4.0",
      image: `registry.example.com/opengent/runtime@sha256:${"b".repeat(64)}`,
      t3_version: "0.0.47",
      runtime_agent_version: "0.4.0",
      min_client_version: "0.3.0",
      agent_constraints: {},
      features: [],
      status: "testing",
      is_default: false,
      blocked_reason: "",
      created_at: now,
    },
  ];
  state.agentVersions = [
    {
      id: "agv_2",
      agent_key: "claude-code",
      version: "2.1.40",
      status: "published",
      channel: "stable",
      compatible_runtime: ">=0.3",
      blocked_reason: "",
      created_at: now,
    },
    {
      id: "agv_1",
      agent_key: "claude-code",
      version: "2.1.10",
      status: "blocked",
      compatible_runtime: "",
      blocked_reason: "安全问题",
      created_at: now,
    },
  ];

  await page.route("**/api/v1/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.replace(/^\/api\/v1/, "");
    const method = req.method();
    const key = `${method} ${path}`;

    if (key === "GET /branding") {
      return json(route, 200, { branding: { display_name: "OpenGent" }, default_locale: "zh-CN" });
    }
    if (key === "GET /auth/signup-options") return json(route, 200, { mode: state.signupMode });
    if (key === "POST /auth/signup") {
      const body = req.postDataJSON() as components["schemas"]["SignupRequest"];
      state.writes.push({ key, body });
      if (state.signupMode === "disabled") return error(route, 403, "PERMISSION_DENIED");
      if (state.signupError)
        return error(route, state.signupError === "RATE_LIMITED" ? 429 : 409, state.signupError);
      return route.fulfill({ status: 202 });
    }
    if (key === "POST /auth/signup:verify") {
      const body = req.postDataJSON() as { token: string };
      state.writes.push({ key, body });
      if (body.token !== "ogs_test") return error(route, 400, "INVALID_ARGUMENT");
      if (state.signupMode === "disabled") return error(route, 403, "PERMISSION_DENIED");
      if (state.signupMode === "approval")
        return json(route, 200, { status: "pending_approval", tenant_slug: "acme" });
      state.loggedIn = true;
      return json(route, 200, {
        status: "approved",
        tenant_slug: "acme",
        access_token: "signup-at",
        expires_in: 900,
      });
    }
    if (key === "POST /auth/login") {
      const body = req.postDataJSON() as { email: string; password: string };
      if (body.password !== PASSWORD) return error(route, 401, "INVALID_CREDENTIALS");
      if (state.ssoRequiredTenant)
        return json(route, 403, {
          error: {
            code: "SSO_REQUIRED",
            message: "SSO_REQUIRED",
            details: { tenant_slug: state.ssoRequiredTenant },
          },
        });
      state.loggedIn = true;
      return json(route, 200, {
        access_token: "at",
        token_type: "Bearer",
        expires_in: 900,
        must_change_password: state.mustChangePassword,
      });
    }
    if (key === "POST /auth/oidc:verification-info") {
      const previewBody = req.postDataJSON() as { token: string };
      if (previewBody.token !== "ogv_test") return error(route, 401, "UNAUTHENTICATED");
      return json(route, 200, { tenant_name: acme.name });
    }
    if (key === "POST /auth/oidc:verify") {
      const verifyBody = req.postDataJSON() as { token: string };
      state.writes.push({ key, body: verifyBody });
      if (verifyBody.token !== "ogv_test") return error(route, 401, "UNAUTHENTICATED");
      state.loggedIn = true;
      return json(route, 200, {
        access_token: "at",
        token_type: "Bearer",
        expires_in: 900,
        must_change_password: false,
        return_to: "/admin/t/acme/projects",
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
    if (key === "POST /auth/native/authorizations") {
      const b = req.postDataJSON() as { redirect_uri: string; state?: string };
      state.writes.push({ key, body: b });
      return json(route, 201, {
        redirect_url: `${b.redirect_uri}?code=ogn_test&state=${b.state ?? ""}`,
        expires_at: new Date(Date.now() + 120_000).toISOString(),
      });
    }
    if (key === "PATCH /me") {
      const update = req.postDataJSON() as { timezone?: string };
      state.preferenceUpdates.push(update);
      if (Object.hasOwn(update, "timezone")) state.userTimezone = update.timezone || undefined;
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
      const tq = (url.searchParams.get("q") ?? "").toLowerCase();
      const tids = url.searchParams.getAll("id");
      const tstatus = url.searchParams.get("status");
      const items = state.tenants.filter(
        (x) =>
          (tids.length === 0 || tids.includes(String(x.id))) &&
          (!tstatus || x.status === tstatus) &&
          (!tq ||
            String(x.name).toLowerCase().includes(tq) ||
            String(x.slug).toLowerCase().includes(tq)),
      );
      const tsize = Number(url.searchParams.get("page_size") ?? 0);
      return json(route, 200, {
        items: tsize > 0 ? items.slice(0, tsize) : items,
        ...(url.searchParams.get("include_total") === "true" ? { total: items.length } : {}),
        ...(tsize > 0 && items.length > tsize ? { next_page_token: `off_${tsize}` } : {}),
      });
    }
    const getTenant = /^GET \/tenants\/([^/:]+)$/.exec(key);
    if (getTenant) {
      const t = [acme, globex].find((x) => x.slug === getTenant[1] || x.id === getTenant[1]);
      if (!t || (opts.persona !== "superAdmin" && t !== acme))
        return error(route, 404, "NOT_FOUND");
      return json(
        route,
        200,
        state.tenants.find((row) => row.id === t.id),
      );
    }
    const enter = /^POST \/tenants\/([^/:]+):enter-view$/.exec(key);
    if (enter) {
      state.enterViewCalls.push(enter[1]!);
      return route.fulfill({ status: 204 });
    }
    const body = () => {
      const b = req.postDataJSON() as Record<string, unknown>;
      state.writes.push({ key, body: b });
      return b;
    };
    // Only create responses contain a credential; lists retain metadata alone.
    if (key === "GET /me/api-tokens") return json(route, 200, { items: state.personalTokens });
    if (key === "POST /me/api-tokens") {
      const request = body() as components["schemas"]["CreateApiTokenRequest"];
      const created = makeCredential(request, "ogt");
      const { token: _token, ...metadata } = created;
      state.personalTokens.push(metadata);
      return json(route, 201, created);
    }
    const personalToken = /^DELETE \/me\/api-tokens\/([^/]+)$/.exec(key);
    if (personalToken) {
      const index = state.personalTokens.findIndex((item) => item.id === personalToken[1]);
      if (index === -1) return error(route, 404, "NOT_FOUND");
      state.personalTokens.splice(index, 1);
      state.writes.push({ key, body: undefined });
      return route.fulfill({ status: 204 });
    }
    if (path === "/service-accounts" || path.startsWith("/service-accounts/")) {
      if (opts.persona !== "tenantAdmin" && opts.persona !== "superAdmin") {
        return error(route, 403, "PERMISSION_DENIED");
      }
      const tenantHeader = req.headers()["x-opengent-tenant"];
      const currentTenant = [acme, globex].find(
        (item) => item.id === tenantHeader || item.slug === tenantHeader,
      );
      if (!currentTenant || (opts.persona !== "superAdmin" && currentTenant.id !== acme.id)) {
        return error(route, 404, "NOT_FOUND");
      }
      if (key === "GET /service-accounts") {
        return json(route, 200, {
          items: state.serviceAccounts.filter(
            (item) => (serviceAccountTenants.get(item.id) ?? acme.id) === currentTenant.id,
          ),
        });
      }
      if (key === "POST /service-accounts") {
        const request = body() as components["schemas"]["CreateServiceAccountRequest"];
        const account: components["schemas"]["ServiceAccount"] = {
          id: `sa_${++serviceAccountSequence}`,
          name: request.name,
          description: request.description ?? "",
          role: request.role,
          project_ids: request.project_ids ?? [],
          scopes: request.scopes,
          status: "active",
          key_count: 0,
          created_by: "usr_1",
          created_at: now,
          updated_at: now,
        };
        state.serviceAccounts.push(account);
        serviceAccountTenants.set(account.id, currentTenant.id);
        state.serviceAccountKeys[account.id] = [];
        return json(route, 201, account);
      }
      const accountPath = /^\/service-accounts\/([^/]+)(?:\/keys(?:\/([^/]+))?)?$/.exec(path);
      const account = state.serviceAccounts.find((item) => item.id === accountPath?.[1]);
      if (!account || (serviceAccountTenants.get(account.id) ?? acme.id) !== currentTenant.id) {
        return error(route, 404, "NOT_FOUND");
      }
      if (!path.includes("/keys")) {
        if (method === "GET") return json(route, 200, account);
        if (method === "PATCH") {
          Object.assign(account, body(), { updated_at: new Date().toISOString() });
          return json(route, 200, account);
        }
      }
      const keys = state.serviceAccountKeys[account.id] ?? [];
      if (method === "GET") return json(route, 200, { items: keys });
      if (method === "POST") {
        const request = body() as components["schemas"]["CreateServiceAccountKeyRequest"];
        if (request.rotate_from) {
          const previous = keys.find((item) => item.id === request.rotate_from);
          if (!previous) return error(route, 404, "NOT_FOUND");
          previous.expires_at = new Date(
            Date.now() + (request.overlap_hours ?? 24) * 3_600_000,
          ).toISOString();
        }
        const created = makeCredential({ ...request, scopes: account.scopes }, "ogk");
        const { token: _token, ...metadata } = created;
        keys.push(metadata);
        state.serviceAccountKeys[account.id] = keys;
        account.key_count = keys.length;
        return json(route, 201, created);
      }
      if (method === "DELETE") {
        const index = keys.findIndex((item) => item.id === accountPath?.[2]);
        if (index === -1) return error(route, 404, "NOT_FOUND");
        keys.splice(index, 1);
        account.key_count = keys.length;
        state.writes.push({ key, body: undefined });
        return route.fulfill({ status: 204 });
      }
    }
    // Skill、MCP 与插件。
    if (key === "GET /skills") return json(route, 200, { items: state.skills });
    if (key === "POST /skills") {
      const b = body();
      const sk = {
        id: `skl_${b.name}`,
        ...b,
        applicable_agents: b.applicable_agents ?? [],
        status: "active",
        mode: b.mode ?? "default",
        current_version: 0,
        description: b.description ?? "",
        created_by: "usr_1",
        created_at: now,
        updated_at: now,
      };
      state.skills.push(sk);
      return json(route, 201, sk);
    }
    const ver = /^POST \/(skills|agent-plugins)\/([^/:]+)\/versions$/.exec(key);
    if (ver) {
      const ct = req.headers()["content-type"] ?? "";
      const size = req.postDataBuffer()?.length ?? 0;
      state.uploads.push({ path: path, contentType: ct, size });
      if (ver[1] === "skills") {
        const sk = state.skills.find((x) => x.id === ver[2])!;
        sk.current_version = Number(sk.current_version) + 1;
        return json(route, 201, {
          id: `skv_${sk.current_version}`,
          version: sk.current_version,
          sha256: "ab".repeat(32),
          size_bytes: size,
          source: { type: "upload" },
          git_commit: "",
          created_by: "usr_1",
          created_at: now,
        });
      }
      const v = {
        id: `plv_${state.pluginVersions.length + 1}`,
        plugin_id: ver[2],
        version: state.pluginVersions.length + 1,
        sha256: "cd".repeat(32),
        size_bytes: size,
        source: ct.includes("json")
          ? { type: "git", ...(req.postDataJSON() as object) }
          : { type: "upload" },
        git_commit: "",
        manifest: {
          name: "jira",
          version: "1.0.0",
          description: "",
          commands: ["triage"],
          agents: [],
          skills: ["jira-search"],
          hooks: [{ event: "PostToolUse", matcher: "Bash", command: "./hooks/log.sh" }],
          mcp_servers: [
            { name: "jira", type: "http", command: "", url: "https://jira.example.com/mcp" },
          ],
          apps: [],
          env: ["JIRA_TOKEN"],
          domains: ["jira.example.com"],
        },
        approved: false,
        uncovered_domains: ["jira.example.com"],
        created_by: "usr_1",
        created_at: now,
      };
      state.pluginVersions.push(v);
      return json(route, 201, v);
    }
    const skillVersions = /^GET \/(skills|agent-plugins)\/([^/:]+)\/versions$/.exec(key);
    if (skillVersions) {
      return json(route, 200, {
        items:
          skillVersions[1] === "agent-plugins"
            ? state.pluginVersions.filter((v) => v.plugin_id === skillVersions[2])
            : [],
      });
    }
    if (key === "GET /mcp-servers") return json(route, 200, { items: state.mcps });
    if (key === "POST /mcp-servers" || key === "POST /mcp-proxy/servers") {
      const b = body();
      const remote = b.remote as { url: string; delivery_mode?: string } | undefined;
      const isGateway = key === "POST /mcp-proxy/servers";
      const m = {
        id: `mcp_${b.name}`,
        ...b,
        kind: isGateway ? "remote" : b.kind,
        remote: remote
          ? { ...remote, delivery_mode: isGateway ? "gateway" : (remote.delivery_mode ?? "direct") }
          : undefined,
        applicable_agents: b.applicable_agents ?? [],
        status: "active",
        mode: b.mode ?? "default",
        config_version: 1,
        description: b.description ?? "",
        uncovered_domains: remote && !isGateway ? [new URL(remote.url).hostname] : [],
        created_by: "usr_1",
        created_at: now,
        updated_at: now,
      };
      state.mcps.push(m);
      return json(route, 201, m);
    }
    const gwMcpUpdate = /^PATCH \/mcp-proxy\/servers\/([^/:]+)$/.exec(key);
    if (gwMcpUpdate) {
      const m = state.mcps.find((x) => x.id === gwMcpUpdate[1]);
      if (!m) return json(route, 404, { error: { code: "NOT_FOUND", message: "not found" } });
      const b = body();
      const remote = b.remote as Record<string, unknown> | undefined;
      Object.assign(m, b, {
        ...(remote ? { remote: { ...remote, delivery_mode: "gateway" } } : {}),
        uncovered_domains: [],
        updated_at: now,
      });
      return json(route, 200, m);
    }
    const mcpTest = /^POST \/mcp-servers\/([^/:]+):test$/.exec(key);
    if (mcpTest) {
      const m = state.mcps.find((x) => x.id === mcpTest[1]);
      if (!m) return json(route, 404, { error: { code: "NOT_FOUND", message: "not found" } });
      const remote = m.remote as { transport?: "streamable_http" | "sse" } | undefined;
      return json(route, 200, {
        ok: true,
        transport: remote?.transport ?? "streamable_http",
        status_code: 200,
        latency_ms: 42,
        checked_at: now,
      });
    }
    const mcpReqs = /^GET \/mcp-servers\/([^/:]+)\/requests$/.exec(key);
    if (mcpReqs) {
      const statusFilter = url.searchParams.get("status");
      const items = state.mcpProxyRequests.filter(
        (r) => r.mcp_server_id === mcpReqs[1] && (!statusFilter || r.status === statusFilter),
      );
      return json(route, 200, { items });
    }
    if (key === "GET /mcp-proxy/requests") {
      const statusFilter = url.searchParams.get("status");
      const serverFilter = url.searchParams.get("mcp_server_id");
      const items = state.mcpProxyRequests.filter(
        (r) =>
          (!statusFilter || r.status === statusFilter) &&
          (!serverFilter || r.mcp_server_id === serverFilter),
      );
      return json(route, 200, { items });
    }
    const mcpEgress = /^(GET|POST) \/(mcp-servers|agent-plugins)\/([^/:]+)\/egress(:allow)?$/.exec(
      key,
    );
    if (mcpEgress) {
      const m = (mcpEgress[2] === "mcp-servers" ? state.mcps : state.plugins).find(
        (x) => x.id === mcpEgress[3],
      )!;
      if (mcpEgress[1] === "POST") {
        const allowed = (body().domains as string[]) ?? [];
        m.uncovered_domains = ((m.uncovered_domains as string[]) ?? []).filter(
          (d) => !allowed.includes(d),
        );
      }
      const all =
        mcpEgress[2] === "mcp-servers" ? [new URL((m.remote as { url: string }).url).hostname] : [];
      return json(route, 200, {
        items: all.map((d) => ({
          domain: d,
          port: 443,
          status: (m.uncovered_domains as string[]).includes(d) ? "missing" : "allowed",
          request_id: "",
        })),
      });
    }
    if (key === "GET /agent-plugins") return json(route, 200, { items: state.plugins });
    if (key === "POST /agent-plugins") {
      const b = body();
      const pl = {
        id: `plg_${b.name}`,
        ...b,
        description: b.description ?? "",
        status: "active",
        mode: b.mode ?? "optional",
        current_version: 0,
        secret_refs: [],
        created_by: "usr_1",
        created_at: now,
        updated_at: now,
      };
      state.plugins.push(pl);
      return json(route, 201, pl);
    }
    const plUpdate = /^PATCH \/(skills|mcp-servers|agent-plugins)\/([^/:]+)$/.exec(key);
    if (plUpdate) {
      const list =
        plUpdate[1] === "skills"
          ? state.skills
          : plUpdate[1] === "mcp-servers"
            ? state.mcps
            : state.plugins;
      const x = list.find((y) => y.id === plUpdate[2])!;
      Object.assign(x, body());
      return json(route, 200, x);
    }
    const approve = /^POST \/agent-plugins\/([^/:]+)\/versions\/([^/:]+):approve$/.exec(key);
    if (approve) {
      const pl = state.plugins.find((x) => x.id === approve[1])!;
      const v = state.pluginVersions.find((x) => x.id === approve[2])!;
      body();
      v.approved = true;
      pl.current_version = v.version;
      return json(route, 200, pl);
    }
    if (key === "GET /capability-assignments") {
      const items = state.skills
        .filter((x) => x.scope === "tenant")
        .map((x) => ({
          capability_type: "skill",
          capability_id: x.id,
          name: x.name,
          scope: "tenant",
          tenant_mode: x.mode,
          project_mode: "",
          mode: x.mode,
        }));
      for (const a of state.assignments) {
        const it = items.find((x) => x.capability_id === a.capability_id);
        if (it && a.project_id) {
          it.project_mode = a.mode === "inherit" ? "" : String(a.mode);
          it.mode = a.mode === "inherit" ? it.tenant_mode : a.mode;
        }
      }
      return json(route, 200, { items });
    }
    if (key === "PUT /capability-assignments") {
      const b = body();
      state.assignments.push(b);
      if (!b.project_id) {
        const x = [...state.skills, ...state.mcps, ...state.plugins].find(
          (y) => y.id === b.capability_id,
        );
        if (x) x.mode = b.mode;
      }
      return json(route, 200, b);
    }
    if (key === "GET /usage/report" || key === "GET /usage/report/export") {
      state.usageRequests.push({
        path,
        params: Object.fromEntries(url.searchParams),
        tenant: req.headers()["x-opengent-tenant"],
        authorization: req.headers().authorization,
      });
      if (!["tenantAdmin", "superAdmin", "projectAdmin"].includes(opts.persona)) {
        return error(route, 403, "PERMISSION_DENIED");
      }
      const group = url.searchParams.get("group_by") ?? "project";
      if (!(group in state.usageReports)) return error(route, 400, "INVALID_ARGUMENT");
      const project = url.searchParams.get("project_id");
      if (opts.persona === "projectAdmin" && project && project !== "prj_web") {
        return error(route, 403, "PERMISSION_DENIED");
      }
      const rows = state.usageReports[group as keyof typeof state.usageReports];
      const items =
        group === "project"
          ? rows.filter(
              (row) =>
                (!project || row.key === project) &&
                (opts.persona !== "projectAdmin" || row.key === "prj_web"),
            )
          : rows;
      const totals = items.reduce(
        (sum, row) => ({
          instance_running_seconds:
            sum.instance_running_seconds + row.metrics.instance_running_seconds,
          vcpu_seconds: sum.vcpu_seconds + row.metrics.vcpu_seconds,
          memory_gib_seconds: sum.memory_gib_seconds + row.metrics.memory_gib_seconds,
          storage_gib_hours: sum.storage_gib_hours + row.metrics.storage_gib_hours,
          wake_count: sum.wake_count + row.metrics.wake_count,
          snapshot_storage_gib_hours:
            sum.snapshot_storage_gib_hours + row.metrics.snapshot_storage_gib_hours,
          image_build_seconds: sum.image_build_seconds + row.metrics.image_build_seconds,
          image_storage_gib_hours:
            sum.image_storage_gib_hours + row.metrics.image_storage_gib_hours,
        }),
        {
          instance_running_seconds: 0,
          vcpu_seconds: 0,
          memory_gib_seconds: 0,
          storage_gib_hours: 0,
          wake_count: 0,
          snapshot_storage_gib_hours: 0,
          image_build_seconds: 0,
          image_storage_gib_hours: 0,
        },
      );
      if (path.endsWith("/export")) {
        return route.fulfill({
          status: 200,
          contentType: "text/csv; charset=utf-8",
          headers: { "Content-Disposition": "attachment; filename=usage-report.csv" },
          body: [
            "key,label,instance_running_seconds,vcpu_seconds,memory_gib_seconds,storage_gib_hours,wake_count,snapshot_storage_gib_hours,image_build_seconds,image_storage_gib_hours",
            ...items.map((row) =>
              [
                row.key,
                row.label,
                row.metrics.instance_running_seconds,
                row.metrics.vcpu_seconds,
                row.metrics.memory_gib_seconds,
                row.metrics.storage_gib_hours,
                row.metrics.wake_count,
                row.metrics.snapshot_storage_gib_hours,
                row.metrics.image_build_seconds,
                row.metrics.image_storage_gib_hours,
              ].join(","),
            ),
          ].join("\r\n"),
        });
      }
      // 与服务端一致：报表游标分页，合计按全量计算；page_token 在模拟中是 `off_<行偏移>`。
      const size = state.usagePageSize ?? Number(url.searchParams.get("page_size") ?? 50);
      const offset = Number(url.searchParams.get("page_token")?.replace("off_", "") ?? 0);
      const next = offset + size < items.length ? `off_${offset + size}` : undefined;
      return json(route, 200, {
        group_by: group,
        from: url.searchParams.get("from"),
        to: url.searchParams.get("to"),
        tz: url.searchParams.get("tz"),
        items: items.slice(offset, offset + size),
        totals,
        ...(next ? { next_page_token: next } : {}),
      });
    }
    // 概览、审计、租户设置、Agent 目录。
    if (key === "GET /usage/daily") {
      const days = Number(url.searchParams.get("days") ?? 7);
      const items = Array.from({ length: days }, (_, i) => {
        const d = new Date(Date.now() - (days - 1 - i) * 86_400_000);
        return {
          date: d.toISOString().slice(0, 10),
          instance_running_seconds: 3600 * (i + 1),
          vcpu_seconds: 7200 * (i + 1),
          memory_gib_seconds: 0,
          storage_gib_hours: 0,
          wake_count: i === days - 1 ? 4 : 1,
          wake_duration_ms: 6000 * (i === days - 1 ? 4 : 1),
          wake_duration_count: i === days - 1 ? 4 : 1,
          wake_failed_count: 0,
        };
      });
      return json(route, 200, { items });
    }
    if (key === "GET /system-status") {
      if (opts.persona !== "tenantAdmin" && opts.persona !== "superAdmin") {
        return error(route, 403, "PERMISSION_DENIED");
      }
      const ready = state.targets.filter((t) => t.status === "ready").length;
      return json(route, 200, {
        status: ready === state.targets.length ? "ok" : "degraded",
        checked_at: now,
        items: [
          { key: "platform", status: "ok" },
          {
            key: "targets",
            status: ready === state.targets.length ? "ok" : "degraded",
            ready_count: ready,
            total_count: state.targets.length,
          },
          { key: "model_gateway", status: "ok" },
          { key: "egress", status: "ok" },
        ],
      });
    }
    if (key === "GET /operations") {
      if (
        opts.persona !== "tenantAdmin" &&
        opts.persona !== "superAdmin" &&
        opts.persona !== "projectAdmin"
      ) {
        return error(route, 403, "PERMISSION_DENIED");
      }
      const actorType = url.searchParams.get("actor_type");
      const status = url.searchParams.get("status");
      const seed = [
        {
          id: "op_seed_wake",
          project_id: "prj_web",
          instance_id: "ins_bob-dev",
          instance_name: "bob-dev",
          type: "wake",
          status: "succeeded",
          actor_type: "user",
          requested_by: "usr_2",
          error_code: "",
          error_message: "",
          created_at: now,
          finished_at: now,
        },
        {
          id: "op_seed_idle",
          project_id: "prj_web",
          instance_id: "ins_alice-api",
          instance_name: "alice-api",
          type: "hibernate",
          status: "succeeded",
          actor_type: "system",
          error_code: "",
          error_message: "",
          created_at: now,
          finished_at: now,
        },
      ];
      const items = seed.filter(
        (o) => (!actorType || o.actor_type === actorType) && (!status || o.status === status),
      );
      return json(route, 200, { items });
    }
    if (key === "GET /audit-logs") {
      const result = url.searchParams.get("result");
      const items = [
        {
          id: "aud_1",
          actor_type: "user",
          actor_id: "usr_1",
          actor_role: "tenant_admin",
          ip: "203.0.113.7",
          user_agent: "Mozilla/5.0",
          action: "createProject",
          resource_type: "project",
          resource_id: "prj_web",
          params: { name: "Web" },
          result: "success",
          created_at: now,
        },
        {
          id: "aud_2",
          actor_type: "user",
          actor_id: "usr_2",
          actor_role: "member",
          ip: "203.0.113.8",
          user_agent: "curl/8",
          action: "deleteTarget",
          resource_type: "target",
          resource_id: "tgt_main",
          params: { reason: "denied" },
          result: "failure",
          created_at: now,
        },
      ].filter((x) => !result || x.result === result);
      return json(route, 200, { items });
    }
    if (key === "PATCH /tenants/acme") {
      const row = state.tenants.find((t) => t.slug === "acme")!;
      Object.assign(row, body());
      return json(route, 200, row);
    }
    if (key === "GET /tenants/acme/export") {
      state.exportRequests.push({
        params: Object.fromEntries(url.searchParams),
        authorization: req.headers().authorization,
      });
      return route.fulfill({
        status: 200,
        contentType: "application/zip",
        headers: { "Content-Disposition": 'attachment; filename="opengent-acme.zip"' },
        body: Buffer.from("504b0506000000000000000000000000000000000000", "hex"),
      });
    }
    if (key === "GET /tenant-domains") return json(route, 200, { items: state.domains });
    if (key === "POST /tenant-domains") {
      const b = body();
      const domain = {
        id: `tdm_${state.domains.length + 1}`,
        tenant_id: req.headers()["x-opengent-tenant"] ?? acme.id,
        domain: String(b.domain),
        verification_token: "proof",
        status: "pending" as const,
        auto_join: false,
        require_sso: false,
        txt_record_name: `_opengent-verification.${b.domain}`,
        txt_record_value: "opengent-verification=proof",
        created_by: "usr_1",
        created_at: now,
        updated_at: now,
      };
      state.domains.push(domain);
      return json(route, 201, domain);
    }
    const domainAction = /^(PATCH|POST|DELETE) \/tenant-domains\/([^/:]+)(:verify)?$/.exec(key);
    if (domainAction) {
      const domain = state.domains.find((d) => d.id === domainAction[2]);
      if (!domain) return error(route, 404, "NOT_FOUND");
      if (domainAction[3]) {
        state.writes.push({ key, body: {} });
        if (!state.domainVerificationReady)
          return json(route, 409, {
            error: {
              code: "INVALID_STATE",
              message: "DNS pending",
              details: {
                txt_record_name: domain.txt_record_name,
                txt_record_value: domain.txt_record_value,
              },
            },
          });
        domain.status = "verified";
        domain.verified_at = now;
      } else if (domainAction[1] === "DELETE") {
        state.writes.push({ key, body: {} });
        state.domains = state.domains.filter((d) => d !== domain);
        return route.fulfill({ status: 204 });
      } else {
        const b = body();
        if (domain.status !== "verified" || (b.require_sso && !state.ssoConfig?.enabled))
          return error(route, 409, "INVALID_STATE");
        Object.assign(domain, b);
      }
      return json(route, 200, domain);
    }
    if (key === "PUT /tenants/acme/branding") {
      const row = state.tenants.find((t) => t.slug === "acme")!;
      row.branding = body();
      return json(route, 200, row);
    }
    if (key === "PUT /tenants/acme/security-policy") {
      const b = body();
      if (
        b.allow_direct_model_keys === false &&
        state.providers.some((x) => x.credential_mode === "direct")
      ) {
        return json(route, 409, {
          error: {
            code: "INVALID_STATE",
            message: "x",
            details: {
              model_provider_ids: state.providers
                .filter((x) => x.credential_mode === "direct")
                .map((x) => x.id),
            },
          },
        });
      }
      if (b.min_sandbox_level === "gvisor") {
        return json(route, 409, {
          error: {
            code: "INVALID_STATE",
            message: "x",
            details: { instance_classes: ["standard-2c4g"] },
          },
        });
      }
      state.securityPolicy = { ...state.securityPolicy, ...b };
      state.tenants.find((t) => t.slug === "acme")!.security_policy = state.securityPolicy;
      return json(route, 200, tenant(acme));
    }
    if (key === "GET /tenants/acme/sso")
      return state.ssoConfig ? json(route, 200, state.ssoConfig) : error(route, 404, "NOT_FOUND");
    if (key === "PUT /tenants/acme/sso") {
      const b = body();
      state.ssoConfig = { ...b, client_secret_last4: "abcd" };
      return json(route, 200, {
        ...b,
        client_secret_last4: "abcd",
        callback_url: "https://opengent.example.com/api/v1/auth/oidc/acme/callback",
        login_url: "https://opengent.example.com/api/v1/auth/oidc/acme/authorize",
        default_role: b.default_role ?? "",
      });
    }
    if (key === "GET /agents") {
      return json(route, 200, {
        items: [
          {
            id: "agt_cc",
            key: "claude-code",
            display_name: "Claude Code",
            t3_provider: "claudeAgent",
            executable: "claude",
            env_requirements: [],
            auth_methods: [],
            enabled_by_default: true,
          },
        ],
      });
    }
    if (key === "GET /agents/claude-code/versions") {
      return json(route, 200, { items: state.agentVersions });
    }
    const getPolicy = /^GET \/lifecycle-policies\/(project)\/([^/]+)$/.exec(key);
    if (getPolicy) {
      const p = state.lifecycle.find((x) => x.level === "project" && x.scope_id === getPolicy[2]);
      return json(
        route,
        200,
        p ?? { level: "project", scope_id: getPolicy[2], settings: {}, bounded: false },
      );
    }
    if (key === "POST /egress-rule-requests") {
      const b = body();
      const r = {
        id: `egr_${state.requests.length + 1}`,
        requested_by: "usr_1",
        cidr: "",
        ports: [],
        status: "pending",
        private: false,
        decision_reason: "",
        created_at: now,
        ...b,
      };
      state.requests.push(r);
      return json(route, 201, r);
    }
    // 配置。
    if (key === "GET /instance-classes") return json(route, 200, { items: state.classes });
    if (key === "POST /instance-classes") {
      const b = body();
      if (
        b.sandbox_level !== "standard" &&
        (b.allowed_target_types as string[]).some((type) => type === "docker" || type === "ssh")
      ) {
        return error(route, 400, "INVALID_ARGUMENT");
      }
      const c = { id: `icl_${b.key}`, ...b };
      if (b.default) for (const x of state.classes) x.default = false;
      state.classes.push(c);
      return json(route, 201, c);
    }
    const cls = /^(PUT|DELETE) \/instance-classes\/([^/:]+)$/.exec(key);
    if (cls) {
      // 接口按规格 ID 寻址（#343）。
      const c = state.classes.find((x) => x.id === cls[2]);
      if (!c) return error(route, 404, "NOT_FOUND");
      if (cls[1] === "DELETE") {
        state.classes = state.classes.filter((x) => x !== c);
        return route.fulfill({ status: 204 });
      }
      const b = body();
      if (b.default) for (const x of state.classes) x.default = false;
      Object.assign(c, b, { key: c.key });
      return json(route, 200, c);
    }
    if (key === "GET /lifecycle-policies") return json(route, 200, { items: state.lifecycle });
    const lc = /^(PUT|DELETE) \/lifecycle-policies\/([^/]+)\/([^/]+)$/.exec(key);
    if (lc) {
      state.lifecycle = state.lifecycle.filter((x) => !(x.level === lc[2] && x.scope_id === lc[3]));
      if (lc[1] === "DELETE") return route.fulfill({ status: 204 });
      const p = {
        level: lc[2]!,
        scope_id: lc[3]!,
        settings: body(),
        bounded: false,
        updated_at: new Date().toISOString(),
      };
      state.lifecycle.push(p);
      return json(route, 200, p);
    }
    if (key === "GET /lifecycle-policies:effective") {
      const values: Record<string, unknown> = {
        idle_timeout_minutes: 120,
        member_adjustable: true,
        keep_awake_max_hours: 49,
        pending_approval_hold_minutes: 0,
        hibernate_grace_seconds: 60,
        member_pin_allowed: false,
        deletion_grace_hours: 24,
        reclaim_after_days: 30,
        reclaim_notice_days: [7, 1],
        snapshot_on_reclaim: true,
        archive_retention_days: 30,
        snapshot_interval_hours: 0,
        snapshot_retain: 7,
      };
      const sources: Record<string, string> = Object.fromEntries(
        Object.keys(values).map((k) => [k, "platform"]),
      );
      const project = url.searchParams.get("project_id");
      for (const layer of ["tenant", "project"]) {
        const p = state.lifecycle.find(
          (x) => x.level === layer && (layer === "tenant" || x.scope_id === project),
        );
        for (const [k, v] of Object.entries(p?.settings ?? {})) {
          values[k] = v;
          sources[k] = layer;
        }
      }
      return json(route, 200, {
        values,
        sources,
        member_idle_timeout: { adjustable: true, min_minutes: 10, max_minutes: 0 },
      });
    }
    if (key === "GET /quotas") {
      return json(route, 200, {
        tenant: {
          limits: {
            instances: 50,
            running_instances: 20,
            cpu_cores: 64,
            memory_gib: 128,
            storage_gib: 1000,
          },
          usage,
        },
        member_defaults: { instances: 3, running_instances: 2, ...state.memberDefaults },
        admin_member_defaults: state.memberDefaults,
        images: {
          custom_images: 2,
          custom_images_limit: 10,
          storage_bytes: 1.5 * GiB,
          storage_limit_gib: 20,
          build_seconds: 1260,
          build_minutes_limit: 600,
          build_period_start: "2026-10-01T00:00:00Z",
        },
      });
    }
    if (key === "PUT /quotas/member-defaults") {
      state.memberDefaults = body() as Record<string, number>;
      return json(route, 200, {});
    }
    const pq = /^(GET|PUT) \/projects\/([^/:]+)\/quota$/.exec(key);
    if (pq) {
      if (pq[1] === "PUT") state.projectQuotas[pq[2]!] = body() as Record<string, number>;
      return json(route, 200, {
        limits: state.projectQuotas[pq[2]!] ?? {},
        usage: { ...usage, custom_images: 1 },
      });
    }
    const mq = /^(GET|PUT) \/tenants\/acme\/members\/([^/:]+)\/quota$/.exec(key);
    if (mq) {
      if (mq[1] === "PUT") state.memberQuotas[mq[2]!] = body() as Record<string, number>;
      const override = state.memberQuotas[mq[2]!] ?? {};
      return json(route, 200, {
        override,
        effective: { instances: 3, running_instances: 2, ...override },
        usage,
      });
    }
    if (key === "GET /model-providers") return json(route, 200, { items: state.providers });
    if (key === "POST /model-providers") {
      const b = body();
      const p = {
        id: `mpr_${b.type}`,
        ...b,
        base_url: b.base_url ?? "",
        secret_id: "sec_key",
        api_key_last4: String(b.api_key).slice(-4),
        allowed_project_ids: b.allowed_project_ids ?? [],
        credential_mode: b.credential_mode ?? "substitute",
        created_at: now,
        updated_at: now,
      };
      delete (p as Record<string, unknown>).api_key;
      state.providers.push(p);
      return json(route, 201, p);
    }
    if (key === "GET /secrets") {
      const scope = url.searchParams.get("scope");
      return json(route, 200, { items: state.secrets.filter((x) => !scope || x.scope === scope) });
    }
    if (key === "POST /secrets") {
      const b = body();
      if (b.type === "env" && !/^[A-Z_][A-Z0-9_]*$/.test(String(b.env_name)))
        return error(route, 400, "INVALID_ARGUMENT");
      const sec = {
        id: `sec_${b.name}`,
        ...b,
        env_name: b.env_name ?? "",
        file_name: b.file_name ?? "",
        description: b.description ?? "",
        allowed_project_ids: b.allowed_project_ids ?? [],
        last4: String(b.value).slice(-4),
        created_by: "usr_1",
        created_at: now,
        updated_at: now,
      };
      delete (sec as Record<string, unknown>).value;
      state.secrets.push(sec);
      return json(route, 201, sec);
    }
    if (key === "GET /egress-rules") return json(route, 200, { items: state.rules });
    if (key === "POST /egress-rules") {
      const b = body();
      const r = {
        id: `egr_rule_${state.rules.length + 1}`,
        domain: b.domain ?? "",
        cidr: b.cidr ?? "",
        ports: (b.ports as number[] | undefined) ?? [80, 443],
        action: b.action,
        project_id: b.project_id,
        expires_at: b.expires_at,
        description: b.description ?? "",
        source: "manual",
        private: String(b.cidr ?? "").startsWith("10."),
        created_by: "usr_1",
        created_at: now,
      };
      state.rules.push(r);
      return json(route, 201, r);
    }
    const delRule = /^DELETE \/egress-rules\/([^/:]+)$/.exec(key);
    if (delRule) {
      state.rules = state.rules.filter((x) => x.id !== delRule[1]);
      return route.fulfill({ status: 204 });
    }
    if (key === "GET /egress-presets") return json(route, 200, { items: state.presets });
    const preset = /^PUT \/egress-presets\/([^/:]+)$/.exec(key);
    if (preset) {
      const p = state.presets.find((x) => x.key === preset[1])!;
      p.enabled = Boolean(body().enabled);
      return json(route, 200, { items: state.presets });
    }
    if (key === "GET /egress-rule-requests") {
      const st = url.searchParams.get("status");
      const items = state.requests.filter((x) => !st || x.status === st);
      return json(route, 200, {
        items,
        ...(url.searchParams.get("include_total") === "true" ? { total: items.length } : {}),
      });
    }
    const decide = /^POST \/egress-rule-requests\/([^/:]+):(approve|reject)$/.exec(key);
    if (decide) {
      const r = state.requests.find((x) => x.id === decide[1])!;
      const b = body();
      r.status = decide[2] === "approve" ? "approved" : "rejected";
      r.decision_reason = (b.reason as string) ?? "";
      return json(route, 200, r);
    }
    if (key === "GET /egress-blocks") {
      const host = url.searchParams.get("host");
      const items = [
        {
          id: "blk_1",
          instance_id: "ins_bob-dev",
          project_id: "prj_web",
          host: "evil.example.net",
          addr: "198.51.100.7",
          port: 443,
          reason: "domain_not_allowed",
          count: 12,
          first_seen_at: now,
          last_seen_at: now,
        },
        {
          id: "blk_2",
          instance_id: "ins_bob-dev",
          project_id: "prj_web",
          host: "metadata.google.internal",
          addr: "169.254.169.254",
          port: 80,
          reason: "address_not_allowed",
          count: 1,
          first_seen_at: now,
          last_seen_at: now,
        },
      ].filter((b) => !host || b.host.includes(host));
      return json(route, 200, { items });
    }
    // 机器与节点。
    if (key === "GET /targets") {
      const project = url.searchParams.get("project_id");
      const items = project
        ? state.targets.filter((x) => x.visibility === "tenant" || x.project_ids.includes(project))
        : state.targets;
      return json(route, 200, { items });
    }
    if (key === "GET /sandbox-drivers") {
      return json(route, 200, {
        items: [
          {
            driver: "e2b",
            hosting: ["self-hosted"],
            capabilities: sandboxCapabilities("pause"),
            limits: noLimits,
            egress_modes: ["tunnel", "platform"],
          },
          {
            driver: "opensandbox",
            hosting: ["self-hosted"],
            capabilities: { ...sandboxCapabilities("disk"), hosting: "self-hosted" },
            limits: noLimits,
            egress_modes: ["tunnel"],
          },
        ],
        relay_available: true,
        relay_selectable: true,
      });
    }
    // 沙箱平台凭据（M2 U5）：Key "good-key" 通过校验；当前 Key 健康时失败的新 Key 不替换。
    const sbCred = /^(GET|PUT|POST) \/targets\/([^/:]+)\/sandbox-credential(:verify)?$/.exec(key);
    if (sbCred) {
      const [, method, id, verify] = sbCred;
      const x = state.targets.find((t) => t.id === id);
      if (!x?.sandbox) return error(route, 404, "NOT_FOUND");
      const sb = x.sandbox;
      const view = () => ({ key_last4: sb.key_last4, check: sb.check, updated_at: now });
      if (method === "GET" && !verify)
        return sb.key_last4 ? json(route, 200, view()) : error(route, 404, "NOT_FOUND");
      if (method === "POST" && verify) return json(route, 200, view());
      const body = req.postDataJSON() as { api_key: string };
      state.writes.push({ key, body: { api_key_last4: body.api_key.slice(-4) } });
      const ok = body.api_key === "good-key";
      const check = {
        ok,
        reachable: true,
        authorized: ok,
        checked_at: now,
        ...(ok ? {} : { error: "401 unauthorized" }),
      };
      if (sb.check?.ok === true && !ok) {
        return json(route, 400, {
          error: {
            code: "INVALID_ARGUMENT",
            message: "rejected",
            request_id: "req_test",
            details: { field: "api_key", check },
          },
        });
      }
      sb.key_last4 = body.api_key.slice(-4);
      sb.check = check;
      x.status = ok ? "ready" : "not_ready";
      // E2B：校验通过后预先构建默认版本与默认规格的模板（M2 U7）。
      if (ok && sb.driver === "e2b") {
        sb.templates = [
          {
            name: "opengent-0a1b2c3d4e5f-c2-m4096",
            image: "registry.example.com/opengent/runtime:1.0.0",
            cpu_count: 2,
            memory_mb: 4096,
            status: "ready",
            error: "",
            updated_at: now,
          },
        ];
      }
      return json(route, 200, view());
    }
    const k8sCred = /^(GET|PUT|POST) \/targets\/([^/:]+)\/k8s-(credential|rbac)(:verify)?$/.exec(
      key,
    );
    if (k8sCred) {
      const [, method, id, what, verify] = k8sCred;
      if (what === "rbac")
        return json(route, 200, {
          manifest: "apiVersion: v1\nkind: Namespace\n# opengent-platform",
        });
      const stored = state.k8sCredentials[id!];
      if (method === "GET" && !verify)
        return stored ? json(route, 200, stored) : error(route, 404, "NOT_FOUND");
      if (method === "POST" && verify) {
        if (!stored) return error(route, 404, "NOT_FOUND");
        // 补齐权限后凭据健康，但 RBAC 清单早于 og-registry 权限：只有告警（第 86 项）。
        stored.check = {
          ...stored.check,
          ok: true,
          missing: [],
          warnings: [
            {
              code: "custom_image_pull_secret",
              message: "集群内的隧道组件没有写入镜像拉取 Secret og-registry 的权限……",
              detail:
                "the in-cluster tunnel component may not create the og-registry image pull secret",
            },
          ],
        };
        return json(route, 200, stored);
      }
      const b = body();
      state.writes.push({ key, body: b });
      const cred = {
        kind: b.kind,
        api_server: b.api_server ?? "https://kubeconfig.example:6443",
        token_last4: String(b.token ?? "abcd").slice(-4),
        insecure_skip_tls_verify: false,
        check: {
          ok: false,
          reachable: true,
          version: "v1.31.2",
          missing: ["create daemonsets.apps in opengent-system"],
          storage_classes: ["local-path"],
          runtime_classes: [],
          warnings: [],
          checked_at: now,
        },
        updated_at: now,
      };
      // 在线轮换：当前凭据健康时，未通过校验的新凭据不替换（错误详情带新凭据的校验结果）。
      if (stored?.check.ok === true)
        return json(route, 400, {
          error: {
            code: "INVALID_ARGUMENT",
            message: "rejected",
            request_id: "req_test",
            details: { field: "credential", check: cred.check },
          },
        });
      state.k8sCredentials[id!] = cred;
      return json(route, 200, cred);
    }
    if (key === "POST /targets") {
      const body = req.postDataJSON() as {
        name: string;
        type: TargetRow["type"];
        labels: Record<string, string>;
        access_mode?: "agent" | "api";
        sandbox?: Record<string, unknown>;
      };
      if (body.sandbox) state.writes.push({ key, body });
      const x: TargetRow = {
        id: `tgt_${body.name}`,
        name: body.name,
        type: body.type,
        access_mode: body.access_mode ?? "agent",
        visibility: "tenant",
        project_ids: [],
        min_sandbox_level: "standard",
        labels: body.labels ?? {},
        status: "pending",
        nodes_total: 0,
        nodes_ready: 0,
        created_at: now,
        ...(body.sandbox
          ? {
              sandbox: {
                region: "",
                data_processor: "",
                platform_entry: "direct",
                options: {},
                capabilities: sandboxCapabilities(
                  body.sandbox.driver === "opensandbox" ? "disk" : "pause",
                ),
                limits: noLimits,
                egress_mode: "tunnel",
                egress_modes: body.sandbox.driver === "e2b" ? ["tunnel", "platform"] : ["tunnel"],
                egress_pending: 0,
                ...body.sandbox,
                running_instances: 0,
                key_last4: "",
                relay_available: true,
                instances_on_other_entry: 0,
                platform_entry_migration: "keep_until_rebuild",
                settings: { strict_account_checks: false, custom_images: true },
                driver_offered: true,
                platform_entry_editable: true,
                relay_selectable: true,
              },
            }
          : {}),
      };
      state.targets.push(x);
      state.nodes[x.id] = [];
      return json(route, 201, x);
    }
    // 原生出站策略预览（M7-6）：e2b 目标支持，固定的翻译结果与损失。
    const egressTr = /^GET \/targets\/([^/:]+)\/egress-translation$/.exec(key);
    if (egressTr) {
      const x = state.targets.find((t) => t.id === egressTr[1]);
      if (!x?.sandbox) return error(route, 404, "NOT_FOUND");
      const supported = x.sandbox.driver === "e2b";
      return json(route, 200, {
        egress_mode: x.sandbox.egress_mode ?? "tunnel",
        supported,
        platform_addresses: supported ? ["gw.opengent.test:8443", "gw.opengent.test:8444"] : [],
        allow_domains: supported ? ["*.github.com", "github.com", "registry.npmjs.org"] : [],
        deny_cidrs: [],
        deny_domains: [],
        losses: supported
          ? [
              { code: "dns_resolver_open", dropped: false, rules: [] },
              { code: "port_unreachable", dropped: true, rules: ["git.example.com:22"] },
            ]
          : [],
        max_rules: 0,
      });
    }
    const tgt = /^(GET|PATCH|DELETE) \/targets\/([^/:]+)$/.exec(key);
    if (tgt) {
      const x = state.targets.find((t) => t.id === tgt[2]);
      if (!x) return error(route, 404, "NOT_FOUND");
      if (tgt[1] === "PATCH") {
        // platform_entry 与 egress_mode（M7-6）属于沙箱配置（D-080）。
        const {
          platform_entry,
          platform_entry_migration,
          egress_mode,
          acknowledge_egress_losses,
          sandbox_settings,
          ...rest
        } = req.postDataJSON() as Record<string, unknown>;
        // 目标设置（D-083）：省略的项不变。
        if (sandbox_settings !== undefined) {
          state.writes.push({ key, body: { sandbox_settings } });
          if (x.sandbox) {
            x.sandbox.settings = {
              ...(x.sandbox.settings as Record<string, unknown>),
              ...(sandbox_settings as Record<string, unknown>),
            };
          }
        }
        if (platform_entry_migration !== undefined) {
          state.writes.push({ key, body: { platform_entry_migration } });
          if (x.sandbox) x.sandbox.platform_entry_migration = platform_entry_migration;
        }
        if (egress_mode !== undefined) {
          state.writes.push({ key, body: { egress_mode, acknowledge_egress_losses } });
          if (egress_mode === "platform" && acknowledge_egress_losses !== true) {
            return error(route, 400, "INVALID_ARGUMENT");
          }
          if (x.sandbox) {
            x.sandbox.egress_mode = egress_mode;
            x.sandbox.capabilities = {
              ...(x.sandbox.capabilities as Record<string, unknown>),
              egress: egress_mode,
            };
          }
        }
        Object.assign(x, rest);
        if (platform_entry && x.sandbox) x.sandbox.platform_entry = platform_entry;
      }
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
      const targetType = state.targets.find((t) => t.id === tok[1])?.type;
      if (targetType === "kubernetes") {
        return json(route, 201, {
          token: "ogn_test",
          expires_at: "2099-01-01T00:00:00Z",
          install_command: `(set +x; set -euo pipefail; umask 077; og_tmp=$(mktemp -d); trap 'rm -rf "$og_tmp"' EXIT; printf '%s' 'ogn_test' > "$og_tmp/token"; curl -fsSL --proto '=https' --proto-redir '=https' 'https://opengent.example.com/install/opengent-operator.tgz' -o "$og_tmp/opengent-operator.tgz"; helm upgrade --install opengent-operator "$og_tmp/opengent-operator.tgz" --namespace opengent-system --create-namespace --set-string platform.enrollAddr='opengent.example.com:8443' --set-string platform.hubAddr='opengent.example.com:8444' --set-string platform.serverName='opengent.example.com' --set-string platform.caFingerprint='abc123' --set-file registration.token="$og_tmp/token")`,
        });
      }
      return json(route, 201, {
        token: "ogn_test",
        expires_at: "2099-01-01T00:00:00Z",
        install_command: `(set +x; set -euo pipefail; umask 077; og_token_file=$(mktemp); trap 'rm -f "$og_token_file"' EXIT; printf '%s' 'ogn_test' > "$og_token_file"; curl -fsSL --proto '=https' --proto-redir '=https' https://opengent.example.com/install/node.sh | sudo bash -s -- --url https://opengent.example.com --mode '${targetType === "ssh" ? "ssh" : "docker"}' --enroll opengent.example.com:8443 --hub opengent.example.com:8444 --server-name opengent.example.com --ca-fingerprint abc123 --token-file "$og_token_file")`,
      });
    }
    const nodes = /^GET \/targets\/([^/:]+)\/nodes$/.exec(key);
    if (nodes) {
      const list = (state.nodes[nodes[1]!] ??= []);
      if (tokenIssued && list.length === 0 && ++nodePolls >= state.registerAfterPolls) {
        const k8s = state.targets.find((t) => t.id === nodes[1])?.type === "kubernetes";
        list.push(
          makeNode("nod_new", {
            hostname: k8s ? "prod-cluster" : "fresh-host",
            status: "pending",
            ...(k8s
              ? {
                  form_factor: "kubernetes",
                  cluster: {
                    version: "v1.36.2+k3s1",
                    nodes: [
                      {
                        name: "k3s-a",
                        ready: true,
                        arch: "arm64",
                        os_image: "Ubuntu 24.04",
                        kernel: "6.8.0",
                        container_runtime: "containerd://2.1",
                        allocatable: { cpu_millis: 8000, memory_bytes: 32 * GiB, disk_bytes: 0 },
                      },
                      {
                        name: "k3s-b",
                        ready: false,
                        arch: "arm64",
                        os_image: "Ubuntu 24.04",
                        kernel: "6.8.0",
                        container_runtime: "containerd://2.1",
                        allocatable: { cpu_millis: 4000, memory_bytes: 16 * GiB, disk_bytes: 0 },
                      },
                    ],
                    storage_classes: [
                      {
                        name: "local-path",
                        provisioner: "rancher.io/local-path",
                        is_default: true,
                        allow_expansion: false,
                      },
                    ],
                    runtime_classes: [{ name: "gvisor", handler: "runsc" }],
                  },
                }
              : {}),
          }),
        );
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
    const createGrant = /^POST \/instances\/([^/:]+)\/break-glass-grants$/.exec(key);
    const grantRoute =
      /^(GET|POST) \/break-glass-grants(?:\/([^/:]+)(?::(approve|deny|revoke|connect))?)?$/.exec(
        key,
      );
    if (createGrant || grantRoute) {
      const tenantHeader = req.headers()["x-opengent-tenant"];
      if (tenantHeader !== acme.id && tenantHeader !== acme.slug) {
        return error(route, 404, "NOT_FOUND");
      }
      if (createGrant) {
        const instance = state.instances.find((item) => item.id === createGrant[1]);
        if (!instance) return error(route, 404, "NOT_FOUND");
        const request = body() as components["schemas"]["CreateBreakGlassGrantRequest"];
        const approvalMode = state.securityPolicy.break_glass_approval ?? "notify";
        const createdAt = new Date().toISOString();
        const duration = request.duration_minutes ?? 60;
        const grant: components["schemas"]["BreakGlassGrant"] = {
          id: `bgg_${state.breakGlassGrants.length + 1}`,
          kind: "break_glass",
          instance_id: instance.id,
          project_id: instance.project_id,
          owner_id: instance.owner_id,
          requester_id: "usr_1",
          reason: request.reason,
          duration_minutes: duration,
          include_filesystem: request.include_filesystem ?? false,
          approval_mode: approvalMode,
          status: approvalMode === "notify" ? "active" : "pending",
          created_at: createdAt,
          ...(approvalMode === "notify"
            ? {
                activated_at: createdAt,
                expires_at: new Date(Date.now() + duration * 60_000).toISOString(),
              }
            : { approval_deadline: new Date(Date.now() + 30 * 60_000).toISOString() }),
        };
        state.breakGlassGrants.unshift(grant);
        return json(route, 201, grant);
      }
      if (key === "GET /break-glass-grants") {
        const instanceId = url.searchParams.get("instance_id");
        return json(route, 200, {
          items: state.breakGlassGrants.filter(
            (grant) => !instanceId || grant.instance_id === instanceId,
          ),
        });
      }
      const grant = state.breakGlassGrants.find((item) => item.id === grantRoute?.[2]);
      if (!grant) return error(route, 404, "NOT_FOUND");
      if (method === "GET") return json(route, 200, grant);
      const action = grantRoute?.[3];
      state.writes.push({ key, body: undefined });
      if (action === "connect") {
        if (grant.status !== "active") return error(route, 409, "INVALID_STATE");
        if (grant.requester_id !== "usr_1") return error(route, 403, "PERMISSION_DENIED");
        return json(route, 200, {
          environment_url: `https://${grant.instance_id}.example.com`,
          pairing_url: `https://${grant.instance_id}.example.com/#pairing=test`,
          pairing_credential: "test-only-readonly-pairing",
          expires_at: new Date(Date.now() + 60_000).toISOString(),
        } satisfies components["schemas"]["ConnectResponse"]);
      }
      if (action === "approve" || action === "deny") {
        if (grant.status !== "pending") return error(route, 409, "INVALID_STATE");
        if (grant.owner_id !== "usr_1") return error(route, 403, "PERMISSION_DENIED");
        grant.status = action === "approve" ? "active" : "denied";
        grant.decided_by = "usr_1";
        grant.decided_at = new Date().toISOString();
        delete grant.approval_deadline;
        if (action === "approve") {
          grant.activated_at = grant.decided_at;
          grant.expires_at = new Date(Date.now() + grant.duration_minutes * 60_000).toISOString();
        }
      }
      if (action === "revoke") {
        if (grant.status !== "pending" && grant.status !== "active") {
          return error(route, 409, "INVALID_STATE");
        }
        grant.status = "revoked";
        grant.revoked_by = "usr_1";
        grant.revoked_at = new Date().toISOString();
      }
      return json(route, 200, grant);
    }
    if (key === "GET /instance-stats") {
      const byState: Record<string, number> = {};
      for (const i of state.instances) byState[i.state] = (byState[i.state] ?? 0) + 1;
      return json(route, 200, { total: state.instances.length, by_state: byState });
    }
    if (key === "GET /instances") {
      const q = url.searchParams;
      const states = q.getAll("state");
      const items = state.instances.filter(
        (i) =>
          (!q.get("project_id") || i.project_id === q.get("project_id")) &&
          (states.length === 0 || states.includes(i.state)) &&
          (!q.get("owner_id") || i.owner_id === q.get("owner_id")) &&
          (!q.get("target_id") || i.target_id === q.get("target_id")) &&
          (!q.get("custom_image_id") ||
            i.custom_image_id === q.get("custom_image_id") ||
            i.pending_image?.custom_image_id === q.get("custom_image_id")) &&
          (!q.get("q") || i.name.toLowerCase().includes(q.get("q")!.toLowerCase())),
      );
      // 与服务端一致：游标分页（模拟中 page_token 是 `off_<行偏移>`，未指定 page_size 时一次返回全部）。
      const size = Number(q.get("page_size") ?? items.length);
      const offset = Number(q.get("page_token")?.replace("off_", "") ?? 0);
      const next = size > 0 && offset + size < items.length ? `off_${offset + size}` : undefined;
      return json(route, 200, {
        items: size > 0 ? items.slice(offset, offset + size) : items,
        ...(next ? { next_page_token: next } : {}),
      });
    }
    const snaps = /^(GET|DELETE) \/instances\/([^/:]+)\/snapshots(?:\/([^/:]+))?$/.exec(key);
    if (snaps) {
      const list = state.snapshots[snaps[2]!] ?? [];
      if (snaps[1] === "GET") return json(route, 200, { items: list });
      state.snapshots[snaps[2]!] = list.filter((x) => x.id !== snaps[3]);
      return route.fulfill({ status: 204 });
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
      if (instAct[1] === "POST" && req.postData())
        state.writes.push({ key, body: req.postDataJSON() });
      const action =
        instAct[1] === "DELETE"
          ? url.searchParams.get("force") === "true"
            ? "purge"
            : "delete"
          : instAct[3]!;
      if (action === "upgrade") {
        const b = req.postDataJSON() as { runtime_version_id?: string };
        i.pending_runtime_version_id =
          b.runtime_version_id ?? String(state.runtimes.find((rt) => rt.is_default)?.id);
        if (i.state !== "running") return json(route, 200, { instance: i });
        i.state = "restarting";
        const op = {
          id: `op_${operations.size + 1}`,
          instance_id: i.id,
          type: "restart",
          polls: 0,
        };
        operations.set(op.id, op);
        return json(route, 202, {
          instance: i,
          operation: { ...op, status: "running", created_at: now },
        });
      }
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
      const instance = state.instances.find((i) => i.id === op.instance_id);
      if (instance?.pending_runtime_version_id && op.type === "restart") {
        instance.runtime_version_id = instance.pending_runtime_version_id;
        instance.pending_runtime_version_id = undefined;
        instance.state = "running";
      }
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
      const p: ProjectRow = {
        id: `prj_${body.slug}`,
        ...body,
        status: "active",
        created_at: now,
        member_count: 0,
        instance_count: 0,
      };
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
      if (pm[1] === "GET") {
        const mq = (url.searchParams.get("q") ?? "").toLowerCase();
        return json(route, 200, {
          items: list.filter(
            (m) =>
              !mq ||
              m.email.toLowerCase().includes(mq) ||
              (m.name ?? "").toLowerCase().includes(mq),
          ),
        });
      }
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
      if (tm[1] === "GET") {
        const mq = (url.searchParams.get("q") ?? "").toLowerCase();
        const ids = url.searchParams.getAll("user_id");
        return json(route, 200, {
          items: state.members.filter(
            (m) =>
              (ids.length === 0 || ids.includes(m.user_id)) &&
              (!mq ||
                m.email.toLowerCase().includes(mq) ||
                (m.name ?? "").toLowerCase().includes(mq)),
          ),
        });
      }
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
    const platform = platformRoute(key, url, state, body, now);
    if (platform) return json(route, platform.status, platform.body);
    return error(route, 404, "NOT_FOUND");
  });
  return state;
}

/** 平台区接口：返回响应，不处理时返回 undefined。 */
function platformRoute(
  key: string,
  url: URL,
  state: MockState,
  body: () => Record<string, unknown>,
  now: string,
): { status: number; body: unknown } | undefined {
  const ok = (b: unknown, status = 200) => ({ status, body: b });
  const invalidState = () =>
    ok({ error: { code: "INVALID_STATE", message: "verification required" } }, 409);
  if (key === "GET /signup-requests")
    return ok({
      items: state.signupRequests.filter(
        (r) => !url.searchParams.get("status") || r.status === url.searchParams.get("status"),
      ),
    });
  const signupAction = /^POST \/signup-requests\/([^/:]+):(approve|reject)$/.exec(key);
  if (signupAction) {
    const b = body();
    const request = state.signupRequests.find((r) => r.id === signupAction[1])!;
    request.status = signupAction[2] === "approve" ? "approved" : "rejected";
    request.reject_reason = typeof b?.reason === "string" ? b.reason : undefined;
    request.decided_at = now;
    return ok(request);
  }
  const available = /^GET \/tenants\/([^/:]+)\/available-plans$/.exec(key);
  if (available) return ok({ items: state.plans.filter((p) => p.self_service) });
  const changePlan = /^POST \/tenants\/([^/:]+):change-plan$/.exec(key);
  if (changePlan) {
    const tenant = state.tenants.find((t) => t.id === changePlan[1] || t.slug === changePlan[1])!;
    tenant.plan_id = body().plan_id;
    return ok(tenant);
  }
  const reports = /^GET \/runtimes\/([^/:]+)\/verifications$/.exec(key);
  if (reports) {
    const runtime = state.runtimes.find((r) => r.version === reports[1])!;
    return ok({
      items: state.runtimeVerifications.filter((r) => r.runtime_version_id === runtime.id),
    });
  }
  const verify = /^POST \/runtimes\/([^/:]+):verify$/.exec(key);
  if (verify) {
    body();
    const runtime = state.runtimes.find((r) => r.version === verify[1])!;
    const report: components["schemas"]["RuntimeVerification"] = {
      id: `rvf_${state.runtimeVerifications.length + 1}`,
      runtime_version_id: String(runtime.id),
      status: state.runtimeVerificationStatus,
      tenant_id: "tnt_acme",
      report: {
        checks: [
          {
            name: "t3",
            status: state.runtimeVerificationStatus === "passed" ? "pass" : "fail",
            detail: "0.0.47",
          },
          { name: "codex", status: "skip", detail: "not installed" },
        ],
        duration_ms: 1200,
      },
      error: "",
      created_by: "usr_1",
      created_at: now,
      updated_at: now,
      finished_at: now,
    };
    state.runtimeVerifications.unshift(report);
    runtime.latest_verification = { id: report.id, status: report.status };
    return ok(report, 202);
  }
  if (key === "POST /tenants") {
    const b = body();
    const t = {
      id: `tnt_${b.slug}`,
      slug: b.slug,
      name: b.name,
      status: "active",
      plan_id: b.plan_id ?? "pln_default",
      default_locale: b.default_locale,
      default_timezone: b.default_timezone,
      quota_overrides: {},
      quotas: {},
      branding: {},
      security_policy: { min_sandbox_level: "standard", allow_member_capabilities: true },
      created_at: now,
    };
    state.tenants.push(t);
    const admin = b.admin as { email: string };
    return ok(
      {
        tenant: t,
        admin: {
          user_id: "usr_new",
          email: admin.email,
          created: true,
          initial_password: "Init-Pass-123",
        },
        default_project_id: "prj_default",
      },
      201,
    );
  }
  const tenantDelete = /^POST \/tenants\/([^/:]+):(delete|restore)$/.exec(key);
  if (tenantDelete) {
    const row = state.tenants.find((t) => t.id === tenantDelete[1] || t.slug === tenantDelete[1])!;
    const b = body();
    if (tenantDelete[2] === "delete") {
      if (b.confirm_slug !== row.slug)
        return { status: 400, body: { error: { code: "VALIDATION_FAILED" } } };
      row.previous_status = row.status;
      row.status = "deleting";
      row.delete_after = "2026-11-18T08:00:00Z";
    } else {
      row.status = row.previous_status ?? "active";
      delete row.delete_after;
    }
    return ok(row);
  }
  if (key === "GET /runtime-rollouts") return ok({ items: state.rollouts });
  if (key === "POST /runtime-rollouts") {
    const b = body() as components["schemas"]["CreateRuntimeRolloutRequest"];
    const runtime = state.runtimes.find((r) => r.id === b.runtime_version_id);
    if (
      state.runtimeGate &&
      (!b.force || !b.reason?.trim()) &&
      (runtime?.latest_verification as { status?: string } | undefined)?.status !== "passed"
    )
      return invalidState();
    const rollout = {
      ...b,
      // 与服务端相同：省略时为 100 / 20，非 canary 策略的比例固定为 100。
      canary_percent: b.strategy === "canary" ? (b.canary_percent ?? 100) : 100,
      failure_threshold_percent: b.failure_threshold_percent ?? 20,
      id: `rrl_${state.rollouts.length + 1}`,
      status: "active" as const,
      pause_reason: "",
      created_by: "usr_1",
      created_at: now,
      updated_at: now,
      progress: { pending: 2, upgrading: 0, applied: 0, failed: 0, remaining_eligible: 3 },
    };
    state.rollouts.unshift(rollout);
    for (const rt of state.runtimes) rt.is_default = rt.id === b.runtime_version_id;
    return ok(rollout, 201);
  }
  const rolloutAction = /^POST \/runtime-rollouts\/([^/:]+):(pause|resume|cancel|promote)$/.exec(
    key,
  );
  if (rolloutAction) {
    const rollout = state.rollouts.find((r) => r.id === rolloutAction[1])!;
    const b = body();
    if (rolloutAction[2] === "promote") rollout.canary_percent = Number(b.canary_percent);
    else {
      rollout.status =
        rolloutAction[2] === "pause"
          ? "paused"
          : rolloutAction[2] === "resume"
            ? "active"
            : "cancelled";
      rollout.pause_reason = rollout.status === "paused" ? "manual" : "";
    }
    return ok(rollout);
  }
  const tenantAction = /^POST \/tenants\/([^/:]+):(suspend|resume)$/.exec(key);
  if (tenantAction) {
    body();
    const t = state.tenants.find((x) => x.slug === tenantAction[1] || x.id === tenantAction[1])!;
    t.status = tenantAction[2] === "suspend" ? "suspended" : "active";
    return ok(t);
  }
  const setPlan = /^PUT \/tenants\/([^/:]+)\/plan$/.exec(key);
  if (setPlan) {
    const b = body();
    const t = state.tenants.find((x) => x.slug === setPlan[1] || x.id === setPlan[1])!;
    Object.assign(t, b);
    return ok(t);
  }
  if (key === "GET /plans") return ok({ items: state.plans });
  const plan = /^PATCH \/plans\/([^/:]+)$/.exec(key);
  if (plan) {
    const p = state.plans.find((x) => x.id === plan[1])!;
    Object.assign(p, body());
    return ok(p);
  }
  if (key === "GET /runtimes") return ok({ items: state.runtimes });
  if (key === "POST /runtimes") {
    const b = body();
    const r = {
      id: `rtv_${state.runtimes.length + 1}`,
      agent_constraints: {},
      features: [],
      ...b,
      status: "testing",
      is_default: false,
      blocked_reason: "",
      created_at: now,
    };
    state.runtimes.push(r);
    return ok(r, 201);
  }
  const rt = /^POST \/runtimes\/([^/:]+):(publish|set-default|deprecate|block)$/.exec(key);
  if (rt) {
    const b = body();
    const r = state.runtimes.find((x) => x.version === rt[1])!;
    if (rt[2] === "set-default") {
      if (
        state.runtimeGate &&
        (!b.force || typeof b.reason !== "string" || !b.reason.trim()) &&
        (r.latest_verification as { status?: string } | undefined)?.status !== "passed"
      )
        return invalidState();
      for (const x of state.runtimes) x.is_default = x === r;
    } else {
      r.status = { publish: "published", deprecate: "deprecated", block: "blocked" }[rt[2]!];
      if (rt[2] === "block") r.blocked_reason = b?.reason ?? "";
    }
    return ok(r);
  }
  const agent = /^PATCH \/agents\/([^/:]+)$/.exec(key);
  if (agent) return ok({ key: agent[1], ...body() });
  if (key === "POST /agents/claude-code/versions") {
    const b = body();
    const v = {
      id: `agv_${state.agentVersions.length + 1}`,
      agent_key: "claude-code",
      compatible_runtime: "",
      ...b,
      status: "testing",
      blocked_reason: "",
      created_at: now,
    };
    state.agentVersions.unshift(v);
    return ok(v, 201);
  }
  const av =
    /^POST \/agents\/claude-code\/versions\/([^/:]+):(verify|publish|deprecate|block)$/.exec(key);
  if (av) {
    const b = body();
    const v = state.agentVersions.find((x) => x.version === av[1] || x.id === av[1])!;
    v.status = {
      verify: "verified",
      publish: "published",
      deprecate: "deprecated",
      block: "blocked",
    }[av[2]!];
    if (av[2] === "publish") v.channel = b?.channel;
    if (av[2] === "block") v.blocked_reason = b?.reason ?? "";
    return ok(v);
  }
  if (key === "GET /platform/overview") {
    const days = Number(url.searchParams.get("days") ?? "7");
    const byState: Record<string, number> = {};
    let runningCpu = 0;
    let runningMem = 0;
    for (const inst of state.instances) {
      if (inst.state === "purged") continue;
      byState[inst.state] = (byState[inst.state] ?? 0) + 1;
      if (inst.state === "running") {
        runningCpu += inst.resources.cpu_millis;
        runningMem += inst.resources.memory_bytes;
      }
    }
    const instTotal = Object.values(byState).reduce((a, b) => a + b, 0);
    const allNodes = Object.values(state.nodes).flat();
    const daily = Array.from({ length: days }, (_, idx) => {
      const d = new Date(Date.now() - (days - 1 - idx) * 86_400_000).toISOString().slice(0, 10);
      return {
        date: d,
        instance_running_seconds: (idx + 2) * 3600,
        vcpu_seconds: (idx + 2) * 7200,
        memory_gib_seconds: (idx + 2) * 14_400,
        storage_gib_hours: 48,
        wake_count: idx === days - 1 ? 6 : 2,
        wake_duration_ms: idx === days - 1 ? 9000 : 3000,
        wake_duration_count: idx === days - 1 ? 5 : 2,
        wake_failed_count: idx === days - 1 ? 1 : 0,
      };
    });
    return ok({
      counts: {
        tenants_total: state.tenants.length,
        tenants_active: state.tenants.filter((t) => t.status === "active").length,
        tenants_suspended: state.tenants.filter((t) => t.status === "suspended").length,
        tenants_deleting: state.tenants.filter((t) => t.status === "deleting").length,
        signup_requests_pending: state.signupRequests.filter((r) => r.status === "pending_approval")
          .length,
        projects_total: state.projects.length + 1,
        projects_active: state.projects.filter((p) => p.status === "active").length,
        users_total: state.members.length + 1,
        users_active: state.members.filter((m) => m.status === "active").length + 1,
      },
      instances: {
        total: instTotal,
        by_state: byState,
        running_cpu_millis: runningCpu,
        running_memory_bytes: runningMem,
      },
      targets: {
        tenant_targets_total: state.targets.length,
        tenant_targets_ready: state.targets.filter((t) => t.status === "ready").length,
        tenant_nodes_total: allNodes.length,
        tenant_nodes_ready: allNodes.filter((n) => n.status === "ready").length,
        pool_targets_total: 1,
        pool_targets_ready: 1,
        pool_nodes_total: 1,
        pool_nodes_ready: 1,
      },
      image_builds: { active: 0, failed_24h: 0 },
      daily,
      top_tenants: state.tenants.map((t, idx) => ({
        id: String(t.id),
        slug: String(t.slug),
        name: String(t.name),
        status: String(t.status),
        projects_count: idx === 0 ? state.projects.length : 1,
        instances_total: idx === 0 ? instTotal : 0,
        running_instances: idx === 0 ? (byState.running ?? 0) : 0,
        running_cpu_millis: idx === 0 ? runningCpu : 0,
        running_memory_bytes: idx === 0 ? runningMem : 0,
        created_at: String(t.created_at ?? now),
      })),
      system_status: {
        status: "ok",
        checked_at: now,
        items: [
          { key: "database", status: "ok" },
          { key: "queue", status: "ok" },
          { key: "tunnel", status: "ok" },
          { key: "model_gateway", status: "ok" },
          { key: "object_store", status: "ok" },
          { key: "registry", status: "ok" },
          { key: "image_build", status: "ok" },
          { key: "pool_targets", status: "ok", ready_count: 1, total_count: 1 },
        ],
      },
    });
  }
  if (key === "GET /platform/projects") {
    const q = url.searchParams.get("q") ?? "";
    const tenantID = url.searchParams.get("tenant_id");
    const items = [
      {
        id: "prj_web",
        tenant_id: "tnt_acme",
        tenant_slug: "acme",
        tenant_name: "Acme",
        slug: "web",
        name: "Web",
        status: "active",
        member_count: 3,
        instance_count: 2,
        created_at: now,
      },
      {
        id: "prj_ops",
        tenant_id: "tnt_globex",
        tenant_slug: "globex",
        tenant_name: "Globex",
        slug: "ops",
        name: "Ops",
        status: "archived",
        member_count: 1,
        instance_count: 0,
        created_at: now,
      },
    ].filter(
      (x) =>
        (!q || x.name.toLowerCase().includes(q.toLowerCase())) &&
        (!tenantID || x.tenant_id === tenantID),
    );
    return ok({ items });
  }
  if (key === "GET /platform/users") {
    const q = url.searchParams.get("q") ?? "";
    const items = [
      {
        id: "usr_1",
        email: "alice@example.com",
        name: "Alice Zhang",
        status: "active",
        is_super_admin: true,
        tenants: [],
        last_login_at: now,
        created_at: now,
      },
      {
        id: "usr_2",
        email: "bob@example.com",
        name: "Bob Li",
        status: "active",
        is_super_admin: false,
        tenants: [{ id: "tnt_acme", slug: "acme", role: "tenant_admin" }],
        created_at: now,
      },
    ].filter((x) => !q || `${x.name} ${x.email}`.toLowerCase().includes(q.toLowerCase()));
    return ok({ items });
  }
  if (key === "GET /platform/audit-logs") {
    const tenantID = url.searchParams.get("tenant_id");
    const items = [
      {
        id: "aud_p1",
        tenant_id: "tnt_globex",
        actor_type: "user",
        actor_id: "usr_1",
        actor_role: "super_admin",
        ip: "203.0.113.9",
        user_agent: "Mozilla/5.0",
        action: "suspendTenant",
        resource_type: "tenant",
        resource_id: "tnt_globex",
        params: {},
        result: "success",
        created_at: now,
      },
      {
        id: "aud_p2",
        actor_type: "user",
        actor_id: "usr_x",
        actor_role: "",
        ip: "198.51.100.4",
        user_agent: "curl/8",
        action: "login",
        resource_type: "user",
        resource_id: "",
        params: {},
        result: "failure",
        created_at: now,
      },
    ].filter((x) => !tenantID || x.tenant_id === tenantID);
    return ok({ items });
  }
  if (key === "GET /desktop-releases") {
    const channel = url.searchParams.get("channel");
    return ok({ items: state.desktopReleases.filter((r) => !channel || r.channel === channel) });
  }
  if (key === "GET /desktop-releases/policy") return ok({ items: state.desktopPolicies });
  const desktopPolicy = /^PUT \/desktop-releases\/policy\/(stable|beta)$/.exec(key);
  if (desktopPolicy) {
    const policy = state.desktopPolicies.find((p) => p.channel === desktopPolicy[1])!;
    Object.assign(policy, body());
    return ok(policy);
  }
  if (key === "GET /platform/model-gateway-settings") return ok(state.modelGatewaySettings);
  if (key === "PATCH /platform/model-gateway-settings") {
    state.modelGatewaySettings = {
      ...state.modelGatewaySettings,
      ...(body() as Partial<components["schemas"]["ModelGatewaySettings"]>),
    };
    return ok(state.modelGatewaySettings);
  }
  if (key === "GET /platform/relay-settings") return ok(state.relaySettings);
  if (key === "PUT /platform/relay-settings") {
    const b = body() as Pick<
      components["schemas"]["RelaySettings"],
      "platform_entry_chooser" | "cert_renewal"
    >;
    state.relaySettings = { ...state.relaySettings, ...b };
    return ok(state.relaySettings);
  }
  if (key === "GET /platform/sandbox-driver-settings") return ok(state.sandboxDriverSettings);
  if (key === "PUT /platform/sandbox-driver-settings") {
    const b = body() as Pick<components["schemas"]["SandboxDriverSettings"], "hidden_drivers">;
    state.sandboxDriverSettings = { ...state.sandboxDriverSettings, ...b };
    return ok(state.sandboxDriverSettings);
  }
  if (key === "GET /platform/relay-cert-renewals") return ok({ items: state.relayRenewals });
  const renewalAction = /^POST \/platform\/relay-cert-renewals\/([^/:]+):(approve|reject)$/.exec(
    key,
  );
  if (renewalAction) {
    const r = state.relayRenewals.find((x) => x.id === renewalAction[1]);
    if (!r) return ok({ error: { code: "NOT_FOUND", message: "not found" } }, 404);
    r.status = renewalAction[2] === "approve" ? "approved" : "rejected";
    r.decided_at = now;
    return ok(r);
  }
  if (key === "GET /settings") {
    return ok({
      verification: state.verificationSettings,
      branding: { display_name: "OpenGent" },
      default_locale: "zh-CN",
      default_timezone: "Asia/Shanghai",
      public_url: "https://console.example.com",
      env_domain: "env.console.example.com",
      updated_at: now,
    });
  }
  if (key === "PUT /settings") {
    const b = body();
    if (b.verification)
      state.verificationSettings =
        b.verification as components["schemas"]["RuntimeVerificationSettings"];
    return ok({
      ...b,
      verification: state.verificationSettings,
      public_url: "https://console.example.com",
      env_domain: "env.console.example.com",
      updated_at: now,
    });
  }
  return undefined;
}
