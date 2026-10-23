import type {
  CustomImageBuild,
  ScanPolicy,
  ScanReport,
  TenantImagePolicy,
  Vulnerability,
} from "~/features/custom-images/api";

/** 报告中的严重级别，从高到低（与服务端 domain.Severities 一致）。 */
export const SEVERITIES = [
  "CRITICAL",
  "HIGH",
  "MEDIUM",
  "LOW",
  "UNKNOWN",
] as const satisfies readonly Vulnerability["severity"][];
export type Severity = (typeof SEVERITIES)[number];

/** 阻断阈值，从严格到宽松：LOW 阻断 LOW 及以上，NONE 不阻断（与服务端 thresholdRank 一致）。 */
export const BLOCK_THRESHOLDS = [
  "LOW",
  "MEDIUM",
  "HIGH",
  "CRITICAL",
  "NONE",
] as const satisfies readonly ScanPolicy["block_severity"][];
export type BlockThreshold = (typeof BLOCK_THRESHOLDS)[number];

const SEVERITY_RANK: Record<Severity, number> = {
  CRITICAL: 4,
  HIGH: 3,
  MEDIUM: 2,
  LOW: 1,
  UNKNOWN: 0,
};

/**
 * 租户阈值是否满足平台下限：不能比下限宽松（下限 HIGH 时租户只能选 LOW / MEDIUM / HIGH）。下限 NONE 时任何阈值都可以。
 */
export function thresholdAllowed(threshold: BlockThreshold, floor: BlockThreshold): boolean {
  return BLOCK_THRESHOLDS.indexOf(threshold) <= BLOCK_THRESHOLDS.indexOf(floor);
}

export type SeverityCounts = Record<Severity, number>;

/** 扫描摘要（scan_summary 与报告的 summary 是无固定结构的对象，这里取界面用到的字段并容忍缺失）。 */
export type ScanSummary = {
  added: SeverityCounts;
  base: SeverityCounts;
  blocking: number;
  policy?: ScanPolicy;
  dbUpdatedAt?: string;
  dbStale: boolean;
  javaDB?: boolean;
  error?: string;
};

function counts(v: unknown): SeverityCounts {
  const src = typeof v === "object" && v !== null ? (v as Record<string, unknown>) : {};
  const out = { CRITICAL: 0, HIGH: 0, MEDIUM: 0, LOW: 0, UNKNOWN: 0 };
  for (const s of SEVERITIES) {
    const n = src[s];
    out[s] = typeof n === "number" && Number.isFinite(n) ? n : 0;
  }
  return out;
}

function policyOf(v: unknown): ScanPolicy | undefined {
  if (typeof v !== "object" || v === null) return undefined;
  const p = v as Partial<ScanPolicy>;
  if (typeof p.block_severity !== "string") return undefined;
  return {
    block_severity: p.block_severity,
    block_unfixed: p.block_unfixed === true,
    allow_waiver: p.allow_waiver !== false,
  };
}

export function parseScanSummary(summary: Record<string, unknown> | undefined): ScanSummary {
  const s = summary ?? {};
  return {
    added: counts(s.added),
    base: counts(s.base),
    blocking: typeof s.blocking === "number" ? s.blocking : 0,
    policy: policyOf(s.policy),
    dbUpdatedAt: typeof s.db_updated_at === "string" ? s.db_updated_at : undefined,
    dbStale: s.db_stale === true,
    javaDB: typeof s.java_db === "boolean" ? s.java_db : undefined,
    error: typeof s.error === "string" && s.error !== "" ? s.error : undefined,
  };
}

/** 漏洞库的更新时间：报告的 scan_db_version 是 RFC 3339 时间；解析失败时为 undefined（只显示原文）。 */
export function dbUpdatedAt(report: Pick<ScanReport, "scan_db_version">): Date | undefined {
  const d = new Date(report.scan_db_version);
  return report.scan_db_version && !Number.isNaN(d.getTime()) ? d : undefined;
}

/** 漏洞库的年龄（整天）。 */
export function dbAgeDays(updatedAt: Date, now: Date): number {
  return Math.max(0, Math.floor((now.getTime() - updatedAt.getTime()) / 86_400_000));
}

export type FindingFilters = {
  severity?: Severity;
  layer?: Vulnerability["layer"];
  /** 只看有修复版本的。 */
  fixable?: boolean;
  /** 按漏洞编号、包名或标题搜索（不区分大小写）。 */
  q?: string;
};

export const FINDING_SORTS = ["severity", "package", "id"] as const;
export type FindingSort = (typeof FINDING_SORTS)[number];

export function filterFindings(
  items: readonly Vulnerability[],
  f: FindingFilters,
): Vulnerability[] {
  const q = f.q?.trim().toLowerCase();
  return items.filter(
    (v) =>
      (!f.severity || v.severity === f.severity) &&
      (!f.layer || v.layer === f.layer) &&
      (!f.fixable || v.fixed !== "") &&
      (!q ||
        v.id.toLowerCase().includes(q) ||
        v.pkg.toLowerCase().includes(q) ||
        v.title.toLowerCase().includes(q)),
  );
}

