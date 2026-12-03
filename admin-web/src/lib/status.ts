import {
  ArchiveIcon,
  CircleAlertIcon,
  CircleCheckIcon,
  CircleDashedIcon,
  CircleMinusIcon,
  CirclePauseIcon,
  CircleXIcon,
  InfoIcon,
  LoaderCircleIcon,
  type LucideIcon,
  MoonIcon,
  OctagonAlertIcon,
  ShieldCheckIcon,
  TriangleAlertIcon,
} from "lucide-react";

/** 状态的语气：决定颜色（语义令牌）；图标与文案另外表达，不只靠颜色（AGENTS.md §4.3）。 */
export type Tone = "success" | "warning" | "error" | "info" | "neutral" | "progress";

export type StatusStyle = { tone: Tone; icon: LucideIcon };

/** 各资源的状态 → 样式。新增状态在这里登记，文案在 status 命名空间 <kind>.<status>。 */
export const STATUS_STYLES = {
  signup: {
    pending_email: { tone: "info", icon: CircleDashedIcon },
    pending_approval: { tone: "warning", icon: CircleDashedIcon },
    approved: { tone: "success", icon: CircleCheckIcon },
    rejected: { tone: "error", icon: CircleXIcon },
    expired: { tone: "neutral", icon: CircleMinusIcon },
  },
  relayRenewal: {
    pending: { tone: "warning", icon: CircleDashedIcon },
    approved: { tone: "info", icon: CircleCheckIcon },
    rejected: { tone: "neutral", icon: CircleXIcon },
    issued: { tone: "success", icon: CircleCheckIcon },
  },
  verification: {
    none: { tone: "neutral", icon: CircleDashedIcon },
    pending: { tone: "info", icon: CircleDashedIcon },
    running: { tone: "progress", icon: LoaderCircleIcon },
    passed: { tone: "success", icon: CircleCheckIcon },
    failed: { tone: "error", icon: CircleXIcon },
  },
  verificationCheck: {
    pass: { tone: "success", icon: CircleCheckIcon },
    fail: { tone: "error", icon: CircleXIcon },
    skip: { tone: "neutral", icon: CircleMinusIcon },
  },
  breakGlass: {
    pending: { tone: "warning", icon: CircleDashedIcon },
    active: { tone: "success", icon: CircleCheckIcon },
    denied: { tone: "error", icon: CircleXIcon },
    expired: { tone: "neutral", icon: CircleMinusIcon },
    revoked: { tone: "neutral", icon: CircleXIcon },
  },
  member: {
    active: { tone: "success", icon: CircleCheckIcon },
    disabled: { tone: "neutral", icon: CircleMinusIcon },
  },
  project: {
    active: { tone: "success", icon: CircleCheckIcon },
    archived: { tone: "neutral", icon: CirclePauseIcon },
  },
  tenant: {
    active: { tone: "success", icon: CircleCheckIcon },
    suspended: { tone: "warning", icon: CirclePauseIcon },
    deleting: { tone: "error", icon: CircleXIcon },
  },
  instance: {
    pending: { tone: "progress", icon: LoaderCircleIcon },
    provisioning: { tone: "progress", icon: LoaderCircleIcon },
    starting: { tone: "progress", icon: LoaderCircleIcon },
    running: { tone: "success", icon: CircleCheckIcon },
    hibernating: { tone: "progress", icon: LoaderCircleIcon },
    hibernated: { tone: "info", icon: MoonIcon },
    waking: { tone: "progress", icon: LoaderCircleIcon },
    restarting: { tone: "progress", icon: LoaderCircleIcon },
    stopping: { tone: "progress", icon: LoaderCircleIcon },
    stopped: { tone: "neutral", icon: CirclePauseIcon },
    reclaiming: { tone: "progress", icon: LoaderCircleIcon },
    archived: { tone: "neutral", icon: ArchiveIcon },
    purged: { tone: "neutral", icon: CircleDashedIcon },
    failed: { tone: "error", icon: CircleXIcon },
    unavailable: { tone: "error", icon: CircleAlertIcon },
    snapshotting: { tone: "progress", icon: LoaderCircleIcon },
    rebuilding: { tone: "progress", icon: LoaderCircleIcon },
    delete_pending: { tone: "warning", icon: CircleAlertIcon },
    deleting: { tone: "progress", icon: LoaderCircleIcon },
  },
  target: {
    pending: { tone: "progress", icon: LoaderCircleIcon },
    ready: { tone: "success", icon: CircleCheckIcon },
    not_ready: { tone: "error", icon: CircleAlertIcon },
  },
  node: {
    pending: { tone: "progress", icon: LoaderCircleIcon },
    ready: { tone: "success", icon: CircleCheckIcon },
    not_ready: { tone: "error", icon: CircleAlertIcon },
    cordoned: { tone: "warning", icon: CirclePauseIcon },
    draining: { tone: "warning", icon: LoaderCircleIcon },
  },
  firewall: {
    unknown: { tone: "warning", icon: CircleDashedIcon },
    healthy: { tone: "success", icon: CircleCheckIcon },
    unhealthy: { tone: "error", icon: CircleAlertIcon },
  },
  invitation: {
    pending: { tone: "info", icon: CircleDashedIcon },
    expired: { tone: "neutral", icon: CircleMinusIcon },
  },
  snapshot: {
    pending: { tone: "progress", icon: LoaderCircleIcon },
    uploading: { tone: "progress", icon: LoaderCircleIcon },
    available: { tone: "success", icon: CircleCheckIcon },
    failed: { tone: "error", icon: CircleXIcon },
    deleting: { tone: "progress", icon: LoaderCircleIcon },
  },
  template: {
    building: { tone: "progress", icon: LoaderCircleIcon },
    ready: { tone: "success", icon: CircleCheckIcon },
    failed: { tone: "error", icon: CircleXIcon },
  },
  gatewayProvider: {
    active: { tone: "success", icon: CircleCheckIcon },
    disabled: { tone: "neutral", icon: CircleMinusIcon },
  },
  /** 外部连接管理级别的探测结果（plan §6.1.1）；其余失败分类显示为 failed，原因另行说明。 */
  managementProbe: {
    pending: { tone: "info", icon: CircleDashedIcon },
    ok: { tone: "success", icon: ShieldCheckIcon },
    identity_mismatch: { tone: "error", icon: CircleXIcon },
    privileged_credential: { tone: "error", icon: OctagonAlertIcon },
    unavailable: { tone: "warning", icon: TriangleAlertIcon },
    failed: { tone: "error", icon: CircleAlertIcon },
    not_privileged: { tone: "error", icon: CircleXIcon },
    shared_backend: { tone: "error", icon: OctagonAlertIcon },
    bundled_backend: { tone: "warning", icon: OctagonAlertIcon },
  },
  /** 外部后端的上游账户（accounts.read，dedicated，产品决定 161：只显示状态）。 */
  externalAccount: {
    active: { tone: "success", icon: CircleCheckIcon },
    disabled: { tone: "neutral", icon: CircleMinusIcon },
    error: { tone: "error", icon: CircleAlertIcon },
    unavailable: { tone: "warning", icon: CirclePauseIcon },
    rate_limited: { tone: "warning", icon: TriangleAlertIcon },
    pending: { tone: "info", icon: CircleDashedIcon },
    other: { tone: "neutral", icon: InfoIcon },
  },
  /** 对账报告中的差异（usage.reconcile，PR E.6）：缺失为错误，数字不一致为警告。 */
  reconcileDiff: {
    missing_on_backend: { tone: "error", icon: CircleXIcon },
    missing_in_opengent: { tone: "error", icon: OctagonAlertIcon },
    token_mismatch: { tone: "warning", icon: TriangleAlertIcon },
    cost_mismatch: { tone: "warning", icon: CircleAlertIcon },
  },
  /** 模型网关连接的异步操作（推理 Key 轮换，PR E.7）。 */
  gatewayOperation: {
    pending: { tone: "progress", icon: LoaderCircleIcon },
    running: { tone: "progress", icon: LoaderCircleIcon },
    succeeded: { tone: "success", icon: CircleCheckIcon },
    failed: { tone: "error", icon: CircleXIcon },
  },
  gatewayAccount: {
    active: { tone: "success", icon: CircleCheckIcon },
    disabled: { tone: "neutral", icon: CircleMinusIcon },
    pending_authorization: { tone: "warning", icon: CircleDashedIcon },
    error: { tone: "error", icon: CircleAlertIcon },
  },
  catalogEntry: {
    enabled: { tone: "success", icon: CircleCheckIcon },
    disabled: { tone: "neutral", icon: CircleMinusIcon },
  },
  routeGroup: {
    draft: { tone: "info", icon: CircleDashedIcon },
    published: { tone: "success", icon: CircleCheckIcon },
    disabled: { tone: "neutral", icon: CirclePauseIcon },
  },
  // 模型网关插件：本租户的启用状态与平台的允许 / 禁止。
  gatewayPlugin: {
    enabled: { tone: "success", icon: CircleCheckIcon },
    disabled: { tone: "neutral", icon: CircleMinusIcon },
  },
  gatewayPluginPlatform: {
    allowed: { tone: "success", icon: CircleCheckIcon },
    denied: { tone: "error", icon: CircleXIcon },
  },
  llmRequest: {
    succeeded: { tone: "success", icon: CircleCheckIcon },
    failed: { tone: "error", icon: CircleXIcon },
    denied: { tone: "warning", icon: CircleMinusIcon },
    aborted: { tone: "neutral", icon: CirclePauseIcon },
  },
  customImage: {
    active: { tone: "success", icon: CircleCheckIcon },
    deprecated: { tone: "neutral", icon: CircleMinusIcon },
  },
  imageRevision: {
    not_required: { tone: "neutral", icon: CircleCheckIcon },
    pending: { tone: "warning", icon: CircleDashedIcon },
    approved: { tone: "success", icon: CircleCheckIcon },
    rejected: { tone: "error", icon: CircleXIcon },
  },
  // 自定义镜像构建（plan-custom-images.md 4.8）：built 是推送后、扫描判定前的瞬时状态（CI3 遗留的构建可能停在这里）。
  imageBuild: {
    queued: { tone: "info", icon: CircleDashedIcon },
    preparing: { tone: "progress", icon: LoaderCircleIcon },
    building: { tone: "progress", icon: LoaderCircleIcon },
    scanning: { tone: "progress", icon: LoaderCircleIcon },
    publishing: { tone: "progress", icon: LoaderCircleIcon },
    verifying: { tone: "progress", icon: LoaderCircleIcon },
    built: { tone: "info", icon: CircleCheckIcon },
    succeeded: { tone: "success", icon: CircleCheckIcon },
    failed: { tone: "error", icon: CircleXIcon },
    rejected: { tone: "error", icon: CircleAlertIcon },
    cancelled: { tone: "neutral", icon: CircleMinusIcon },
    pruned: { tone: "neutral", icon: ArchiveIcon },
  },
  // 构建的漏洞扫描状态（plan-custom-images.md 6.1）：blocked 可豁免或重新扫描，failed 只能重新扫描。
  imageScan: {
    pending: { tone: "info", icon: CircleDashedIcon },
    passed: { tone: "success", icon: CircleCheckIcon },
    blocked: { tone: "error", icon: CircleAlertIcon },
    waived: { tone: "warning", icon: ShieldCheckIcon },
    failed: { tone: "error", icon: CircleXIcon },
  },
  // 构建的在线验证（plan-custom-images.md 6.3）：skipped 表示不需要验证。
  imageVerification: {
    pending: { tone: "info", icon: CircleDashedIcon },
    skipped: { tone: "neutral", icon: CircleMinusIcon },
    running: { tone: "progress", icon: LoaderCircleIcon },
    passed: { tone: "success", icon: CircleCheckIcon },
    failed: { tone: "error", icon: CircleXIcon },
  },
  // 漏洞严重级别（Trivy）：图标随级别不同，不只靠颜色区分。
  vulnSeverity: {
    CRITICAL: { tone: "error", icon: OctagonAlertIcon },
    HIGH: { tone: "error", icon: TriangleAlertIcon },
    MEDIUM: { tone: "warning", icon: TriangleAlertIcon },
    LOW: { tone: "info", icon: InfoIcon },
    UNKNOWN: { tone: "neutral", icon: CircleDashedIcon },
  },
  modelVirtualKey: {
    active: { tone: "success", icon: CircleCheckIcon },
    expired: { tone: "neutral", icon: CircleMinusIcon },
    revoked: { tone: "neutral", icon: CircleXIcon },
  },
  operation: {
    pending: { tone: "progress", icon: LoaderCircleIcon },
    running: { tone: "progress", icon: LoaderCircleIcon },
    succeeded: { tone: "success", icon: CircleCheckIcon },
    failed: { tone: "error", icon: CircleXIcon },
  },
  systemComponent: {
    ok: { tone: "success", icon: CircleCheckIcon },
    degraded: { tone: "warning", icon: CircleAlertIcon },
    disabled: { tone: "neutral", icon: CircleMinusIcon },
    unknown: { tone: "neutral", icon: CircleDashedIcon },
  },
  runtime: {
    testing: { tone: "info", icon: CircleDashedIcon },
    published: { tone: "success", icon: CircleCheckIcon },
    deprecated: { tone: "warning", icon: CircleMinusIcon },
    blocked: { tone: "error", icon: CircleXIcon },
  },
} as const satisfies Record<string, Record<string, StatusStyle>>;

export type StatusKind = keyof typeof STATUS_STYLES;

const UNKNOWN: StatusStyle = { tone: "neutral", icon: CircleDashedIcon };

export function statusStyle(kind: StatusKind, status: string): StatusStyle {
  return (STATUS_STYLES[kind] as Record<string, StatusStyle>)[status] ?? UNKNOWN;
}
