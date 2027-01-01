import type { Page } from "@playwright/test";
import type { components } from "@opengent/sdk";

import {
  type ApiCtx,
  type RouteTable,
  createIn,
  emptyArrays,
  emptyObjects,
  fill,
  filterBy,
  inMs,
  itemOf,
  last4,
  listProps,
  makeRuntime,
  matchesQuery,
  mountRoutes,
  okItem,
  paginate,
  pastDays,
  patchItem,
  pick,
  removeById,
  singletons,
  strFields,
  table,
} from "./mockRoute";

type S = components["schemas"];
type Rec = Record<string, unknown>;
type Notif = { id: string; title: string; body: string; read: boolean };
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
  notifications?: Notif[];
};

type ProjectRow = S["Project"];
type TenantMemberRow = S["TenantMember"];
type ProjectMemberRow = S["ProjectMember"];
type NodeRow = S["Node"];
type TargetRow = Omit<S["Target"], "access_mode" | "pool" | "sandbox"> & {
  access_mode?: "agent" | "api";
  pool?: boolean;
  sandbox?: Rec & { key_last4: string; check?: Rec };
};
type InstanceRow = Omit<S["Instance"], "state" | "pending_image" | "image_warning"> & {
  state: string;
  pending_image?: { custom_image_id: string | null };
  image_warning?: {
    code: "custom_image_unavailable";
    custom_image_id: string;
    runtime_version_id?: string;
    reason: string;
    occurred_at: string;
  };
};

const GiB = 1024 ** 3;
const NOW = "2026-10-10T08:00:00Z";
const STAMPS = { created_at: NOW, updated_at: NOW } as const;
const META = { created_by: "usr_1", ...STAMPS } as const;
const TEMPLATE_DRIVERS = new Set<unknown>(["e2b", "cubesandbox", "space"]);
const sandboxTemplatesFor = (driver: unknown) =>
  TEMPLATE_DRIVERS.has(driver)
    ? [
        {
          name: "opengent-0a1b2c3d4e5f-c2-m4096",
          image: "registry.example.com/opengent/runtime:1.0.0",
          cpu_count: 2,
          memory_mb: 4096,
          status: "ready",
          error: "",
          updated_at: NOW,
        },
      ]
    : undefined;
const K8S_PULL_SECRET_WARNING = {
  code: "custom_image_pull_secret",
  message: "集群内的隧道组件没有写入镜像拉取 Secret og-registry 的权限……",
  detail: "the in-cluster tunnel component may not create the og-registry image pull secret",
};
const k8sCheck = (ok: boolean) => ({
  ok,
  reachable: true,
  version: "v1.31.2",
  missing: ok ? [] : ["create daemonsets.apps in opengent-system"],
  storage_classes: ["local-path"],
  runtime_classes: [],
  warnings: ok ? [{ ...K8S_PULL_SECRET_WARNING }] : [],
  checked_at: NOW,
});
export const PASSWORD = "correct-horse-battery";
const res = (cpu_millis: number, memGiB: number, diskGiB: number) => ({
  cpu_millis,
  memory_bytes: memGiB * GiB,
  disk_bytes: diskGiB * GiB,
});
const rtImg = (ch: string) => `registry.example.com/opengent/runtime@sha256:${ch.repeat(64)}`;
const okStatuses = (keys: string) => keys.split(" ").map((key) => ({ key, status: "ok" }));
const STATUS_MAP: Record<string, string> = {
  verify: "verified",
  publish: "published",
  deprecate: "deprecated",
  block: "blocked",
};
const EGRESS_REQ_BASE = {
  requested_by: "usr_1",
  ports: [] as number[],
  ...fill("", "cidr decision_reason"),
  status: "pending",
  private: false,
  created_at: NOW,
};

export const makeNode = (id: string, over: Partial<NodeRow> = {}): NodeRow => ({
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
  capacity: res(8000, 16, 200),
  used: res(2000, 4, 20),
  running_instances: 1,
  ...fill(false, "cordoned draining"),
  firewall_healthy: true,
  firewall_status: "healthy",
  last_heartbeat_at: inMs(0),
  created_at: NOW,
  ...over,
});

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

const USAGE_KEYS =
  "instance_running_seconds vcpu_seconds memory_gib_seconds storage_gib_hours wake_count snapshot_storage_gib_hours image_build_seconds image_storage_gib_hours".split(
    " ",
  ) as (keyof S["UsageMetrics"])[];

const usageMetrics = (
  run: number,
  storage: number,
  snap: number,
  wake: number,
  build = 0,
  imgStorage = 0,
): S["UsageMetrics"] => ({
  instance_running_seconds: run,
  vcpu_seconds: run * 2,
  memory_gib_seconds: run * 4,
  storage_gib_hours: storage,
  snapshot_storage_gib_hours: snap,
  wake_count: wake,
  image_build_seconds: build,
  image_storage_gib_hours: imgStorage,
});

const sandboxCaps = (persistence: "disk" | "pause", custom_image = true) => ({
  persistence,
  hibernate: "pause",
  egress: "tunnel",
  hosting: "self-hosted",
  user_isolation: true,
  custom_image,
  max_run_seconds: 0,
});
const noLimits = fill(0, "max_cpu_millis max_memory_bytes max_disk_bytes");

const mkInstance = (id: string, over: Partial<InstanceRow> = {}): InstanceRow => ({
  id,
  project_id: "prj_web",
  owner_id: "usr_2",
  name: id.replace("ins_", ""),
  state: "running",
  desired_state: "running",
  instance_class: "standard-2c4g",
  resources: res(2000, 4, 20),
  target_id: "tgt_main",
  node_id: "nod_1",
  runtime_version_id: "rtv_1",
  ...fill("", "status_reason status_message"),
  pinned: false,
  last_active_at: inMs(-10 * 60_000),
  ...STAMPS,
  ...over,
});

const mkTarget = (
  over: Partial<TargetRow> & Pick<TargetRow, "id" | "name" | "type">,
): TargetRow => ({
  visibility: "tenant",
  project_ids: [],
  min_sandbox_level: "standard",
  labels: {},
  status: "pending",
  ...fill(0, "nodes_total nodes_ready"),
  created_at: NOW,
  ...over,
});

const dailyPoint = (date: string, run: number, wakes: number, extra: Rec = {}) => ({
  date,
  instance_running_seconds: run,
  vcpu_seconds: run * 2,
  ...fill(0, "memory_gib_seconds storage_gib_hours wake_failed_count"),
  wake_count: wakes,
  wake_duration_ms: 6000 * wakes,
  wake_duration_count: wakes,
  ...extra,
});

const mkProject = (
  id: string,
  slug: string,
  name: string,
  member_count: number,
  instance_count: number,
  my_role?: ProjectRow["my_role"],
): ProjectRow => ({
  id,
  slug,
  name,
  description: "",
  status: "active",
  created_at: NOW,
  member_count,
  instance_count,
  ...(my_role ? { my_role } : {}),
});

const mkAgentVer = (id: string, over: Rec): Rec => ({
  id,
  agent_key: "claude-code",
  ...fill("", "compatible_runtime blocked_reason"),
  status: "testing",
  created_at: NOW,
  ...over,
});

const K8S_CLUSTER_INFO: NonNullable<NodeRow["cluster"]> = {
  version: "v1.36.2+k3s1",
  nodes: table(
    "name ready allocatable",
    [
      ["k3s-a", true, res(8000, 32, 0)],
      ["k3s-b", false, res(4000, 16, 0)],
    ],
    {
      arch: "arm64",
      os_image: "Ubuntu 24.04",
      kernel: "6.8.0",
      container_runtime: "containerd://2.1",
    },
  ),
  storage_classes: [
    {
      name: "local-path",
      provisioner: "rancher.io/local-path",
      is_default: true,
      allow_expansion: false,
    },
  ],
  runtime_classes: [{ name: "gvisor", handler: "runsc" }],
};

const SEED_OPS = table(
  "id instance_id instance_name type actor_type requested_by",
  [
    "op_seed_wake|ins_bob-dev|bob-dev|wake|user|usr_2",
    "op_seed_idle|ins_alice-api|alice-api|hibernate|system",
  ],
  {
    project_id: "prj_web",
    status: "succeeded",
    ...fill("", "error_code error_message"),
    created_at: NOW,
    finished_at: NOW,
  },
);

const AUDIT_BASE = {
  actor_type: "user",
  user_agent: "Mozilla/5.0",
  params: {},
  result: "success",
  created_at: NOW,
};
const SEED_AUDIT = table(
  "id actor_id actor_role ip action resource_type resource_id result user_agent",
  [
    "aud_1|usr_1|tenant_admin|203.0.113.7|createProject|project|prj_web|success|Mozilla/5.0",
    "aud_2|usr_2|member|203.0.113.8|deleteTarget|target|tgt_main|failure|curl/8",
  ],
  AUDIT_BASE,
).map((row, i) => ({ ...row, params: i === 0 ? { name: "Web" } : { reason: "denied" } }));
const SEED_PLATFORM_AUDIT = table(
  "id actor_id actor_role ip action resource_type resource_id result user_agent tenant_id",
  [
    "aud_p1|usr_1|super_admin|203.0.113.9|suspendTenant|tenant|tnt_globex|success|Mozilla/5.0|tnt_globex",
    "aud_p2|usr_x||198.51.100.4|login|user||failure|curl/8",
  ],
  AUDIT_BASE,
);

const SEED_BLOCKS = table<{ host: string }>(
  "id host addr port reason count",
  [
    ["blk_1", "evil.example.net", "198.51.100.7", 443, "domain_not_allowed", 12],
    ["blk_2", "metadata.google.internal", "169.254.169.254", 80, "address_not_allowed", 1],
  ],
  { instance_id: "ins_bob-dev", project_id: "prj_web", first_seen_at: NOW, last_seen_at: NOW },
);

const PLATFORM_PROJECTS = table<{ name: string; tenant_id: string }>(
  "id tenant_id tenant_slug tenant_name slug name status member_count instance_count",
  [
    ["prj_web", "tnt_acme", "acme", "Acme", "web", "Web", "active", 3, 2],
    ["prj_ops", "tnt_globex", "globex", "Globex", "ops", "Ops", "archived", 1, 0],
  ],
  { created_at: NOW },
);

const PLATFORM_USERS = table<{ name: string; email: string }>(
  "id email name is_super_admin tenants last_login_at",
  [
    ["usr_1", "alice@example.com", "Alice Zhang", true, [], NOW],
    [
      "usr_2",
      "bob@example.com",
      "Bob Li",
      false,
      [{ id: "tnt_acme", slug: "acme", role: "tenant_admin" }],
    ],
  ],
  { status: "active", created_at: NOW },
);

const JIRA_MANIFEST = {
  name: "jira",
  version: "1.0.0",
  description: "",
  commands: ["triage"],
  ...emptyArrays("agents apps"),
  skills: ["jira-search"],
  hooks: [{ event: "PostToolUse", matcher: "Bash", command: "./hooks/log.sh" }],
  mcp_servers: [{ name: "jira", type: "http", command: "", url: "https://jira.example.com/mcp" }],
  env: ["JIRA_TOKEN"],
  domains: ["jira.example.com"],
};