/**
 * 排序：按严重级别时新增层在前（可能阻断），同级按包名；按包名或编号时字典序，同名按严重级别。排序稳定，不改原数组。
 */
export function sortFindings(items: readonly Vulnerability[], by: FindingSort): Vulnerability[] {
  const bySeverity = (a: Vulnerability, b: Vulnerability) =>
    (SEVERITY_RANK[b.severity] ?? 0) - (SEVERITY_RANK[a.severity] ?? 0);
  const byLayer = (a: Vulnerability, b: Vulnerability) =>
    a.layer === b.layer ? 0 : a.layer === "added" ? -1 : 1;
  const byPkg = (a: Vulnerability, b: Vulnerability) => a.pkg.localeCompare(b.pkg);
  const byID = (a: Vulnerability, b: Vulnerability) => a.id.localeCompare(b.id);
  const cmp: Record<FindingSort, (a: Vulnerability, b: Vulnerability) => number> = {
    severity: (a, b) => bySeverity(a, b) || byLayer(a, b) || byPkg(a, b) || byID(a, b),
    package: (a, b) => byPkg(a, b) || bySeverity(a, b) || byID(a, b),
    id: (a, b) => byID(a, b) || byPkg(a, b),
  };
  return items.toSorted(cmp[by]);
}

/** 这条漏洞是否按策略阻断（与服务端 Vulnerability.Blocks 一致，只用于在明细中标出）。 */
export function findingBlocks(v: Vulnerability, p: ScanPolicy | undefined): boolean {
  if (!p || p.block_severity === "NONE" || v.layer === "base") return false;
  const rank = SEVERITY_RANK[v.severity] ?? 0;
  const threshold = SEVERITY_RANK[p.block_severity as Severity];
  return rank > 0 && rank >= threshold && (v.fixed !== "" || p.block_unfixed);
}

/** 漏洞详情链接：CVE 到 NVD，GHSA 到 GitHub Advisory，其余（发行版自有编号等）到 Aqua 漏洞库。 */
export function vulnerabilityURL(id: string): string {
  const enc = encodeURIComponent(id);
  if (/^CVE-\d{4}-\d+$/i.test(id)) return `https://nvd.nist.gov/vuln/detail/${enc}`;
  if (/^GHSA-/i.test(id)) return `https://github.com/advisories/${enc}`;
  return `https://avd.aquasec.com/nvd/${enc.toLowerCase()}`;
}

/**
 * 豁免是否可用（plan-custom-images.md 6.1，与服务端 CheckScanWaiver 一致）：只有被扫描策略拒绝的构建可以豁免；扫描失败
 * 不能豁免（只能重新扫描）；租户策略或平台下限禁止豁免时不可用。只有租户管理员可以豁免。
 */
export type WaiveState =
  | { kind: "available" }
  | { kind: "not_blocked" }
  | { kind: "scan_failed" }
  | { kind: "not_admin" }
  | { kind: "disabled"; by: "platform" | "tenant" };

export function waiveState(
  b: Pick<CustomImageBuild, "status" | "scan_status" | "error_code">,
  opts: { isTenantAdmin: boolean; effective?: ScanPolicy; platformFloor?: ScanPolicy },
): WaiveState {
  if (b.scan_status === "failed") return { kind: "scan_failed" };
  if (
    b.status !== "rejected" ||
    b.scan_status !== "blocked" ||
    b.error_code !== "IMAGE_SCAN_BLOCKED"
  )
    return { kind: "not_blocked" };
  if (!opts.isTenantAdmin) return { kind: "not_admin" };
  if (opts.platformFloor && !opts.platformFloor.allow_waiver)
    return { kind: "disabled", by: "platform" };
  if (opts.effective && !opts.effective.allow_waiver) return { kind: "disabled", by: "tenant" };
  return { kind: "available" };
}

/** 能否重新扫描（与服务端 RescanSourceAllowed 一致）：产物已推送且未回收。 */
export function rescanAllowed(
  b: Pick<CustomImageBuild, "status" | "scan_status" | "image_ref">,
): boolean {
  if (!b.image_ref) return false;
  if (b.status === "succeeded" || b.status === "built") return true;
  return b.status === "rejected" && (b.scan_status === "blocked" || b.scan_status === "failed");
}

/**
 * 把租户策略收紧到平台下限（与服务端 CheckImagePolicyFloor 对应）：平台下限在租户设置之后提高时，表单以收紧后的值为起点，
 * 否则保存会被拒绝（INVALID_ARGUMENT）。
 */
export function clampToFloor(p: TenantImagePolicy, floor: ScanPolicy): TenantImagePolicy {
  return {
    ...p,
    scan_block_severity: thresholdAllowed(p.scan_block_severity, floor.block_severity)
      ? p.scan_block_severity
      : floor.block_severity,
    scan_block_unfixed: p.scan_block_unfixed || floor.block_unfixed,
    allow_scan_waiver: p.allow_scan_waiver && floor.allow_waiver,
  };
}
