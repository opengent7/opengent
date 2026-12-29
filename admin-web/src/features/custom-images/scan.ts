import type {
  CustomImageBuild,
  ScanPolicy,
  ScanReport,
  TenantImagePolicy,
  Vulnerability,
} from "~/features/custom-images/api";

import {
  FINDING_SORTS,
  type FindingSort,
  SEVERITIES,
  type Severity,
} from "~/features/custom-images/constants";

export { FINDING_SORTS, SEVERITIES };
export type { FindingSort, Severity };

export const BLOCK_THRESHOLDS = [
  "LOW",
  "MEDIUM",
  "HIGH",
  "CRITICAL",
  "NONE",
] as const satisfies readonly ScanPolicy["block_severity"][];
export type BlockThreshold = (typeof BLOCK_THRESHOLDS)[number];

const BLOCK_THRESHOLD_RANK: Record<BlockThreshold, number> = {
  LOW: 0,
  MEDIUM: 1,
  HIGH: 2,
  CRITICAL: 3,
  NONE: 4,
};

const SEVERITY_RANK: Record<Severity, number> = {
  CRITICAL: 4,
  HIGH: 3,
  MEDIUM: 2,
  LOW: 1,
  UNKNOWN: 0,
};

export function thresholdAllowed(threshold: BlockThreshold, floor: BlockThreshold): boolean {
  return BLOCK_THRESHOLD_RANK[threshold] <= BLOCK_THRESHOLD_RANK[floor];
}

export type SeverityCounts = Record<Severity, number>;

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