const LIFECYCLE_DEFAULTS: Rec = {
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

type QuotaMap = Record<string, Record<string, number>>;
type Invitation = {
  id: string;
  email: string;
  role: string;
  project_ids: string[];
  expires_at: string;
  created_at: string;
};
type DesktopPolicy = {
  channel: "stable" | "beta";
  recommended_version: string;
  minimum_version: string;
  update_url: string;
};

export type MockState = {
  rollouts: S["RuntimeRollout"][];
  domains: S["TenantDomain"][];
  domainVerificationReady: boolean;
  ssoRequiredTenant?: string;
  ssoConfig: Rec | null;
  exportRequests: { params: Record<string, string>; authorization?: string }[];
  usageRequests: {
    path: string;
    params: Record<string, string>;
    tenant?: string;
    authorization?: string;
  }[];
  usageReports: Record<S["UsageReport"]["group_by"], S["UsageReportRow"][]>;
  usagePageSize?: number;
  breakGlassGrants: S["BreakGlassGrant"][];
  securityPolicy: S["TenantSecurityPolicy"];
  personalTokens: S["ApiToken"][];
  serviceAccounts: S["ServiceAccount"][];
  serviceAccountKeys: Record<string, S["ApiToken"][]>;
  skills: Rec[];
  mcps: Rec[];
  mcpProxyRequests: S["McpProxyRequest"][];
  plugins: Rec[];
  pluginVersions: Rec[];
  assignments: Rec[];
  uploads: { path: string; contentType: string; size: number }[];
  classes: Rec[];
  lifecycle: {
    level: string;
    scope_id: string;
    settings: Rec;
    bounded: boolean;
    updated_at: string;
  }[];
  memberDefaults: Record<string, number>;
  projectQuotas: QuotaMap;
  memberQuotas: QuotaMap;
  providers: Rec[];
  secrets: Rec[];
  rules: Rec[];
  presets: { key: string; enabled: boolean; domains: string[] }[];
  requests: Rec[];
  writes: { key: string; body: unknown }[];
  targets: TargetRow[];
  nodes: Record<string, NodeRow[]>;
  instances: InstanceRow[];
  k8sCredentials: Record<string, { check: Rec } & Rec>;
  snapshots: Record<string, Rec[]>;
  registerAfterPolls: number;
  projects: ProjectRow[];
  members: TenantMemberRow[];
  projectMembers: Record<string, ProjectMemberRow[]>;
  invitations: Invitation[];
  loggedIn: boolean;
  mustChangePassword: boolean;
  enterViewCalls: string[];
  passwordChanges: number;
  preferenceUpdates: unknown[];
  userTimezone?: string;
  userName?: string;
  notifications: Notif[];
  sessions: S["Session"][];
  cliOverrides: S["RuntimeCliOverride"][];
  tenants: Rec[];
  plans: Rec[];
  signupMode: "disabled" | "open" | "approval";
  signupError?: string;
  signupRequests: S["SignupRequestRecord"][];
  runtimeGate: boolean;
  runtimeVerificationStatus: "passed" | "failed";
  runtimeVerifications: S["RuntimeVerification"][];
  verificationSettings?: S["RuntimeVerificationSettings"];
  runtimes: Rec[];
  desktopReleases: Rec[];
  desktopPolicies: DesktopPolicy[];
  agentVersions: Rec[];
  relaySettings: S["RelaySettings"];
  modelGatewaySettings: S["ModelGatewaySettings"];
  relayRenewals: S["RelayCertRenewal"][];
  sandboxDriverSettings: S["SandboxDriverSettings"];
  multiCloudRollout: S["MultiCloudRolloutStatus"];
  reclaimablePlacements: Record<string, S["ReclaimablePlacementItem"][]>;
  extensionDrivers?: S["SandboxDriver"][];
  runtimeRegistrationSettings: S["RuntimeRegistrationSettings"];
  platformT3Policy: S["PlatformT3Policy"];
  tenantT3Policy: S["TenantT3Policy"];
  agentPackageSettings: S["AgentPackageSettings"];
  agents: S["AgentDefinition"][];
};

export async function mockApi(page: Page, opts: MockOptions): Promise<MockState> {
  const role = ROLE[opts.persona];
  const securityPolicy: S["TenantSecurityPolicy"] = {
    min_sandbox_level: "standard",
    allow_member_capabilities: true,
    break_glass_approval: "notify",
  };
  const tenantRow = (
    t: { id: string; slug: string; name: string; status: string },
    over?: Rec,
  ) => ({
    ...t,
    plan_id: "pln_default",
    default_locale: "zh-CN",
    default_timezone: "Asia/Shanghai",
    ...emptyObjects("quota_overrides quotas branding"),
    security_policy: state.securityPolicy,
    created_at: NOW,
    ...over,
  });

  const webRole =
    opts.persona === "projectAdmin"
      ? "project_admin"
      : opts.persona === "member"
        ? "project_member"
        : undefined;
  const apiRole = opts.persona === "projectAdmin" ? "project_member" : undefined;
  const members = table<TenantMemberRow>(
    "user_id email name role last_login_at",
    [
      ["usr_1", "alice@example.com", "Alice Zhang", role ?? "tenant_admin", NOW],
      ["usr_2", "bob@example.com", "Bob Li", "member"],
      ["usr_3", "carol@example.com", "Carol", "member"],
    ],
    { status: "active", joined_at: NOW },
  );

  const state: MockState = {
    ...emptyArrays(
      "signupRequests runtimeVerifications rollouts domains exportRequests breakGlassGrants usageRequests personalTokens serviceAccounts skills mcps mcpProxyRequests plugins pluginVersions assignments uploads lifecycle providers secrets rules writes enterViewCalls preferenceUpdates tenants desktopReleases relayRenewals",
    ),
    ...emptyObjects("serviceAccountKeys memberDefaults projectQuotas memberQuotas k8sCredentials"),
    signupMode: opts.signupMode ?? "disabled",
    runtimeGate: opts.runtimeGate ?? false,
    runtimeVerificationStatus: opts.runtimeVerificationStatus ?? "passed",
    domainVerificationReady: true,
    ssoConfig: null,
    securityPolicy,
    usageReports: {
      ...emptyArrays("instance target instance_class target_scope"),
      project: [
        { key: "prj_web", label: "Web", metrics: usageMetrics(5400, 12.5, 2, 3, 1800, 4) },
        { key: "prj_api", label: "API", metrics: usageMetrics(8100, 7.5, 1, 2) },
      ],
      member: [
        { key: "usr_1", label: "Alice Zhang", metrics: usageMetrics(13500, 20, 3, 5, 1800, 4) },
      ],
      custom_image: [
        { key: "cim_web", label: "Web toolchain", metrics: usageMetrics(0, 0, 0, 0, 1800, 4) },
      ],
    },
    classes: [
      {
        id: "icl_std",
        key: "standard-2c4g",
        name: "Standard",
        ...res(2000, 4, 20),
        sandbox_level: "standard",
        allowed_target_types: ["docker"],
        allowed_project_ids: [],
        default: true,
      },
    ],
    presets: [
      { key: "package_managers", enabled: true, domains: ["registry.npmjs.org", "pypi.org"] },
      { key: "git_hosting", enabled: true, domains: ["github.com"] },
    ],
    requests: table(
      "id project_id requested_by domain ports reason",
      [
        ["egr_1", "prj_web", "usr_2", "*.internal.example.com", [443], "需要访问内部制品库"],
        ["egr_2", "prj_api", "usr_3", "api.example.org", [], "调用第三方 API"],
      ],
      EGRESS_REQ_BASE,
    ),
    targets: [
      mkTarget({
        id: "tgt_main",
        name: "main",
        type: "docker",
        labels: { env: "prod" },
        status: "ready",
        nodes_total: 1,
        nodes_ready: 1,
      }),
    ],
    nodes: { tgt_main: [makeNode("nod_1", { hostname: "worker-1" })] },
    instances: [
      mkInstance("ins_bob-dev", {
        session_deadline: "2026-10-25T08:00:00Z",
        planned_restart_at: "2026-10-25T07:35:00Z",
      }),
      mkInstance("ins_bob-old", { state: "stopped", desired_state: "stopped" }),
      mkInstance("ins_carol-api", {
        project_id: "prj_api",
        owner_id: "usr_3",
        state: "hibernated",
      }),
    ],
    snapshots: {
      "ins_bob-old": table(
        "id type status size_bytes error format_version referenced_bytes completed_at",
        [
          ["snp_2", "pre_rebuild", "failed", 0, "pack volumes: disk read error"],
          ["snp_1", "manual", "available", 3 * GiB, undefined, 2, 5 * GiB, NOW],
        ],
        { instance_id: "ins_bob-old", created_at: NOW },
      ),
    },
    registerAfterPolls: 2,
    projects: [
      mkProject("prj_web", "web", "Web", 1, 2, webRole),
      mkProject("prj_api", "api", "API", 0, 1, apiRole),
    ],
    members,
    projectMembers: {
      prj_web: [
        { ...pick(members[1]!, "user_id email name"), role: "project_member", added_at: NOW },
      ],
      prj_api: [],
    },
    invitations: [
      {
        id: "inv_1",
        email: "dave@example.com",
        role: "member",
        project_ids: ["prj_web"],
        expires_at: "2099-01-01T00:00:00Z",
        created_at: NOW,
      },
    ],
    loggedIn: opts.loggedIn ?? true,
    mustChangePassword: opts.mustChangePassword ?? false,
    passwordChanges: 0,
    userTimezone: undefined,
    plans: table("id key name default_quotas is_default", [
      ["pln_default", "default", "标准版", { instances: 20, running_instances: 10 }, true],
      ["pln_pro", "pro", "专业版", {}, false],
    ]),
    runtimes: [
      makeRuntime({
        id: "rtv_1",
        version: "0.3.0",
        image: rtImg("a"),
        status: "published" as const,
        is_default: true,
        controlled_access_v2: true,
        t3_v2_migrations: [1, 2, 3],
        settings_defaults_digest: "sha256:1122334455667788",
        created_at: NOW,
      }),
      makeRuntime({
        id: "rtv_2",
        version: "0.4.0",
        image: rtImg("b"),
        t3_version: "0.0.47",
        runtime_agent_version: "0.4.0",
        controlled_access_v2: true,
        t3_v2_migrations: [1, 2, 3, 4],
        settings_defaults_digest: "sha256:99aabbccddeeff00",
        created_at: NOW,
      }),
    ],
    desktopPolicies: (["stable", "beta"] as const).map((channel) => ({
      channel,
      ...fill("", "recommended_version minimum_version"),
      update_url: `/downloads/desktop/${channel}/`,
    })),
    agentVersions: [
      mkAgentVer("agv_2", {
        version: "2.1.40",
        status: "published" as const,
        channel: "stable",
        compatible_runtime: ">=0.3",
      }),
      mkAgentVer("agv_1", { version: "2.1.10", status: "blocked", blocked_reason: "安全问题" }),
    ],
    modelGatewaySettings: {
      ...fill(
        false,
        "new_tenant_allow_model_virtual_keys personal_tokens_manage_model_keys audit_virtual_key_requests",
      ),
      effort_rounding: "up",
    },
    relaySettings: {
      platform_entry_chooser: "tenant_admin",
      cert_renewal: "auto",
      relay_available: true,
    },
    sandboxDriverSettings: {
      hidden_drivers: [],
      registered_drivers: ["cubesandbox", "daytona", "e2b", "opensandbox", "space", "vercel"],
    },
    runtimeRegistrationSettings: {
      auto_verify_on_register: true,
      auto_promote: "manual",
    },
    platformT3Policy: {
      organization: "OpenGent",
      support_url: "",
      max_runtime_mode_ceiling: "full-access",
      allowed_clients: ["desktop", "local-browser", "remote"],
      allow_webhook_tasks: false,
      allow_preview_tunnel: true,
      allow_worktree_layout_commands: true,
      allow_linked_environments: false,
      managed_settings: {},
      allowed_setting_keys: [
        "defaultRuntimeMode",
        "defaultThreadEnvMode",
        "pullRequestMergeMethod",
      ],
    },
    tenantT3Policy: {
      organization: "",
      support_url: "",
      max_runtime_mode: "inherit",
      allowed_clients: [],
      allow_webhook_tasks: "inherit",
      allow_preview_tunnel: "inherit",
      allow_worktree_layout_commands: "inherit",
      allow_linked_environments: "inherit",
      managed_settings: {},
      allowed_setting_keys: [
        "defaultRuntimeMode",
        "defaultThreadEnvMode",
        "pullRequestMergeMethod",
      ],
      effective_organization: "OpenGent",
      effective_support_url: "",
      effective_max_runtime_mode: "full-access",
      effective_clients: ["desktop", "local-browser", "remote"],
      effective_webhook_tasks: false,
      effective_preview_tunnel: true,
      effective_worktree_layout_commands: true,
      effective_linked_environments: false,
      platform_max_runtime_mode_ceiling: "full-access",
      platform_allowed_clients: ["desktop", "local-browser", "remote"],
      platform_allow_webhook_tasks: false,
      platform_allow_preview_tunnel: true,
      platform_allow_worktree_layout_commands: true,
      platform_allow_linked_environments: false,
    },
    agentPackageSettings: {
      cli_source: "image",
      auto_fetch_on_publish: false,
      start_wait: "bounded",
      start_wait_seconds: 180,
      fail_on_noncompliant_image: false,
    },
    multiCloudRollout: {
      rollout: "disabled",
      quarantined_drivers: [],
      transition_ledger_installed_at: NOW,
      blockers: {
        open_intents: 0,
        open_placements: 0,
        open_orphan_cleanups: 0,
        open_migrations: 0,
        open_node_leases: 0,
        unreconciled_transitions: 0,
        pending_snapshot_cleanups: 0,
        open_unbound_n1_tokens: 0,
        open_bound_or_revoked_n_tokens: 0,
      },
    } as S["MultiCloudRolloutStatus"],
    reclaimablePlacements: {} as Record<string, S["ReclaimablePlacementItem"][]>,
    agents: [
      {
        id: "agt_cc",
        key: "claude-code",
        kind: "builtin",
        display_name: "Claude Code",
        t3_provider: "claudeAgent",
        executable: "claude",
        npm_package: "@anthropic-ai/claude-code",
        upstream_sync_supported: true,
        version_policy: {
          range: "",
          auto_discover: false,
          auto_publish: "off",
          cooldown_hours: 48,
        },
        ...emptyArrays("env_requirements auth_methods"),
        enabled_by_default: true,
      },
      {
        id: "agt_codex",
        key: "codex",
        kind: "builtin",
        display_name: "Codex",
        t3_provider: "codex",
        executable: "codex",
        npm_package: "@openai/codex",
        upstream_sync_supported: true,
        version_policy: {
          range: "",
          auto_discover: false,
          auto_publish: "off",
          cooldown_hours: 48,
        },
        ...emptyArrays("env_requirements auth_methods"),
        enabled_by_default: true,
      },
      {
        id: "agt_antigravity",
        key: "antigravity",
        kind: "builtin",
        display_name: "Antigravity",
        t3_provider: "antigravity",
        executable: "agy",
        upstream_sync_supported: true,
        version_policy: {
          range: "",
          auto_discover: false,
          auto_publish: "off",
          cooldown_hours: 48,
        },
        ...emptyArrays("env_requirements auth_methods"),
        enabled_by_default: false,
      },
    ] as S["AgentDefinition"][],
    notifications: opts.notifications ?? [],
    sessions: [
      {
        id: "ses_cur",
        current: true,
        user_agent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) Chrome/130.0.0.0",
        ip: "198.51.100.10",
        created_at: NOW,
        last_used_at: NOW,
        expires_at: "2026-10-17T08:00:00Z",
      },
      {
        id: "ses_other",
        current: false,
        user_agent: "Mozilla/5.0 (X11; Linux x86_64) Firefox/131.0",
        ip: "203.0.113.42",
        created_at: NOW,
        last_used_at: NOW,
        expires_at: "2026-10-17T08:00:00Z",
      },
    ] as S["Session"][],
    cliOverrides: [] as S["RuntimeCliOverride"][],
  };
  state.tenants = [tenantRow(acme), tenantRow(globex, { status: "suspended" })];

  const usage = { instances: 2, running_instances: 1, ...res(2000, 4, 40) };
  const operations = new Map<
    string,
    { id: string; instance_id: string; type: string; polls: number }
  >();
  const serviceAccountTenants = new Map<string, string>();
  let [credentialSeq, saSeq, nodePolls, tokenIssued] = [0, 0, 0, false];

  const issueToken = (
    list: S["ApiToken"][],
    req: S["CreateApiTokenRequest"],
    prefix: "ogt" | "ogk",
  ): S["CreatedApiToken"] => {
    const seq = ++credentialSeq;
    const l4 = seq.toString().padStart(4, "0");
    const created: S["CreatedApiToken"] = {
      id: `tok_${seq}`,
      ...pick(req, "name scopes"),
      prefix: `${prefix}_test`,
      last4: l4,
      expires_at: inMs(req.expires_in_days * 86_400_000),
      created_at: inMs(0),
      token: `${prefix}_test_only_shown_once_${l4}`,
    };
    const { token: _token, ...meta } = created;
    list.push(meta);
    return created;
  };
  const authToken = (extra?: Rec) => ({
    access_token: "at",
    token_type: "Bearer",
    expires_in: 900,
    must_change_password: state.mustChangePassword,
    ...extra,
  });
  const me = () => ({
    user: {
      id: "usr_1",
      email: "alice@example.com",
      name: state.userName ?? "Alice Zhang",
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
  const isTenantOrSuper = opts.persona === "tenantAdmin" || opts.persona === "superAdmin";
  const findTenant = (idOrSlug: string) =>
    state.tenants.find((t) => t.id === idOrSlug || t.slug === idOrSlug);
  const needsRuntimeVerify = (rt: Rec | undefined, b: Rec) =>
    state.runtimeGate &&
    (!b.force || typeof b.reason !== "string" || !b.reason.trim()) &&
    (rt?.latest_verification as { status?: string } | undefined)?.status !== "passed";
  const settingsView = (extra?: Rec) => ({
    ...extra,
    verification: state.verificationSettings,
    public_url: "https://console.example.com",
    env_domain: "env.console.example.com",
    updated_at: NOW,
  });
  const startOp = (i: InstanceRow, type: string, withErr = true) => {
    const op = { id: `op_${operations.size + 1}`, instance_id: i.id, type, polls: 0 };
    operations.set(op.id, op);
    return {
      instance: i,
      operation: {
        ...op,
        status: "running",
        ...(withErr ? fill("", "error_code error_message") : {}),
        created_at: NOW,
      },
    };
  };
  const onTarget = itemOf(() => state.targets);
  const onInst = itemOf(() => state.instances);
  const onProj = itemOf(() => state.projects);
  const onTenant = itemOf(
    () => state.tenants,
    (t, c) => t.id === c.params[0] || t.slug === c.params[0],
  );
  const onRuntime = itemOf(
    () => state.runtimes,
    (r, c) => r.version === c.params[0],
  );
  const capList = (kind: string) =>
    kind === "skills" ? state.skills : kind === "mcp-servers" ? state.mcps : state.plugins;

  const handleServiceAccounts = (c: ApiCtx) => {
    if (!isTenantOrSuper) return c.err(403, "PERMISSION_DENIED");
    const cur = [acme, globex].find((t) => t.id === c.tenant || t.slug === c.tenant);
    if (!cur || (opts.persona !== "superAdmin" && cur.id !== acme.id)) return c.notFound();
    const owns = (id: string) => (serviceAccountTenants.get(id) ?? acme.id) === cur.id;
    if (c.key === "GET /service-accounts")
      return c.list(state.serviceAccounts.filter((sa) => owns(sa.id)));
    if (c.key === "POST /service-accounts") {
      const req = c.body<S["CreateServiceAccountRequest"]>();
      const account: S["ServiceAccount"] = {
        id: `sa_${++saSeq}`,
        ...pick(req, "name role scopes"),
        description: req.description ?? "",
        project_ids: req.project_ids ?? [],
        status: "active",
        key_count: 0,
        ...META,
      };
      state.serviceAccounts.push(account);
      serviceAccountTenants.set(account.id, cur.id);
      state.serviceAccountKeys[account.id] = [];
      return c.created(account);
    }
    const [, id, kid] = /^\/service-accounts\/([^/]+)(?:\/keys(?:\/([^/]+))?)?$/.exec(c.path) ?? [];
    const account = state.serviceAccounts.find((sa) => sa.id === id);
    if (!account || !owns(account.id)) return c.notFound();
    if (!c.path.includes("/keys")) {
      if (c.method === "GET") return c.ok(account);
      if (c.method === "PATCH")
        return c.ok(Object.assign(account, c.body(), { updated_at: inMs(0) }));
    }
    const keys = (state.serviceAccountKeys[account.id] ??= []);
    if (c.method === "GET") return c.list(keys);
    if (c.method === "POST") {
      const req = c.body<S["CreateServiceAccountKeyRequest"]>();
      if (req.rotate_from) {
        const prev = keys.find((k) => k.id === req.rotate_from);
        if (!prev) return c.notFound();
        prev.expires_at = inMs((req.overlap_hours ?? 24) * 3_600_000);
      }
      const created = issueToken(keys, { ...req, scopes: account.scopes }, "ogk");
      account.key_count = keys.length;
      return c.created(created);
    }
    if (c.method === "DELETE") {
      const idx = keys.findIndex((k) => k.id === kid);
      if (idx === -1) return c.notFound();
      keys.splice(idx, 1);
      account.key_count = keys.length;
      c.record(undefined);
      return c.noContent();
    }
    return c.notFound();
  };

  const handleBreakGlass = (c: ApiCtx) => {
    if (c.tenant !== acme.id && c.tenant !== acme.slug) return c.notFound();
    if (c.path.startsWith("/instances/")) {
      const inst = state.instances.find((i) => i.id === c.params[0]);
      if (!inst) return c.notFound();
      const req = c.body<S["CreateBreakGlassGrantRequest"]>();
      const approvalMode = state.securityPolicy.break_glass_approval ?? "notify";
      const createdAt = inMs(0);
      const duration = req.duration_minutes ?? 60;
      const grant: S["BreakGlassGrant"] = {
        id: `bgg_${state.breakGlassGrants.length + 1}`,
        kind: "break_glass",
        instance_id: inst.id,
        ...pick(inst, "project_id owner_id"),
        requester_id: "usr_1",
        reason: req.reason,
        duration_minutes: duration,
        include_filesystem: req.include_filesystem ?? false,
        approval_mode: approvalMode,
        status: approvalMode === "notify" ? "active" : "pending",
        created_at: createdAt,
        ...(approvalMode === "notify"
          ? { activated_at: createdAt, expires_at: inMs(duration * 60_000) }
          : { approval_deadline: inMs(30 * 60_000) }),
      };
      state.breakGlassGrants.unshift(grant);
      return c.created(grant);
    }
    if (c.key === "GET /break-glass-grants")
      return c.list(filterBy(state.breakGlassGrants, c, "instance_id"));
    const grant = state.breakGlassGrants.find((g) => g.id === c.params[1]);
    if (!grant) return c.notFound();
    if (c.method === "GET") return c.ok(grant);
    const action = c.params[2];
    c.record(undefined);
    if (action === "connect") {
      if (grant.status !== "active") return c.err(409, "INVALID_STATE");
      if (grant.requester_id !== "usr_1") return c.err(403, "PERMISSION_DENIED");
      return c.ok({
        environment_url: `https://${grant.instance_id}.example.com`,
        pairing_url: `https://${grant.instance_id}.example.com/#pairing=test`,
        pairing_credential: "test-only-readonly-pairing",
        expires_at: inMs(60_000),
      } satisfies S["ConnectResponse"]);
    }
    if (action === "approve" || action === "deny") {
      if (grant.status !== "pending") return c.err(409, "INVALID_STATE");
      if (grant.owner_id !== "usr_1") return c.err(403, "PERMISSION_DENIED");
      Object.assign(grant, {
        status: action === "approve" ? "active" : "denied",
        decided_by: "usr_1",
        decided_at: inMs(0),
      });
      delete grant.approval_deadline;
      if (action === "approve")
        Object.assign(grant, {
          activated_at: grant.decided_at,
          expires_at: inMs(grant.duration_minutes * 60_000),
        });
    }
    if (action === "revoke") {
      if (grant.status !== "pending" && grant.status !== "active")
        return c.err(409, "INVALID_STATE");
      Object.assign(grant, { status: "revoked", revoked_by: "usr_1", revoked_at: inMs(0) });
    }
    return c.ok(grant);
  };

  const publicRoutes: RouteTable = {
    "GET /branding": (c) =>
      c.ok({ branding: { display_name: "OpenGent" }, default_locale: "zh-CN" }),
    "GET /auth/signup-options": (c) => c.ok({ mode: state.signupMode }),
    "POST /auth/signup": (c) => {
      c.body();
      if (state.signupMode === "disabled") return c.err(403, "PERMISSION_DENIED");
      if (state.signupError)
        return c.err(state.signupError === "RATE_LIMITED" ? 429 : 409, state.signupError);
      return c.accepted();
    },
    "POST /auth/signup:verify": (c) => {
      if (c.body<{ token: string }>().token !== "ogs_test") return c.err(400, "INVALID_ARGUMENT");
      if (state.signupMode === "disabled") return c.err(403, "PERMISSION_DENIED");
      if (state.signupMode === "approval")
        return c.ok({ status: "pending_approval", tenant_slug: "acme" });
      state.loggedIn = true;
      return c.ok({
        status: "approved",
        tenant_slug: "acme",
        access_token: "signup-at",
        expires_in: 900,
      });
    },
    "POST /auth/login": (c) => {
      if (c.rawBody<{ password: string }>().password !== PASSWORD)
        return c.err(401, "INVALID_CREDENTIALS");
      if (state.ssoRequiredTenant)
        return c.err(403, "SSO_REQUIRED", { tenant_slug: state.ssoRequiredTenant });
      state.loggedIn = true;
      return c.ok(authToken());
    },
    "POST /auth/oidc:verification-info": (c) =>
      c.rawBody<{ token: string }>().token !== "ogv_test"
        ? c.err(401, "UNAUTHENTICATED")
        : c.ok({ tenant_name: acme.name }),
    "POST /auth/oidc:verify": (c) => {
      if (c.body<{ token: string }>().token !== "ogv_test") return c.err(401, "UNAUTHENTICATED");
      state.loggedIn = true;
      return c.ok(authToken({ must_change_password: false, return_to: "/admin/t/acme/projects" }));
    },
    "POST /auth/refresh": (c) =>
      !state.loggedIn ? c.err(401, "UNAUTHENTICATED") : c.ok(authToken()),
    "POST /auth/logout": (c) => {
      state.loggedIn = false;
      return c.noContent();
    },
  };

  const authedRoutes: RouteTable = {
    ...listProps(
      state,
      "/me/api-tokens:personalTokens /skills:skills /mcp-servers:mcps /agent-plugins:plugins /tenant-domains:domains /agents/claude-code/versions:agentVersions /instance-classes:classes /lifecycle-policies:lifecycle /model-providers:providers /egress-rules:rules /egress-presets:presets /tenants/acme/invitations:invitations /runtime-rollouts:rollouts /plans:plans /runtimes:runtimes /desktop-releases/policy:desktopPolicies /platform/relay-cert-renewals:relayRenewals",
    ),
    ...singletons(state, [
      ["/platform/model-gateway-settings", "PATCH", "modelGatewaySettings"],
      ["/platform/relay-settings", "PUT", "relaySettings"],
      ["/platform/runtime-registration-settings", "PUT", "runtimeRegistrationSettings"],
      ["/platform/t3-policy", "PUT", "platformT3Policy"],
    ]),
    "GET /platform/sandbox-driver-settings": (c) => c.ok(state.sandboxDriverSettings),
    "PUT /platform/sandbox-driver-settings": (c) => {
      const body = c.body<S["SandboxDriverSettings"]>();
      const current = state.sandboxDriverSettings;
      if (body.if_revision !== undefined && body.if_revision !== current.revision)
        return c.err(409, "CONFLICT", { revision: current.revision });
      state.sandboxDriverSettings = {
        ...current,
        hidden_drivers: body.hidden_drivers,
        revision: current.revision === undefined ? undefined : current.revision + 1,
        extension_drivers: current.extension_drivers?.map((d) => ({
          ...d,
          hidden: body.extension_changes?.[d.key] ?? d.hidden,
        })),
      };
      return c.ok(state.sandboxDriverSettings);
    },
    "GET /platform/multi-cloud-rollout": (c) => c.ok(state.multiCloudRollout),
    "PUT /platform/multi-cloud-rollout": (c) => {
      const b = c.body<S["UpdateMultiCloudRolloutRequest"]>();
      state.multiCloudRollout = {
        ...state.multiCloudRollout,
        ...(b.rollout ? { rollout: b.rollout } : {}),
        ...(b.quarantined_drivers !== undefined
          ? { quarantined_drivers: [...b.quarantined_drivers].sort() }
          : {}),
      };
      return c.ok(state.multiCloudRollout);
    },
    "POST /platform/multi-cloud-rollout/resolve-transition": (c) => {
      c.body<S["ResolveMultiCloudTransitionRequest"]>();
      if (state.multiCloudRollout.blockers.unreconciled_transitions > 0) {
        state.multiCloudRollout.blockers.unreconciled_transitions -= 1;
      }
      return c.noContent();
    },
    "POST /platform/multi-cloud-rollout/clear-fresh-create-grant": (c) => {
      c.body<S["ClearMultiCloudFreshCreateGrantRequest"]>();
      return c.noContent();
    },
    "GET /t3-policy": (c) => c.ok(state.tenantT3Policy),
    "PATCH /t3-policy": (c) => {
      const b = c.body<S["UpdateTenantT3PolicyRequest"]>();
      state.tenantT3Policy = {
        ...state.tenantT3Policy,
        ...b,
        conflicts: [],
        runnable: true,
        effective_organization:
          b.organization !== undefined
            ? b.organization || state.platformT3Policy.organization
            : state.tenantT3Policy.effective_organization,
        effective_max_runtime_mode:
          b.max_runtime_mode && b.max_runtime_mode !== "inherit"
            ? b.max_runtime_mode
            : state.tenantT3Policy.effective_max_runtime_mode,
      };
      return c.ok(state.tenantT3Policy);
    },
    "POST /t3-policy:preview": (c) => {
      const b = c.body<S["PreviewTenantT3PolicyRequest"]>();
      const effectiveOrg =
        (b.draft_policy?.organization ?? state.tenantT3Policy.organization) ||
        state.platformT3Policy.organization;
      const effectiveMode =
        b.draft_policy?.max_runtime_mode && b.draft_policy.max_runtime_mode !== "inherit"
          ? b.draft_policy.max_runtime_mode
          : state.tenantT3Policy.effective_max_runtime_mode;
      return c.ok({
        scope: b.instance_id ? "instance" : "template",
        instance_id: b.instance_id,
        policy_json: {
          schemaVersion: 1,
          organization: effectiveOrg,
          settings: b.draft_policy?.managed_settings ?? state.tenantT3Policy.managed_settings,
          limits: {
            maxRuntimeMode: effectiveMode,
            linkedEnvironments: state.tenantT3Policy.effective_linked_environments,
          },
        },
        effective_digest: "sha256:abcdef0123456789",
        locked_settings: Object.keys(state.tenantT3Policy.platform_managed_settings ?? {}).filter(
          (key) => state.tenantT3Policy.platform_managed_settings?.[key]?.locked,
        ),
        policy_application: b.instance_id
          ? state.instances.find((inst) => inst.id === b.instance_id)?.policy_application
          : undefined,
        desired_digest: b.instance_id ? "sha256:abcdef0123456789" : undefined,
        applied_digest: b.instance_id ? "sha256:abcdef0123456789" : undefined,
        restart_required: false,
      });
    },

    "GET /me": (c) => c.ok(me()),
    "POST /auth/native/authorizations": (c) => {
      const b = c.body<{ redirect_uri: string; state?: string }>();
      return c.created({
        redirect_url: `${b.redirect_uri}?code=ogn_test&state=${b.state ?? ""}`,
        expires_at: inMs(120_000),
      });
    },
    "PATCH /me": (c) => {
      const u = c.rawBody<{ name?: string; timezone?: string }>();
      state.preferenceUpdates.push(u);
      if (Object.hasOwn(u, "timezone")) state.userTimezone = u.timezone || undefined;
      if (typeof u.name === "string" && u.name.trim()) state.userName = u.name.trim();
      return c.ok(me());
    },
    "PUT /me/password": (c) => {
      if (c.rawBody<{ current_password: string }>().current_password !== PASSWORD)
        return c.err(400, "INVALID_CURRENT_PASSWORD");
      state.passwordChanges++;
      state.mustChangePassword = false;
      return c.noContent();
    },
    "GET /me/notifications": (c) =>
      c.list(
        state.notifications.map((n) => ({
          ...pick(n, "id title body"),
          type: "member.joined",
          data: {},
          created_at: inMs(-5 * 60_000),
          ...(n.read ? { read_at: inMs(0) } : {}),
        })),
        { unread_count: state.notifications.filter((n) => !n.read).length },
      ),
    "POST /me/notifications:read-all": (c) => {
      for (const n of state.notifications) n.read = true;
      return c.noContent();
    },
    "POST /me/notifications/{id}:read": (c) => {
      const n = state.notifications.find((x) => x.id === c.params[0]);
      if (n) n.read = true;
      return c.noContent();
    },
    "GET /me/sessions": (c) => c.list(state.sessions),
    "DELETE /me/sessions/{id}": removeById(state, "sessions", true, true),

    "GET /tenants": (c) => {
      if (opts.persona !== "superAdmin") return c.err(403, "PERMISSION_DENIED");
      const tids = c.qAll("id");
      const items = filterBy(state.tenants, c, "status").filter(
        (x) =>
          (tids.length === 0 || tids.includes(String(x.id))) &&
          matchesQuery(c.q("q"), String(x.name), String(x.slug)),
      );
      return c.ok(paginate(items, c.url, { includeTotal: true }));
    },
    "GET /tenants/{id}": (c) => {
      const t = [acme, globex].find((x) => x.slug === c.params[0] || x.id === c.params[0]);
      if (!t || (opts.persona !== "superAdmin" && t !== acme)) return c.notFound();
      return c.ok(state.tenants.find((row) => row.id === t.id));
    },
    "POST /tenants/{id}:enter-view": (c) => {
      state.enterViewCalls.push(c.params[0]!);
      return c.noContent();
    },
    "POST /me/api-tokens": (c) =>
      c.created(issueToken(state.personalTokens, c.body<S["CreateApiTokenRequest"]>(), "ogt")),
    "DELETE /me/api-tokens/{id}": removeById(state, "personalTokens", true, true),
    "(GET|POST|PATCH|DELETE) /service-accounts(?:/[^?]*)?": handleServiceAccounts,

    "GET /tenant-providers": (c) =>
      c.ok({
        items: [
          {
            driver: "claudeAgent",
            agent_key: "claude-code",
            display_name: "Claude Code",
            category: "gateway",
            preinstalled_by_default: true,
            default_enabled: true,
            enabled: true,
            configured: true,
            supported_protocols: ["anthropic"],
            default_protocol: "anthropic",
            effective_protocol: "anthropic",
            available_protocols: ["anthropic"],
            provider_available: true,
            supports_personal_login: true,
            personal_login_allowed: false,
            lock_fields: [],
          },
          {
            driver: "codex",
            agent_key: "codex",
            display_name: "Codex",
            category: "gateway",
            preinstalled_by_default: true,
            default_enabled: true,
            enabled: true,
            configured: true,
            supported_protocols: ["responses"],
            default_protocol: "responses",
            effective_protocol: "responses",
            available_protocols: ["responses"],
            provider_available: true,
            supports_personal_login: true,
            personal_login_allowed: false,
            lock_fields: [],
          },
          {
            driver: "opencode",
            agent_key: "opencode",
            display_name: "OpenCode",
            category: "gateway",
            preinstalled_by_default: true,
            default_enabled: false,
            enabled: false,
            configured: false,
            supported_protocols: ["anthropic", "chat"],
            default_protocol: "anthropic",
            effective_protocol: "anthropic",
            available_protocols: ["anthropic"],
            provider_available: true,
            supports_personal_login: true,
            personal_login_allowed: false,
            lock_fields: [],
          },
          {
            driver: "pi",
            agent_key: "pi",
            display_name: "Pi",
            category: "gateway",
            preinstalled_by_default: true,
            default_enabled: false,
            enabled: false,
            configured: false,
            supported_protocols: ["anthropic", "chat"],
            default_protocol: "anthropic",
            effective_protocol: "anthropic",
            available_protocols: ["anthropic"],
            provider_available: true,
            supports_personal_login: true,
            personal_login_allowed: false,
            lock_fields: [],
          },
          {
            driver: "acpRegistry",
            acp_key: "qwen-code",
            agent_key: "qwen-code",
            display_name: "Qwen Code",
            category: "acp",
            preinstalled_by_default: false,
            default_enabled: false,
            enabled: false,
            configured: false,
            supported_protocols: ["chat"],
            default_protocol: "chat",
            effective_protocol: "chat",
            available_protocols: [],
            provider_available: false,
            supports_personal_login: false,
            personal_login_allowed: false,
            lock_fields: [],
          },
          {
            driver: "antigravity",
            agent_key: "antigravity",
            display_name: "Antigravity",
            category: "hybrid",
            preinstalled_by_default: true,
            default_enabled: false,
            enabled: false,
            configured: false,
            supported_protocols: [],
            available_protocols: [],
            provider_available: false,
            supports_personal_login: true,
            personal_login_allowed: false,
            lock_fields: [],
          },
          {
            driver: "cursor",
            display_name: "Cursor",
            category: "account_only",
            preinstalled_by_default: false,
            default_enabled: false,
            enabled: false,
            configured: false,
            supported_protocols: [],
            available_protocols: [],
            provider_available: false,
            supports_personal_login: true,
            personal_login_allowed: false,
            lock_fields: [],
          },
        ],
        platform_personal_login_enabled: false,
        platform_allowed_personal_login_drivers: [],
      }),
    "POST /skills": createIn(state.skills, (b) => ({
      id: `skl_${b.name}`,
      ...b,
      applicable_agents: b.applicable_agents ?? [],
      status: "active",
      mode: b.mode ?? "default",
      current_version: b.content !== undefined ? 1 : 0,
      description: b.description ?? "",
      ...META,
    })),
    "POST /skills:probe": (c) => {
      const ct = c.header("content-type") ?? "";
      if (ct.includes("zip")) {
        return c.ok({
          source: { type: "zip", sha256: "ab".repeat(32) },
          candidates: [
            {
              path: ".",
              name: "code-review",
              suggested_name: "code-review",
              description: "Code review skill",
            },
          ],
          truncated: false,
        });
      }
      const b = c.body();
      return c.ok({
        source: {
          type: "git",
          url: String(b.input ?? "https://github.com/acme/skills.git"),
          ref: "main",
          commit: "a".repeat(40),
        },
        candidates: [
          {
            path: "skills/code-review",
            name: "code-review",
            suggested_name: "code-review",
            description: "Code review skill",
          },
        ],
        truncated: false,
      });
    },
    "POST /skills:import": (c) => {
      const ct = c.header("content-type") ?? "";
      const isMultipart = ct.includes("multipart/form-data");
      let items: { path: string; name: string; description?: string }[] = [];
      let mode = "default";
      let agents: unknown[] = [];
      if (isMultipart) {
        items = [{ path: ".", name: "code-review", description: "Code review skill" }];
      } else {
        const b = c.body();
        items = (b.items as typeof items) ?? [];
        mode = String(b.mode ?? "default");
        agents = (b.applicable_agents as unknown[]) ?? [];
      }
      const results = items.map((it) => {
        const sk = {
          id: `skl_${it.name}`,
          scope: "tenant",
          name: it.name,
          description: it.description ?? "",
          applicable_agents: agents,
          status: "active",
          mode,
          current_version: 1,
          ...META,
        };
        state.skills.push(sk);
        return {
          path: it.path,
          name: it.name,
          status: "created",
          skill_id: sk.id,
          version_id: `skv_${it.name}_1`,
        };
      });
      return c.ok({ items: results });
    },
    "GET /capabilities/marketplace": (c) =>
      c.ok({
        items: [],
        categories: [],
        total: 0,
        counts: { mcp: 0, skill: 0, plugin: 0 },
        source: "offline",
        degraded: false,
      }),
    "POST /capabilities/marketplace:install": (c) => {
      const b = c.body();
      return c.created({
        kind: "skill",
        resource_id: `skl_${b.name}`,
        name: String(b.name ?? "demo"),
        status: "active",
      });
    },
    "POST /(skills|agent-plugins)/{id}/versions": (c) => {
      const ct = c.header("content-type") ?? "";
      const size = c.req.postDataBuffer()?.length ?? 0;
      state.uploads.push({ path: c.path, contentType: ct, size });
      const base = { size_bytes: size, git_commit: "", created_by: "usr_1", created_at: NOW };
      if (c.params[0] === "skills") {
        const sk = state.skills.find((x) => x.id === c.params[1])!;
        sk.current_version = Number(sk.current_version) + 1;
        return c.created({
          id: `skv_${sk.current_version}`,
          version: sk.current_version,
          sha256: "ab".repeat(32),
          source: { type: "upload" },
          ...base,
        });
      }
      const v = {
        id: `plv_${state.pluginVersions.length + 1}`,
        plugin_id: c.params[1],
        version: state.pluginVersions.length + 1,
        sha256: "cd".repeat(32),
        source: ct.includes("json") ? { type: "git", ...c.rawBody() } : { type: "upload" },
        manifest: JIRA_MANIFEST,
        approved: false,
        uncovered_domains: ["jira.example.com"],
        ...base,
      };
      state.pluginVersions.push(v);
      return c.created(v);
    },
    "GET /(skills|agent-plugins)/{id}/versions": (c) =>
      c.list(
        c.params[0] === "agent-plugins"
          ? state.pluginVersions.filter((v) => v.plugin_id === c.params[1])
          : [],
      ),
    "POST /(mcp-servers|mcp-proxy/servers)": createIn(state.mcps, (b, c) => {
      const remote = b.remote as { url: string } | undefined;
      const isGw = c.key === "POST /mcp-proxy/servers";
      return {
        id: `mcp_${b.name}`,
        ...b,
        kind: isGw ? "remote" : b.kind,
        remote,
        delivery_mode: remote ? (isGw ? "gateway" : "direct") : undefined,
        applicable_agents: b.applicable_agents ?? [],
        status: "active",
        mode: b.mode ?? "default",
        config_version: 1,
        description: b.description ?? "",
        uncovered_domains: remote && !isGw ? [new URL(remote.url).hostname] : [],
        ...META,
      };
    }),
    "PATCH /mcp-proxy/servers/{id}": itemOf(() => state.mcps)((m, c) => {
      const b = c.body();
      const remote = b.remote as Rec | undefined;
      return c.ok(
        Object.assign(m, b, {
          ...(remote ? { remote, delivery_mode: "gateway" } : {}),
          uncovered_domains: [],
          updated_at: NOW,
        }),
      );
    }),
    "POST /mcp-servers/{id}:test": itemOf(() => state.mcps)((m, c) =>
      c.ok({
        ok: true,
        transport:
          (m.remote as { transport?: "streamable_http" | "sse" } | undefined)?.transport ??
          "streamable_http",
        status_code: 200,
        latency_ms: 42,
        checked_at: NOW,
      }),
    ),
    "GET /mcp-servers/{id}/requests": (c) =>
      c.list(
        filterBy(
          state.mcpProxyRequests.filter((r) => r.mcp_server_id === c.params[0]),
          c,
          "status",
        ),
      ),
    "GET /mcp-proxy/requests": (c) =>
      c.list(filterBy(state.mcpProxyRequests, c, "status mcp_server_id")),
    "(GET|POST) /(mcp-servers|agent-plugins)/{id}/egress(:allow)?": (c) => {
      const m = capList(c.params[1]!).find((x) => x.id === c.params[2])!;
      if (c.params[0] === "POST") {
        const allowed = (c.body().domains as string[]) ?? [];
        m.uncovered_domains = ((m.uncovered_domains as string[]) ?? []).filter(
          (d) => !allowed.includes(d),
        );
      }
      const all =
        c.params[1] === "mcp-servers" ? [new URL((m.remote as { url: string }).url).hostname] : [];
      return c.list(
        all.map((domain) => ({
          domain,
          port: 443,
          status: (m.uncovered_domains as string[]).includes(domain) ? "missing" : "allowed",
          request_id: "",
        })),
      );
    },
    "POST /agent-plugins": createIn(state.plugins, (b) => ({
      id: `plg_${b.name}`,
      ...b,
      description: b.description ?? "",
      status: "active",
      mode: b.mode ?? "optional",
      current_version: 0,
      secret_refs: [],
      ...META,
    })),
    "PATCH /(skills|mcp-servers|agent-plugins)/{id}": (c) =>
      patchItem(
        capList(c.params[0]!).find((y) => y.id === c.params[1])!,
        c,
      ),
    "POST /agent-plugins/{id}/versions/{vid}:approve": (c) => {
      const pl = state.plugins.find((x) => x.id === c.params[0])!;
      const v = state.pluginVersions.find((x) => x.id === c.params[1])!;
      c.body();
      v.approved = true;
      pl.current_version = v.version;
      return c.ok(pl);
    },
    "GET /capability-assignments": (c) => {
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
      return c.list(items);
    },
    "PUT /capability-assignments": (c) => {
      const b = c.body();
      state.assignments.push(b);
      if (!b.project_id) {
        const x = [...state.skills, ...state.mcps, ...state.plugins].find(
          (y) => y.id === b.capability_id,
        );
        if (x) x.mode = b.mode;
      }
      return c.ok(b);
    },

    "GET /usage/report(/export)?": (c) => {
      state.usageRequests.push({
        path: c.path,
        params: Object.fromEntries(c.url.searchParams),
        tenant: c.tenant,
        authorization: c.header("authorization"),
      });
      if (!["tenantAdmin", "superAdmin", "projectAdmin"].includes(opts.persona))
        return c.err(403, "PERMISSION_DENIED");
      const group = c.q("group_by") ?? "project";
      if (!(group in state.usageReports)) return c.err(400, "INVALID_ARGUMENT");
      const project = c.q("project_id");
      if (opts.persona === "projectAdmin" && project && project !== "prj_web")
        return c.err(403, "PERMISSION_DENIED");
      const rows = state.usageReports[group as keyof typeof state.usageReports];
      const items =
        group === "project"
          ? rows.filter(
              (r) =>
                (!project || r.key === project) &&
                (opts.persona !== "projectAdmin" || r.key === "prj_web"),
            )
          : rows;
      const totals = Object.fromEntries(
        USAGE_KEYS.map((k) => [k, items.reduce((acc, r) => acc + r.metrics[k], 0)]),
      );
      if (c.path.endsWith("/export")) {
        return c.route.fulfill({
          status: 200,
          contentType: "text/csv; charset=utf-8",
          headers: { "Content-Disposition": "attachment; filename=usage-report.csv" },
          body: [
            ["key", "label", ...USAGE_KEYS].join(","),
            ...items.map((r) => [r.key, r.label, ...USAGE_KEYS.map((k) => r.metrics[k])].join(",")),
          ].join("\r\n"),
        });
      }
      return c.ok({
        group_by: group,
        from: c.q("from"),
        to: c.q("to"),
        tz: c.q("tz"),
        totals,
        ...paginate(items, c.url, { size: state.usagePageSize, fallbackSize: 50 }),
      });
    },
    "GET /usage/daily": (c) => {
      const days = Number(c.q("days") ?? 7);
      return c.list(
        pastDays(days).map((d, i) => dailyPoint(d, 3600 * (i + 1), i === days - 1 ? 4 : 1)),
      );
    },
    "GET /system-status": (c) => {
      if (!isTenantOrSuper) return c.err(403, "PERMISSION_DENIED");
      const ready = state.targets.filter((t) => t.status === "ready").length;
      const status = ready === state.targets.length ? "ok" : "degraded";
      return c.ok({
        status,
        checked_at: NOW,
        items: [
          { key: "platform", status: "ok" },
          { key: "targets", status, ready_count: ready, total_count: state.targets.length },
          ...okStatuses("model_gateway egress"),
        ],
      });
    },
    "GET /operations": (c) =>
      !isTenantOrSuper && opts.persona !== "projectAdmin"
        ? c.err(403, "PERMISSION_DENIED")
        : c.list(filterBy(SEED_OPS, c, "actor_type status")),
    "GET /audit-logs": (c) => c.list(filterBy(SEED_AUDIT, c, "result")),

    "PATCH /tenants/acme": (c) => c.ok(Object.assign(findTenant("acme")!, c.body())),
    "GET /tenants/acme/export": (c) => {
      state.exportRequests.push({
        params: Object.fromEntries(c.url.searchParams),
        authorization: c.header("authorization"),
      });
      return c.route.fulfill({
        status: 200,
        contentType: "application/zip",
        headers: { "Content-Disposition": 'attachment; filename="opengent-acme.zip"' },
        body: Buffer.from("504b0506000000000000000000000000000000000000", "hex"),
      });
    },
    "POST /tenant-domains": createIn(state.domains, (b, c) => ({
      id: `tdm_${state.domains.length + 1}`,
      tenant_id: c.tenant ?? acme.id,
      domain: String(b.domain),
      verification_token: "proof",
      status: "pending" as const,
      ...fill(false, "auto_join require_sso"),
      txt_record_name: `_opengent-verification.${b.domain}`,
      txt_record_value: "opengent-verification=proof",
      ...META,
    })),
    "(PATCH|POST|DELETE) /tenant-domains/{id}(:verify)?": (c) => {
      const domain = state.domains.find((d) => d.id === c.params[1]);
      if (!domain) return c.notFound();
      if (c.params[2]) {
        c.record({});
        if (!state.domainVerificationReady)
          return c.err(
            409,
            "INVALID_STATE",
            { txt_record_name: domain.txt_record_name, txt_record_value: domain.txt_record_value },
            "DNS pending",
          );
        Object.assign(domain, { status: "verified", verified_at: NOW });
      } else if (c.params[0] === "DELETE") {
        c.record({});
        state.domains = state.domains.filter((d) => d !== domain);
        return c.noContent();
      } else {
        const b = c.body();
        if (domain.status !== "verified" || (b.require_sso && !state.ssoConfig?.enabled))
          return c.err(409, "INVALID_STATE");
        Object.assign(domain, b);
      }
      return c.ok(domain);
    },
    "PUT /tenants/acme/branding": (c) => {
      const row = findTenant("acme")!;
      row.branding = c.body();
      return c.ok(row);
    },
    "PUT /tenants/acme/security-policy": (c) => {
      const b = c.body();
      const direct = state.providers.filter((x) => x.credential_mode === "direct");
      if (b.allow_direct_model_keys === false && direct.length > 0)
        return c.err(409, "INVALID_STATE", { model_provider_ids: direct.map((x) => x.id) }, "x");
      if (b.min_sandbox_level === "gvisor")
        return c.err(409, "INVALID_STATE", { instance_classes: ["standard-2c4g"] }, "x");
      state.securityPolicy = { ...state.securityPolicy, ...b };
      findTenant("acme")!.security_policy = state.securityPolicy;
      return c.ok(tenantRow(acme));
    },
    "GET /tenants/acme/sso": (c) => (state.ssoConfig ? c.ok(state.ssoConfig) : c.notFound()),
    "PUT /tenants/acme/sso": (c) => {
      const b = c.body();
      state.ssoConfig = { ...b, client_secret_last4: "abcd" };
      return c.ok({
        ...state.ssoConfig,
        callback_url: "https://opengent.example.com/api/v1/auth/oidc/acme/callback",
        login_url: "https://opengent.example.com/api/v1/auth/oidc/acme/authorize",
        default_role: b.default_role ?? "",
      });
    },
    "GET /agents": (c) => c.list(state.agents),
    "GET /agents/{key}/versions": (c) =>
      c.list(c.params[0] === "claude-code" ? state.agentVersions : []),
    "GET /agents/{key}/resolution-preview": (c) => {
      const key = c.params[0]!;
      const agent = state.agents.find((a) => a.key === key);
      const platformRange = c.q("range") ?? agent?.version_policy?.range ?? "";
      const stable =
        key === "claude-code"
          ? (state.agentVersions.find((v) => v.status === "published" && v.channel === "stable")
              ?.version as string | undefined)
          : undefined;
      return c.ok({
        agent_key: key,
        runtime_version: "0.4.0",
        image_version: key === "claude-code" ? "2.1.40" : "0.162.1",
        platform_range: platformRange,
        default_stable: {
          version: stable ?? (key === "claude-code" ? "2.1.40" : "0.162.1"),
          source: stable ? "version" : "image",
        },
        default_beta: {
          version: stable ?? (key === "claude-code" ? "2.1.40" : "0.162.1"),
          source: stable ? "version" : "image",
        },
        tenants: [],
      });
    },
    "POST /agents/{key}:sync-upstream": (c) => {
      const key = c.params[0]!;
      const agent = state.agents.find((a) => a.key === key);
      c.record(undefined);
      return c.ok({
        agent_key: key,
        npm_package: agent?.npm_package ?? "",
        discovered: [],
        published: [],
        skipped_count: 0,
        checked_at: NOW,
      });
    },
    "POST /tenant-agents/{key}:upgrade-instances": (c) => {
      c.record(undefined);
      return c.ok({ agent_key: c.params[0]!, affected_instances: 0 });
    },

    "GET /lifecycle-policies/project/{id}": (c) =>
      c.ok(
        state.lifecycle.find((x) => x.level === "project" && x.scope_id === c.params[0]) ?? {
          level: "project",
          scope_id: c.params[0],
          settings: {},
          bounded: false,
        },
      ),
    "POST /egress-rule-requests": createIn(state.requests, (b) => ({
      id: `egr_${state.requests.length + 1}`,
      ...EGRESS_REQ_BASE,
      ...b,
    })),
    "POST /instance-classes": (c) => {
      const b = c.body();
      if (
        b.sandbox_level !== "standard" &&
        (b.allowed_target_types as string[]).some((t) => t === "docker" || t === "ssh")
      )
        return c.err(400, "INVALID_ARGUMENT");
      const cls = { id: `icl_${b.key}`, ...b };
      if (b.default) for (const x of state.classes) x.default = false;
      state.classes.push(cls);
      return c.created(cls);
    },
    "(PUT|DELETE) /instance-classes/{id}": itemOf(
      () => state.classes,
      (x, c) => x.id === c.params[1],
    )((cls, c) => {
      if (c.method === "DELETE") {
        state.classes = state.classes.filter((x) => x !== cls);
        return c.noContent();
      }
      const b = c.body();
      if (b.default) for (const x of state.classes) x.default = false;
      return c.ok(Object.assign(cls, b, { key: cls.key }));
    }),
    "(PUT|DELETE) /lifecycle-policies/{level}/{scope}": (c) => {
      const [, level, scope_id] = c.params;
      state.lifecycle = state.lifecycle.filter(
        (x) => !(x.level === level && x.scope_id === scope_id),
      );
      if (c.method === "DELETE") return c.noContent();
      const p = {
        level: level!,
        scope_id: scope_id!,
        settings: c.body(),
        bounded: false,
        updated_at: inMs(0),
      };
      state.lifecycle.push(p);
      return c.ok(p);
    },
    "GET /lifecycle-policies:effective": (c) => {
      const values: Rec = { ...LIFECYCLE_DEFAULTS };
      const sources = Object.fromEntries(Object.keys(values).map((k) => [k, "platform"]));
      const project = c.q("project_id");
      for (const layer of ["tenant", "project"]) {
        const p = state.lifecycle.find(
          (x) => x.level === layer && (layer === "tenant" || x.scope_id === project),
        );
        for (const [k, v] of Object.entries(p?.settings ?? {})) {
          values[k] = v;
          sources[k] = layer;
        }
      }
      return c.ok({
        values,
        sources,
        member_idle_timeout: { adjustable: true, min_minutes: 10, max_minutes: 0 },
      });
    },
    "GET /quotas": (c) =>
      c.ok({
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
      }),
    "PUT /quotas/member-defaults": (c) => {
      state.memberDefaults = c.body<Record<string, number>>();
      return c.ok({});
    },
    "(GET|PUT) /projects/{id}/quota": (c) => {
      if (c.method === "PUT") state.projectQuotas[c.params[1]!] = c.body<Record<string, number>>();
      return c.ok({
        limits: state.projectQuotas[c.params[1]!] ?? {},
        usage: { ...usage, custom_images: 1 },
      });
    },
    "(GET|PUT) /tenants/acme/members/{id}/quota": (c) => {
      if (c.method === "PUT") state.memberQuotas[c.params[1]!] = c.body<Record<string, number>>();
      const override = state.memberQuotas[c.params[1]!] ?? {};
      return c.ok({
        override,
        effective: { instances: 3, running_instances: 2, ...override },
        usage,
      });
    },
    "POST /model-providers": createIn(state.providers, ({ api_key, ...rest }) => ({
      id: `mpr_${rest.type}`,
      ...rest,
      base_url: rest.base_url ?? "",
      secret_id: "sec_key",
      api_key_last4: String(api_key).slice(-4),
      allowed_project_ids: rest.allowed_project_ids ?? [],
      credential_mode: rest.credential_mode ?? "substitute",
      ...STAMPS,
    })),
    "GET /secrets": (c) => c.list(filterBy(state.secrets, c, "scope")),
    "POST /secrets": (c) => {
      const { value, ...rest } = c.body();
      if (rest.type === "env" && !/^[A-Z_][A-Z0-9_]*$/.test(String(rest.env_name)))
        return c.err(400, "INVALID_ARGUMENT");
      const sec = {
        id: `sec_${rest.name}`,
        ...rest,
        ...strFields(rest, "env_name file_name description"),
        allowed_project_ids: rest.allowed_project_ids ?? [],
        last4: last4(String(value)),
        ...META,
      };
      state.secrets.push(sec);
      return c.created(sec);
    },
    "POST /egress-rules": createIn(state.rules, (b) => ({
      id: `egr_rule_${state.rules.length + 1}`,
      ...pick(b, "action project_id expires_at"),
      ...strFields(b, "domain cidr description"),
      ports: (b.ports as number[] | undefined) ?? [80, 443],
      source: "manual",
      private: String(b.cidr ?? "").startsWith("10."),
      created_by: "usr_1",
      created_at: NOW,
    })),
    "DELETE /egress-rules/{id}": removeById(state, "rules"),
    "PUT /egress-presets/{key}": (c) => {
      state.presets.find((x) => x.key === c.params[0])!.enabled = Boolean(c.body().enabled);
      return c.list(state.presets);
    },
    "GET /egress-rule-requests": (c) =>
      c.ok(paginate(filterBy(state.requests, c, "status"), c.url, { includeTotal: true })),
    "POST /egress-rule-requests/{id}:(approve|reject)": (c) => {
      const r = state.requests.find((x) => x.id === c.params[0])!;
      return c.ok(
        Object.assign(r, {
          status: c.params[1] === "approve" ? "approved" : "rejected",
          decision_reason: (c.body().reason as string) ?? "",
        }),
      );
    },
    "GET /egress-blocks": (c) =>
      c.list(SEED_BLOCKS.filter((b) => !c.q("host") || b.host.includes(c.q("host")!))),
    "GET /provider-requests": (c) => c.ok({ items: [], total: 0 }),
    "GET /custom-images": (c) => c.list([]),

    "GET /targets": (c) => {
      const project = c.q("project_id");
      return c.list(
        project
          ? state.targets.filter(
              (x) => x.visibility === "tenant" || x.project_ids.includes(project),
            )
          : state.targets,
      );
    },
    "GET /sandbox-drivers": (c) =>
      c.ok({
        extension_items: state.extensionDrivers,
        items: table(
          "driver capabilities egress_modes",
          [
            ["cubesandbox", sandboxCaps("pause"), ["tunnel"]],
            ["e2b", sandboxCaps("pause"), ["tunnel", "platform"]],
            ["opensandbox", sandboxCaps("disk"), ["tunnel"]],
            ["space", sandboxCaps("pause", false), ["tunnel"]],
          ],
          { hosting: ["self-hosted"], limits: noLimits },
        ),
        relay_available: true,
        relay_selectable: true,
      }),
    "POST /sandbox-drivers:check": (c) => {
      const b = c.rawBody<{ credential?: { api_key?: string } }>();
      const apiKey = b.credential?.api_key ?? "";
      const ok = apiKey === "good-key";
      return c.ok({
        ok,
        reachable: true,
        authorized: ok,
        checked_at: NOW,
        ...(ok ? {} : { error: "401 unauthorized" }),
      });
    },
    "GET /k8s-rbac": (c) =>
      c.ok({ manifest: "apiVersion: v1\nkind: Namespace\n# opengent-platform" }),
    "POST /k8s-credential:check": (c) => {
      const b = c.rawBody<{ token?: string }>();
      const ok = !String(b.token ?? "").startsWith("missing-");
      return c.ok(k8sCheck(ok));
    },
    "(GET|PUT|POST) /targets/{id}/sandbox-credential(:verify)?": (c) => {
      const [, id, verify] = c.params;
      const x = state.targets.find((t) => t.id === id);
      if (!x?.sandbox) return c.notFound();
      const sb = x.sandbox;
      const view = () => ({ key_last4: sb.key_last4, check: sb.check, updated_at: NOW });
      if (c.method === "GET" && !verify) return sb.key_last4 ? c.ok(view()) : c.notFound();
      if (c.method === "POST" && verify) return c.ok(view());
      const { api_key } = c.rawBody<{ api_key: string }>();
      c.record({ api_key_last4: last4(api_key) });
      const ok = api_key === "good-key";
      const check = {
        ok,
        reachable: true,
        authorized: ok,
        checked_at: NOW,
        ...(ok ? {} : { error: "401 unauthorized" }),
      };
      if (sb.check?.ok === true && !ok)
        return c.err(400, "INVALID_ARGUMENT", { field: "api_key", check }, "rejected");
      Object.assign(sb, { key_last4: last4(api_key), check });
      x.status = ok ? "ready" : "not_ready";
      const templates = ok ? sandboxTemplatesFor(sb.driver) : undefined;
      if (templates) sb.templates = templates;
      return c.ok(view());
    },
    "(GET|PUT|POST) /targets/{id}/k8s-(credential|rbac)(:verify)?": (c) => {
      const [, id, what, verify] = c.params;
      if (what === "rbac")
        return c.ok({ manifest: "apiVersion: v1\nkind: Namespace\n# opengent-platform" });
      const stored = state.k8sCredentials[id!];
      if (c.method === "GET" && !verify) return stored ? c.ok(stored) : c.notFound();
      if (c.method === "POST" && verify) {
        if (!stored) return c.notFound();
        stored.check = {
          ...stored.check,
          ok: true,
          missing: [],
          warnings: [{ ...K8S_PULL_SECRET_WARNING }],
        };
        return c.ok(stored);
      }
      const b = c.body();
      const cred = {
        kind: b.kind,
        api_server: b.api_server ?? "https://kubeconfig.example:6443",
        token_last4: String(b.token ?? "abcd").slice(-4),
        insecure_skip_tls_verify: false,
        check: k8sCheck(false),
        updated_at: NOW,
      };
      if (stored?.check.ok === true)
        return c.err(
          400,
          "INVALID_ARGUMENT",
          { field: "credential", check: cred.check },
          "rejected",
        );
      state.k8sCredentials[id!] = cred;
      return c.ok(cred);
    },
    "POST /targets": (c) => {
      const b = c.rawBody();
      const sb = b.sandbox as Rec | undefined;
      const sbCred = b.sandbox_credential as { api_key?: string } | undefined;
      const k8sCred = b.k8s_credential as Rec | undefined;
      const vis = b.visibility as
        | { mode?: "tenant" | "projects"; project_ids?: string[] }
        | undefined;
      if (sbCred) {
        const apiKey = sbCred.api_key ?? "";
        if (apiKey !== "good-key") {
          return c.err(
            400,
            "INVALID_ARGUMENT",
            {
              field: "sandbox_credential",
              check: {
                ok: false,
                reachable: true,
                authorized: false,
                error: "401 unauthorized",
                checked_at: NOW,
              },
            },
            "sandbox connection check failed",
          );
        }
      }
      if (k8sCred) {
        const tok = String(k8sCred.token ?? "");
        if (tok.startsWith("missing-") || tok.startsWith("wrong-")) {
          return c.err(
            400,
            "INVALID_ARGUMENT",
            {
              field: "k8s_credential",
              check: k8sCheck(false),
            },
            "kubernetes credential check failed",
          );
        }
      }
      if (sb || k8sCred || vis) {
        const recorded = { ...b };
        if (sbCred) {
          delete recorded.sandbox_credential;
          recorded.sandbox_credential_last4 = last4(sbCred.api_key ?? "");
        }
        if (k8sCred) {
          delete recorded.k8s_credential;
          recorded.k8s_credential_meta = {
            kind: k8sCred.kind,
            api_server: k8sCred.api_server ?? "https://kubeconfig.example:6443",
          };
        }
        c.record(recorded);
      }
      const id = `tgt_${b.name}`;
      const sbTemplates = sbCred ? sandboxTemplatesFor(sb?.driver) : undefined;
      const x = mkTarget({
        id,
        name: String(b.name),
        type: b.type as TargetRow["type"],
        access_mode: (b.access_mode as TargetRow["access_mode"]) ?? "agent",
        visibility: vis?.mode ?? "tenant",
        project_ids: vis?.mode === "projects" ? (vis.project_ids ?? []) : [],
        labels: (b.labels as Record<string, string>) ?? {},
        status: sbCred || k8sCred ? "ready" : "pending",
        ...(sb
          ? {
              sandbox: {
                ...fill("", "region data_processor key_last4"),
                platform_entry: "direct",
                options: {},
                capabilities:
                  sb.driver === "space"
                    ? sandboxCaps("pause", false)
                    : sandboxCaps(sb.driver === "opensandbox" ? "disk" : "pause"),
                limits: noLimits,
                egress_mode: "tunnel",
                egress_modes: sb.driver === "e2b" ? ["tunnel", "platform"] : ["tunnel"],
                ...fill(0, "egress_pending running_instances instances_on_other_entry"),
                ...sb,
                ...(sbCred
                  ? {
                      key_last4: last4(sbCred.api_key ?? ""),
                      check: { ok: true, reachable: true, authorized: true, checked_at: NOW },
                    }
                  : {}),
                ...(sbTemplates ? { templates: sbTemplates } : {}),
                platform_entry_migration: "keep_until_rebuild",
                settings: { strict_account_checks: false, custom_images: true },
                ...fill(
                  true,
                  "relay_available driver_offered platform_entry_editable relay_selectable",
                ),
              },
            }
          : {}),
      });
      if (k8sCred) {
        state.k8sCredentials[id] = {
          kind: k8sCred.kind,
          api_server: k8sCred.api_server ?? "https://kubeconfig.example:6443",
          token_last4: String(k8sCred.token ?? "abcd").slice(-4),
          insecure_skip_tls_verify: false,
          check: k8sCheck(true),
          updated_at: NOW,
        };
      }
      const extension = state.extensionDrivers?.find((d) => d.driver === sb?.driver);
      if (extension && x.sandbox) {
        x.extension_sandbox = {
          ...x.sandbox,
          configuration_schema: extension.configuration_schema,
          configuration_revision: 1,
        } as S["SandboxTargetConfig"];
        delete x.sandbox;
      }
      state.targets.push(x);
      state.nodes[x.id] = [];
      return c.created(x);
    },
    "GET /targets/{id}/egress-translation": onTarget((x, c) => {
      if (!x.sandbox) return c.notFound();
      const sup = x.sandbox.driver === "e2b";
      return c.ok({
        egress_mode: x.sandbox.egress_mode ?? "tunnel",
        supported: sup,
        platform_addresses: sup ? ["gw.opengent.test:8443", "gw.opengent.test:8444"] : [],
        allow_domains: sup ? ["*.github.com", "github.com", "registry.npmjs.org"] : [],
        ...emptyArrays("deny_cidrs deny_domains"),
        losses: sup
          ? [
              { code: "dns_resolver_open", dropped: false, rules: [] },
              { code: "port_unreachable", dropped: true, rules: ["git.example.com:22"] },
            ]
          : [],
        max_rules: 0,
      });
    }),
    "GET /targets/{id}": onTarget(okItem),
    "PATCH /targets/{id}": onTarget((x, c) => {
      if (x.extension_sandbox && c.rawBody().sandbox) {
        const body = c.body<S["UpdateTargetRequest"]>();
        const sb = x.extension_sandbox;
        if (
          body.expected_driver !== sb.driver ||
          body.if_configuration_revision !== sb.configuration_revision
        )
          return c.err(409, "CONFLICT", {
            reason: "configuration_revision_mismatch",
            configuration_revision: sb.configuration_revision,
          });
        const updated = { ...sb.extra_options };
        for (const [key, value] of Object.entries(body.sandbox?.extra_options ?? {})) {
          if (value) updated[key] = value;
          else delete updated[key];
        }
        x.extension_sandbox = {
          ...sb,
          ...body.sandbox,
          extra_options: updated,
          configuration_revision: (sb.configuration_revision ?? 0) + 1,
        };
        return c.ok(x);
      }
      const {
        platform_entry,
        platform_entry_migration,
        egress_mode,
        acknowledge_egress_losses,
        sandbox_settings,
        ...rest
      } = c.rawBody();
      if (sandbox_settings !== undefined) {
        c.record({ sandbox_settings });
        if (x.sandbox)
          x.sandbox.settings = { ...(x.sandbox.settings as Rec), ...(sandbox_settings as Rec) };
      }
      if (platform_entry_migration !== undefined) {
        c.record({ platform_entry_migration });
        if (x.sandbox) x.sandbox.platform_entry_migration = platform_entry_migration;
      }
      if (egress_mode !== undefined) {
        c.record({ egress_mode, acknowledge_egress_losses });
        if (egress_mode === "platform" && acknowledge_egress_losses !== true)
          return c.err(400, "INVALID_ARGUMENT");
        if (x.sandbox)
          Object.assign(x.sandbox, {
            egress_mode,
            capabilities: { ...(x.sandbox.capabilities as Rec), egress: egress_mode },
          });
      }
      Object.assign(x, rest);
      if (platform_entry && x.sandbox) x.sandbox.platform_entry = platform_entry;
      return c.ok(x);
    }),
    "DELETE /targets/{id}": onTarget((x, c) => {
      if ((state.nodes[x.id] ?? []).length > 0) return c.err(409, "INVALID_STATE");
      state.targets = state.targets.filter((t) => t !== x);
      return c.noContent();
    }),
    "PUT /targets/{id}/visibility": onTarget((x, c) => {
      const b = c.rawBody<{ mode: TargetRow["visibility"]; project_ids?: string[] }>();
      return c.ok(
        Object.assign(x, {
          visibility: b.mode,
          project_ids: b.mode === "projects" ? (b.project_ids ?? []) : [],
        }),
      );
    }),
    "POST /targets/{id}/registration-tokens": (c) => {
      [tokenIssued, nodePolls] = [true, 0];
      const targetType = state.targets.find((t) => t.id === c.params[0])?.type;
      const install_command =
        targetType === "kubernetes"
          ? `(set +x; set -euo pipefail; umask 077; og_tmp=$(mktemp -d); trap 'rm -rf "$og_tmp"' EXIT; printf '%s' 'ogn_test' > "$og_tmp/token"; curl -fsSL --proto '=https' --proto-redir '=https' 'https://opengent.example.com/install/opengent-operator.tgz' -o "$og_tmp/opengent-operator.tgz"; helm upgrade --install opengent-operator "$og_tmp/opengent-operator.tgz" --namespace opengent-system --create-namespace --set-string platform.enrollAddr='opengent.example.com:8443' --set-string platform.hubAddr='opengent.example.com:8444' --set-string platform.serverName='opengent.example.com' --set-string platform.caFingerprint='abc123' --set-file registration.token="$og_tmp/token")`
          : `(set +x; set -euo pipefail; umask 077; og_token_file=$(mktemp); trap 'rm -f "$og_token_file"' EXIT; printf '%s' 'ogn_test' > "$og_token_file"; curl -fsSL --proto '=https' --proto-redir '=https' https://opengent.example.com/install/node.sh | sudo bash -s -- --url https://opengent.example.com --mode '${targetType === "ssh" ? "ssh" : "docker"}' --enroll opengent.example.com:8443 --hub opengent.example.com:8444 --server-name opengent.example.com --ca-fingerprint abc123 --token-file "$og_token_file")`;
      return c.created({ token: "ogn_test", expires_at: "2099-01-01T00:00:00Z", install_command });
    },
    "GET /targets/{id}/reclaimable-placements": (c) =>
      c.list(state.reclaimablePlacements[c.params[0]!] ?? []),
    "DELETE /targets/{id}/reclaimable-placements/{rid}": (c) => {
      c.body<S["DestroyTargetReclaimablePlacementRequest"]>();
      const [tid, rid] = c.params;
      state.reclaimablePlacements[tid!] = (state.reclaimablePlacements[tid!] ?? []).filter(
        (item) => item.resource_id !== rid,
      );
      return c.noContent();
    },
    "GET /targets/{id}/nodes": (c) => {
      const tid = c.params[0]!;
      const list = (state.nodes[tid] ??= []);
      if (tokenIssued && list.length === 0 && ++nodePolls >= state.registerAfterPolls) {
        const k8s = state.targets.find((t) => t.id === tid)?.type === "kubernetes";
        list.push(
          makeNode("nod_new", {
            hostname: k8s ? "prod-cluster" : "fresh-host",
            status: "pending",
            ...(k8s ? { form_factor: "kubernetes", cluster: K8S_CLUSTER_INFO } : {}),
          }),
        );
      } else if (tokenIssued && list.length > 0 && list[0]!.status === "pending") {
        list[0]!.status = "ready";
        const x = state.targets.find((t) => t.id === tid);
        if (x) Object.assign(x, { status: "ready", nodes_total: 1, nodes_ready: 1 });
      }
      return c.list(list);
    },
    "(POST|DELETE) /targets/{tid}/nodes/{nid}(?::(cordon|uncordon|drain))?": (c) => {
      const [, tid, nid, op] = c.params;
      const list = state.nodes[tid!] ?? [];
      const n = list.find((x) => x.id === nid);
      if (!n) return c.notFound();
      if (c.method === "DELETE") {
        state.nodes[tid!] = list.filter((x) => x !== n);
        return c.noContent();
      }
      if (op === "cordon") n.cordoned = true;
      if (op === "uncordon") n.cordoned = false;
      if (op === "drain") Object.assign(n, { cordoned: true, draining: true });
      return c.ok(n);
    },

    "POST /instances/{id}/break-glass-grants": handleBreakGlass,
    "(GET|POST) /break-glass-grants(?:/{id}(?::(approve|deny|revoke|connect))?)?": handleBreakGlass,
    "GET /instance-stats": (c) => {
      const byState: Record<string, number> = {};
      for (const i of state.instances) byState[i.state] = (byState[i.state] ?? 0) + 1;
      return c.ok({ total: state.instances.length, by_state: byState });
    },
    "GET /instances": (c) => {
      const states = c.qAll("state");
      const cid = c.q("custom_image_id");
      const items = filterBy(state.instances, c, "project_id owner_id target_id").filter(
        (i) =>
          (states.length === 0 || states.includes(i.state)) &&
          (!cid || i.custom_image_id === cid || i.pending_image?.custom_image_id === cid) &&
          matchesQuery(c.q("q"), i.name),
      );
      return c.ok(paginate(items, c.url, { fallbackSize: items.length }));
    },
    "POST /instances": (c) => {
      const b = c.body<S["CreateInstanceRequest"]>();
      const created = mkInstance(`ins_${b.name}`, {
        name: b.name,
        project_id: b.project_id,
        owner_id: "usr_1",
        state: "pending",
        desired_state: "running",
        target_id: b.target_id ?? state.targets[0]?.id,
        instance_class: b.instance_class ?? "standard-2c4g",
      });
      state.instances.push(created);
      return c.accepted({ instance: created, operation: startOp(created, "create").operation });
    },
    "(GET|DELETE) /instances/{id}/snapshots(?:/{sid})?": (c) => {
      const list = state.snapshots[c.params[1]!] ?? [];
      if (c.method === "GET") return c.list(list);
      state.snapshots[c.params[1]!] = list.filter((x) => x.id !== c.params[2]);
      return c.noContent();
    },
    "GET /instances/{id}": onInst(okItem),
    "(POST|DELETE) /instances/{id}(?::([a-z-]+))?": itemOf(
      () => state.instances,
      (i, c) => i.id === c.params[1],
    )((i, c) => {
      if (c.method === "POST" && c.req.postData()) c.record(c.req.postDataJSON());
      const action =
        c.method === "DELETE" ? (c.q("force") === "true" ? "purge" : "delete") : c.params[2]!;
      if (action === "upgrade") {
        const b = c.rawBody<{ runtime_version_id?: string }>();
        i.pending_runtime_version_id =
          b.runtime_version_id ?? String(state.runtimes.find((rt) => rt.is_default)?.id);
        if (i.state !== "running") return c.ok({ instance: i });
        i.state = "restarting";
        return c.accepted(startOp(i, "restart", false));
      }
      if (action === "migrate-target") {
        const b = c.rawBody<S["MigrateInstanceTargetRequest"]>();
        const sourceTargetId = i.target_id ?? "tgt_main";
        i.state = "rebuilding";
        const op = startOp(i, "rebuild", false).operation;
        return c.accepted({
          migration_id: `mig_${i.id}`,
          operation_id: op.id,
          instance_id: i.id,
          source_target_id: sourceTargetId,
          destination_target_id: b.destination_target_id,
          activation_mode: b.activation_mode ?? "online",
          rpo_mode: b.source_snapshot_id ? "explicit_snapshot" : "fresh_capture",
          phase: "freeze_and_capture",
        } satisfies S["MigrateInstanceTargetResponse"]);
      }
      if (action === "pin" || action === "unpin")
        return c.ok(Object.assign(i, { pinned: action === "pin" }));
      if (action === "purge") {
        state.instances = state.instances.filter((x) => x !== i);
        return c.accepted({});
      }
      if (action === "delete")
        Object.assign(i, { state: "delete_pending", delete_after: inMs(24 * 3600_000) });
      else if (ACTION_RESULT[action]) i.state = ACTION_RESULT[action];
      return c.accepted(startOp(i, action));
    }),
    "GET /operations/{id}": (c) => {
      const op = operations.get(c.params[0]!);
      if (!op) return c.notFound();
      op.polls++;
      const inst = state.instances.find((i) => i.id === op.instance_id);
      if (inst?.pending_runtime_version_id && op.type === "restart") {
        Object.assign(inst, {
          runtime_version_id: inst.pending_runtime_version_id,
          pending_runtime_version_id: undefined,
          state: "running",
        });
      }
      return c.ok({
        ...pick(op, "id instance_id type"),
        status: op.polls >= 1 ? "succeeded" : "running",
        ...fill("", "error_code error_message"),
        created_at: NOW,
      });
    },

    "GET /projects": (c) =>
      c.list(
        c.tenant === "globex"
          ? []
          : isTenantOrSuper
            ? state.projects
            : state.projects.filter((p) => p.my_role),
      ),
    "POST /projects": (c) => {
      const b = c.rawBody<{ name: string; slug: string; description: string }>();
      if (state.projects.some((p) => p.slug === b.slug)) return c.err(409, "CONFLICT");
      const p = Object.assign(mkProject(`prj_${b.slug}`, b.slug, b.name, 0, 0), {
        description: b.description,
      });
      state.projects.push(p);
      state.projectMembers[p.id] = [];
      return c.created(p);
    },
    "GET /projects/{id}": onProj(okItem),
    "PATCH /projects/{id}": onProj((p, c) => c.ok(Object.assign(p, c.rawBody()))),
    "DELETE /projects/{id}": removeById(state, "projects", true),
    "POST /projects/{id}:(archive|unarchive)": onProj((p, c) =>
      c.ok(Object.assign(p, { status: c.params[1] === "archive" ? "archived" : "active" })),
    ),
    "GET /projects/{id}/members": (c) => {
      const ids = c.qAll("user_id");
      return c.list(
        (state.projectMembers[c.params[0]!] ?? []).filter(
          (m) =>
            (ids.length === 0 || ids.includes(m.user_id)) &&
            matchesQuery(c.q("q"), m.email, m.name),
        ),
      );
    },
    "POST /projects/{id}/members": (c) => {
      const b = c.rawBody<{ user_id: string; role: ProjectMemberRow["role"] }>();
      const m = state.members.find((x) => x.user_id === b.user_id)!;
      const row: ProjectMemberRow = {
        ...pick(m, "user_id email name"),
        role: b.role,
        added_at: NOW,
      };
      (state.projectMembers[c.params[0]!] ??= []).push(row);
      return c.created(row);
    },
    "(PATCH|DELETE) /projects/{id}/members/{uid}": (c) => {
      const [, pid, uid] = c.params;
      const list = state.projectMembers[pid!] ?? [];
      if (c.method === "DELETE") state.projectMembers[pid!] = list.filter((x) => x.user_id !== uid);
      else
        Object.assign(
          list.find((x) => x.user_id === uid)!,
          c.rawBody(),
        );
      return c.noContent();
    },
    "GET /tenants/(acme|tnt_acme)/members": (c) => {
      const ids = c.qAll("user_id");
      return c.list(
        state.members.filter(
          (m) =>
            (ids.length === 0 || ids.includes(m.user_id)) &&
            matchesQuery(c.q("q"), m.email, m.name),
        ),
      );
    },
    "POST /tenants/acme/members": (c) => {
      const inv = {
        id: `inv_${state.invitations.length + 2}`,
        ...c.rawBody<{ email: string; role: string; project_ids: string[] }>(),
        expires_at: "2099-01-01T00:00:00Z",
        created_at: NOW,
      };
      state.invitations.push(inv);
      return c.created({ status: "invited", invitation: inv, email_sent: false });
    },
    "PATCH /tenants/acme/members/{uid}": (c) =>
      c.ok(
        Object.assign(
          state.members.find((x) => x.user_id === c.params[0])!,
          c.rawBody(),
        ),
      ),
    "DELETE /tenants/acme/invitations/{id}": removeById(state, "invitations"),

    "GET /signup-requests": (c) => c.list(filterBy(state.signupRequests, c, "status")),
    "POST /signup-requests/{id}:(approve|reject)": (c) => {
      const b = c.body();
      const req = state.signupRequests.find((r) => r.id === c.params[0])!;
      return c.ok(
        Object.assign(req, {
          status: c.params[1] === "approve" ? "approved" : "rejected",
          reject_reason: typeof b?.reason === "string" ? b.reason : undefined,
          decided_at: NOW,
        }),
      );
    },
    "GET /tenants/{id}/available-plans": (c) => c.list(state.plans.filter((p) => p.self_service)),
    "POST /tenants/{id}:change-plan": onTenant((t, c) =>
      c.ok(Object.assign(t, { plan_id: c.body().plan_id })),
    ),
    "GET /runtimes/{v}/verifications": onRuntime((rt, c) =>
      c.list(state.runtimeVerifications.filter((r) => r.runtime_version_id === rt.id)),
    ),
    "POST /runtimes/{v}:verify": onRuntime((rt, c) => {
      c.body();
      const report: S["RuntimeVerification"] = {
        id: `rvf_${state.runtimeVerifications.length + 1}`,
        runtime_version_id: String(rt.id),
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
        ...META,
        finished_at: NOW,
      };
      state.runtimeVerifications.unshift(report);
      rt.latest_verification = { id: report.id, status: report.status };
      return c.accepted(report);
    }),
    "POST /tenants": (c) => {
      const b = c.body();
      const t = tenantRow(
        { id: `tnt_${b.slug}`, slug: String(b.slug), name: String(b.name), status: "active" },
        {
          plan_id: b.plan_id ?? "pln_default",
          default_locale: b.default_locale,
          default_timezone: b.default_timezone,
          security_policy: { min_sandbox_level: "standard", allow_member_capabilities: true },
        },
      );
      state.tenants.push(t);
      return c.created({
        tenant: t,
        admin: {
          user_id: "usr_new",
          email: (b.admin as { email: string }).email,
          created: true,
          initial_password: "Init-Pass-123",
        },
        default_project_id: "prj_default",
      });
    },
    "POST /tenants/{id}:(delete|restore)": onTenant((row, c) => {
      const b = c.body();
      if (c.params[1] === "delete") {
        if (b.confirm_slug !== row.slug) return c.err(400, "VALIDATION_FAILED");
        Object.assign(row, {
          previous_status: row.status,
          status: "deleting",
          delete_after: "2026-11-18T08:00:00Z",
        });
      } else {
        row.status = row.previous_status ?? "active";
        delete row.delete_after;
      }
      return c.ok(row);
    }),
    "POST /tenants/{id}:(suspend|resume)": onTenant((t, c) => {
      c.body();
      return c.ok(Object.assign(t, { status: c.params[1] === "suspend" ? "suspended" : "active" }));
    }),
    "PUT /tenants/{id}/plan": onTenant(patchItem),
    "POST /runtime-rollouts": (c) => {
      const b = c.body<S["CreateRuntimeRolloutRequest"]>();
      if (
        needsRuntimeVerify(
          state.runtimes.find((r) => r.id === b.runtime_version_id),
          b,
        )
      )
        return c.err(409, "INVALID_STATE", undefined, "verification required");
      const rollout: S["RuntimeRollout"] = {
        ...b,
        canary_percent: b.strategy === "canary" ? (b.canary_percent ?? 100) : 100,
        failure_threshold_percent: b.failure_threshold_percent ?? 20,
        id: `rrl_${state.rollouts.length + 1}`,
        status: "active",
        pause_reason: "",
        ...META,
        progress: { pending: 2, upgrading: 0, applied: 0, failed: 0, remaining_eligible: 3 },
      };
      state.rollouts.unshift(rollout);
      for (const r of state.runtimes) r.is_default = r.id === b.runtime_version_id;
      return c.created(rollout);
    },
    "POST /runtime-rollouts/{id}:(pause|resume|cancel|promote)": (c) => {
      const rollout = state.rollouts.find((r) => r.id === c.params[0])!;
      const b = c.body();
      if (c.params[1] === "promote") rollout.canary_percent = Number(b.canary_percent);
      else {
        rollout.status =
          c.params[1] === "pause" ? "paused" : c.params[1] === "resume" ? "active" : "cancelled";
        rollout.pause_reason = rollout.status === "paused" ? "manual" : "";
      }
      return c.ok(rollout);
    },
    "POST /runtime-rollouts/{id}:rollback": (c) => {
      const rollout = state.rollouts.find((r) => r.id === c.params[0])!;
      const b = c.body<S["RollbackRuntimeRolloutRequest"]>();
      rollout.status = "paused";
      rollout.pause_reason = b.reason ? `rollback: ${b.reason}` : "rollback";
      rollout.rollback_status = "rolling_back";
      rollout.rolled_back_at = NOW;
      rollout.rolled_back_by = "usr_super";
      rollout.rollback_summary = {
        pending: 2,
        rolling_back: 1,
        rolled_back: 0,
        failed: 0,
        skipped_incompatible: 1,
        skipped_overridden: 0,
        skipped_not_applied: 2,
        waiting_active_op: 1,
      };
      return c.ok(rollout);
    },
    "PATCH /plans/{id}": itemOf(() => state.plans)(patchItem),
    "POST /runtimes": createIn(state.runtimes, (b) =>
      makeRuntime({
        id: `rtv_${state.runtimes.length + 1}`,
        ...b,
        status: "testing",
        is_default: false,
        blocked_reason: "",
        created_at: NOW,
      }),
    ),
    "POST /runtimes:register-from-image": (c) => {
      const b = c.body<S["RegisterRuntimeFromImageRequest"]>();
      const existing = state.runtimes.find((r) => r.image === b.image);
      if (existing) {
        return c.ok({ runtime: existing, created: false });
      }
      const rt = makeRuntime({
        id: `rtv_${state.runtimes.length + 1}`,
        version: b.version ?? b.manifest?.version ?? `0.${state.runtimes.length + 3}.0`,
        image: b.image,
        t3_version: b.manifest?.t3_version ?? "0.1.15",
        min_client_version: b.manifest?.min_client_version ?? "",
        features: b.manifest?.features ?? ["trusted_issuer", "mcp_assertion"],
        installed_clis: b.manifest?.clis ?? { "claude-code": "2.1.300", codex: "0.162.1" },
        manifest_source: b.manifest ? "manifest" : "image_labels",
        status: "testing",
        is_default: false,
        blocked_reason: "",
        created_at: NOW,
      });
      state.runtimes.push(rt);
      return c.ok({ runtime: rt, created: true });
    },
    "POST /runtimes/{v}:(publish|set-default|deprecate|block)": onRuntime((r, c) => {
      const b = c.body();
      const act = c.params[1]!;
      if (act === "set-default") {
        if (needsRuntimeVerify(r, b))
          return c.err(409, "INVALID_STATE", undefined, "verification required");
        for (const x of state.runtimes) x.is_default = x === r;
      } else {
        r.status = STATUS_MAP[act];
        if (act === "block") r.blocked_reason = b?.reason ?? "";
      }
      return c.ok(r);
    }),
    "PATCH /agents/{key}": (c) => {
      const b = c.body<Partial<S["AgentDefinition"]>>();
      const found = state.agents.find((a) => a.key === c.params[0]);
      if (found) {
        const policy = { ...found.version_policy, ...b.version_policy };
        Object.assign(found, b, { version_policy: policy });
      }
      c.record(b);
      return c.ok(found ?? { key: c.params[0], ...b });
    },
    "POST /agents/claude-code/versions": createIn(
      state.agentVersions,
      (b) =>
        mkAgentVer(`agv_${state.agentVersions.length + 1}`, {
          ...b,
          status: "testing",
          blocked_reason: "",
        }),
      true,
    ),
    "POST /agents/claude-code/versions/{v}:(verify|publish|deprecate|block)": (c) => {
      const b = c.body();
      const act = c.params[1]!;
      const v = state.agentVersions.find((x) => x.version === c.params[0] || x.id === c.params[0])!;
      v.status = STATUS_MAP[act];
      if (act === "publish") v.channel = b?.channel;
      if (act === "block") v.blocked_reason = b?.reason ?? "";
      return c.ok(v);
    },
    "GET /platform/overview": (c) => {
      const days = Number(c.q("days") ?? "7");
      const byState: Record<string, number> = {};
      let [runningCpu, runningMem] = [0, 0];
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
      const cnt = <T extends { status?: unknown }>(arr: T[], st: string) =>
        arr.filter((x) => x.status === st).length;
      return c.ok({
        counts: {
          tenants_total: state.tenants.length,
          tenants_active: cnt(state.tenants, "active"),
          tenants_suspended: cnt(state.tenants, "suspended"),
          tenants_deleting: cnt(state.tenants, "deleting"),
          signup_requests_pending: cnt(state.signupRequests, "pending_approval"),
          projects_total: state.projects.length + 1,
          projects_active: cnt(state.projects, "active"),
          users_total: state.members.length + 1,
          users_active: cnt(state.members, "active") + 1,
        },
        instances: {
          total: instTotal,
          by_state: byState,
          running_cpu_millis: runningCpu,
          running_memory_bytes: runningMem,
        },
        targets: {
          tenant_targets_total: state.targets.length,
          tenant_targets_ready: cnt(state.targets, "ready"),
          tenant_nodes_total: allNodes.length,
          tenant_nodes_ready: cnt(allNodes, "ready"),
          ...fill(1, "pool_targets_total pool_targets_ready pool_nodes_total pool_nodes_ready"),
        },
        image_builds: { active: 0, failed_24h: 0 },
        daily: pastDays(days).map((date, idx) => {
          const last = idx === days - 1;
          return dailyPoint(date, (idx + 2) * 3600, last ? 6 : 2, {
            memory_gib_seconds: (idx + 2) * 14_400,
            storage_gib_hours: 48,
            wake_duration_ms: last ? 9000 : 3000,
            wake_duration_count: last ? 5 : 2,
            wake_failed_count: last ? 1 : 0,
          });
        }),
        top_tenants: state.tenants.map((t, idx) => ({
          ...strFields(t, "id slug name status"),
          projects_count: idx === 0 ? state.projects.length : 1,
          instances_total: idx === 0 ? instTotal : 0,
          running_instances: idx === 0 ? (byState.running ?? 0) : 0,
          running_cpu_millis: idx === 0 ? runningCpu : 0,
          running_memory_bytes: idx === 0 ? runningMem : 0,
          created_at: String(t.created_at ?? NOW),
        })),
        system_status: {
          status: "ok",
          checked_at: NOW,
          items: [
            ...okStatuses("database queue tunnel model_gateway object_store registry image_build"),
            { key: "pool_targets", status: "ok", ready_count: 1, total_count: 1 },
          ],
        },
      });
    },
    "GET /platform/projects": (c) =>
      c.list(
        filterBy(PLATFORM_PROJECTS, c, "tenant_id").filter((x) => matchesQuery(c.q("q"), x.name)),
      ),
    "GET /platform/users": (c) =>
      c.list(PLATFORM_USERS.filter((x) => matchesQuery(c.q("q"), `${x.name} ${x.email}`))),
    "GET /platform/audit-logs": (c) => c.list(filterBy(SEED_PLATFORM_AUDIT, c, "tenant_id")),
    "GET /desktop-releases": (c) => c.list(filterBy(state.desktopReleases, c, "channel")),
    "POST /desktop-releases": createIn(state.desktopReleases, (b) => ({
      ...b,
      id: `drel_${state.desktopReleases.length + 1}`,
      created_at: NOW,
    })),
    "GET /platform/agent-package-settings": (c) => c.ok(state.agentPackageSettings),
    "PUT /platform/agent-package-settings": (c) => {
      const b = c.body<Partial<S["AgentPackageSettings"]>>();
      Object.assign(state.agentPackageSettings, b);
      c.record(b);
      return c.ok(state.agentPackageSettings);
    },
    "GET /platform/cli-overrides": (c) => c.list(state.cliOverrides),
    "POST /platform/cli-overrides": createIn(state.cliOverrides, (b) => ({
      ...(b as unknown as S["RuntimeCliOverride"]),
      id: `clo_${state.cliOverrides.length + 1}`,
      key: String(b.driver ?? "opencode"),
      bin: String(b.driver ?? "opencode"),
      status: "published" as const,
      ...STAMPS,
    })),
    "POST /platform/cli-overrides/{id}:block": itemOf(() => state.cliOverrides)((r, c) =>
      c.ok(
        Object.assign(r, {
          status: "blocked",
          blocked_reason: String(c.body<{ reason?: string }>().reason ?? ""),
          updated_at: NOW,
        }),
      ),
    ),
    "DELETE /platform/cli-overrides/{id}": removeById(state, "cliOverrides", true, true),
    "PATCH /instances/{id}": onInst((i, c) => {
      const b = c.body<{ name: string }>();
      return c.ok(Object.assign(i, { name: b.name }));
    }),
    "GET /instances/{id}/agent-versions": onInst((_i, c) =>
      c.ok({
        member_choice_enabled: false,
        applies: false,
        not_applied_reason: "cli_source_image",
        runtime_version: "0.4.0",
        agents: [],
      }),
    ),
    "POST /instances/{id}/agent-versions:upgrade": onInst((i, c) => {
      c.record(c.body());
      return c.ok(Object.assign(i, { resolved_agent_versions: {} }));
    }),
    "POST /instances/{id}/sessions:revoke": onInst((i, c) => {
      c.record(undefined);
      return c.ok(
        i.state === "running" ? { status: "revoked", revoked_count: 1 } : { status: "pending" },
      );
    }),
    "PUT /desktop-releases/policy/(stable|beta)": (c) =>
      patchItem(
        state.desktopPolicies.find((p) => p.channel === c.params[0])!,
        c,
      ),
    "POST /platform/relay-cert-renewals/{id}:(approve|reject)": itemOf(() => state.relayRenewals)(
      (r, c) =>
        c.ok(
          Object.assign(r, {
            status: c.params[1] === "approve" ? "approved" : "rejected",
            decided_at: NOW,
          }),
        ),
    ),
    "GET /settings": (c) =>
      c.ok(
        settingsView({
          branding: { display_name: "OpenGent" },
          default_locale: "zh-CN",
          default_timezone: "Asia/Shanghai",
        }),
      ),
    "PUT /settings": (c) => {
      const b = c.body();
      if (b.verification)
        state.verificationSettings = b.verification as S["RuntimeVerificationSettings"];
      return c.ok(settingsView(b));
    },
    "PUT /platform/runtime-verification-settings": (c) => {
      const b = c.body<{ verification?: S["RuntimeVerificationSettings"] | null }>();
      state.verificationSettings = b.verification ?? undefined;
      return c.ok(
        settingsView({
          branding: { display_name: "OpenGent" },
          default_locale: "zh-CN",
          default_timezone: "Asia/Shanghai",
        }),
      );
    },
  };

  await mountRoutes(
    page,
    [publicRoutes, (c) => (!state.loggedIn ? c.err(401, "UNAUTHENTICATED") : false), authedRoutes],
    { writes: state.writes },
  );

  return state;
}