export function parseScanPolicy(
  summary: Record<string, unknown> | undefined,
): ScanPolicy | undefined {
  return policyOf(summary?.policy);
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

export function dbUpdatedAt(report: Pick<ScanReport, "scan_db_version">): Date | undefined {
  const d = new Date(report.scan_db_version);
  return report.scan_db_version && !Number.isNaN(d.getTime()) ? d : undefined;
}

export function dbAgeDays(updatedAt: Date, now: Date): number {
  return Math.max(0, Math.floor((now.getTime() - updatedAt.getTime()) / 86_400_000));
}

export type FindingFilters = {
  severity?: Severity;
  layer?: Vulnerability["layer"];
  fixable?: boolean;
  q?: string;
};

type SearchIndex = {
  id: string;
  pkg: string;
  title: string;
  idLower: string;
  pkgLower: string;
  titleLower: string;
};

const searchIndexes = new WeakMap<Vulnerability, SearchIndex>();

function searchIndexOf(v: Vulnerability): SearchIndex {
  const cached = searchIndexes.get(v);
  if (cached && cached.id === v.id && cached.pkg === v.pkg && cached.title === v.title) {
    return cached;
  }
  const next: SearchIndex = {
    id: v.id,
    pkg: v.pkg,
    title: v.title,
    idLower: v.id.toLowerCase(),
    pkgLower: v.pkg.toLowerCase(),
    titleLower: v.title.toLowerCase(),
  };
  searchIndexes.set(v, next);
  return next;
}

export function filterFindings(
  items: readonly Vulnerability[],
  f: FindingFilters,
): Vulnerability[] {
  const q = f.q?.trim().toLowerCase();
  const out: Vulnerability[] = [];
  for (let i = 0; i < items.length; i++) {
    const v = items[i]!;
    if (f.severity && v.severity !== f.severity) continue;
    if (f.layer && v.layer !== f.layer) continue;
    if (f.fixable && v.fixed === "") continue;
    if (q) {
      const idx = searchIndexOf(v);
      if (!idx.idLower.includes(q) && !idx.pkgLower.includes(q) && !idx.titleLower.includes(q)) {
        continue;
      }
    }
    out.push(v);
  }
  return out;
}

const compareFindingText = new Intl.Collator().compare;

const compareSeverity = (a: Vulnerability, b: Vulnerability) =>
  (SEVERITY_RANK[b.severity] ?? 0) - (SEVERITY_RANK[a.severity] ?? 0);
const compareLayer = (a: Vulnerability, b: Vulnerability) =>
  a.layer === b.layer ? 0 : a.layer === "added" ? -1 : 1;
const comparePkg = (a: Vulnerability, b: Vulnerability) => compareFindingText(a.pkg, b.pkg);
const compareID = (a: Vulnerability, b: Vulnerability) => compareFindingText(a.id, b.id);

const FINDING_COMPARATORS: Record<FindingSort, (a: Vulnerability, b: Vulnerability) => number> = {
  severity: (a, b) =>
    compareSeverity(a, b) || compareLayer(a, b) || comparePkg(a, b) || compareID(a, b),
  package: (a, b) => comparePkg(a, b) || compareSeverity(a, b) || compareID(a, b),
  id: (a, b) => compareID(a, b) || comparePkg(a, b),
};

type ReportSnapshot = {
  refs: Vulnerability[];
  severities: Vulnerability["severity"][];
  layers: Vulnerability["layer"][];
  pkgs: string[];
  ids: string[];
};

type CachedReport = {
  snapshot: ReportSnapshot;
  sorts: Map<FindingSort, readonly Vulnerability[]>;
};

const sortedReports = new WeakMap<readonly Vulnerability[], CachedReport>();

function captureReportSnapshot(items: readonly Vulnerability[]): ReportSnapshot {
  const len = items.length;
  const refs = new Array<Vulnerability>(len);
  const severities = new Array<Vulnerability["severity"]>(len);
  const layers = new Array<Vulnerability["layer"]>(len);
  const pkgs = new Array<string>(len);
  const ids = new Array<string>(len);
  for (let i = 0; i < len; i++) {
    const v = items[i]!;
    refs[i] = v;
    severities[i] = v.severity;
    layers[i] = v.layer;
    pkgs[i] = v.pkg;
    ids[i] = v.id;
  }
  return { refs, severities, layers, pkgs, ids };
}

function reportSnapshotMatches(items: readonly Vulnerability[], snapshot: ReportSnapshot): boolean {
  const { refs, severities, layers, pkgs, ids } = snapshot;
  if (items.length !== refs.length) return false;
  for (let i = 0; i < items.length; i++) {
    const v = items[i]!;
    if (
      v !== refs[i] ||
      v.severity !== severities[i] ||
      v.layer !== layers[i] ||
      v.pkg !== pkgs[i] ||
      v.id !== ids[i]
    ) {
      return false;
    }
  }
  return true;
}

export function sortedFindings(
  items: readonly Vulnerability[],
  by: FindingSort,
): readonly Vulnerability[] {
  let cached = sortedReports.get(items);
  if (!cached || !reportSnapshotMatches(items, cached.snapshot)) {
    cached = {
      snapshot: captureReportSnapshot(items),
      sorts: new Map(),
    };
    sortedReports.set(items, cached);
  }
  const hit = cached.sorts.get(by);
  if (hit) return hit;
  const sorted = Object.freeze(sortFindings(items, by));
  cached.sorts.set(by, sorted);
  return sorted;
}

export function sortFindings(items: readonly Vulnerability[], by: FindingSort): Vulnerability[] {
  return items.toSorted(FINDING_COMPARATORS[by]);
}

export function findingBlocks(v: Vulnerability, p: ScanPolicy | undefined): boolean {
  if (!p || p.block_severity === "NONE" || v.layer === "base") return false;
  const rank = SEVERITY_RANK[v.severity] ?? 0;
  const threshold = SEVERITY_RANK[p.block_severity as Severity];
  return rank > 0 && rank >= threshold && (v.fixed !== "" || p.block_unfixed);
}

export function vulnerabilityURL(id: string): string {
  const enc = encodeURIComponent(id);
  if (/^CVE-\d{4}-\d+$/i.test(id)) return `https://nvd.nist.gov/vuln/detail/${enc}`;
  if (/^GHSA-/i.test(id)) return `https://github.com/advisories/${enc}`;
  return `https://avd.aquasec.com/nvd/${enc.toLowerCase()}`;
}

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

export function rescanAllowed(
  b: Pick<CustomImageBuild, "status" | "scan_status" | "image_ref">,
): boolean {
  if (!b.image_ref) return false;
  if (b.status === "succeeded" || b.status === "built") return true;
  return b.status === "rejected" && (b.scan_status === "blocked" || b.scan_status === "failed");
}

export function clampToFloor<T extends TenantImagePolicy>(p: T, floor: ScanPolicy): T {
  return {
    ...p,
    scan_block_severity: thresholdAllowed(p.scan_block_severity, floor.block_severity)
      ? p.scan_block_severity
      : floor.block_severity,
    scan_block_unfixed: p.scan_block_unfixed || floor.block_unfixed,
    allow_scan_waiver: p.allow_scan_waiver && floor.allow_waiver,
  };
}
