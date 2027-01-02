type ParseResult<T> = { success: true; data: T } | { success: false };

function makeSchema<T>(validate: (value: unknown) => ParseResult<T>) {
  return {
    safeParse: validate,
    parse(value: unknown): T {
      const res = validate(value);
      if (!res.success) {
        throw new Error("Validation failed");
      }
      return res.data;
    },
  };
}

const TIME_RE = /^([01]\d|2[0-3]):[0-5]\d$/;
const ISO_DATE_RE = /^(\d{4})-(\d{2})-(\d{2})$/;
const HOSTNAME_RE =
  /^(?=.{1,253}\.?$)[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(?:\.[a-zA-Z0-9](?:[-0-9a-zA-Z]{0,61}[a-zA-Z0-9])?)*\.?$/;
const EMAIL_RE =
  /^(?:[A-Za-z0-9_'+-]+\.)*[A-Za-z0-9_'+-]*[A-Za-z0-9_+-]@(?:[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?\.)+[A-Za-z]{2,}$/;

function isIsoDate(value: unknown): value is string {
  if (typeof value !== "string") return false;
  const match = ISO_DATE_RE.exec(value);
  if (!match) return false;
  const y = Number(match[1]);
  const m = Number(match[2]);
  const d = Number(match[3]);
  if (m < 1 || m > 12 || d < 1 || d > 31) return false;
  const dt = new Date(Date.UTC(y, m - 1, d));
  return dt.getUTCFullYear() === y && dt.getUTCMonth() === m - 1 && dt.getUTCDate() === d;
}

export function isValidEmailDomain(value: string): boolean {
  return value.includes(".") && HOSTNAME_RE.test(value);
}

export function isValidAlertEmail(value: string): boolean {
  return EMAIL_RE.test(value);
}

export const maintenanceWindowSchema = makeSchema<{
  days: number[];
  start: string;
  duration_minutes: number;
}>((value) => {
  if (!value || typeof value !== "object") return { success: false };
  const obj = value as Record<string, unknown>;
  if (!Array.isArray(obj.days) || obj.days.length < 1 || obj.days.length > 7) {
    return { success: false };
  }
  const seen = new Set<number>();
  const days: number[] = [];
  for (const item of obj.days) {
    if (typeof item !== "number" || !Number.isInteger(item) || item < 0 || item > 6) {
      return { success: false };
    }
    if (seen.has(item)) return { success: false };
    seen.add(item);
    days.push(item);
  }
  if (typeof obj.start !== "string" || !TIME_RE.test(obj.start)) {
    return { success: false };
  }
  const duration = obj.duration_minutes;
  if (
    typeof duration !== "number" ||
    !Number.isInteger(duration) ||
    duration < 30 ||
    duration > 720
  ) {
    return { success: false };
  }
  return {
    success: true,
    data: { days, start: obj.start, duration_minutes: duration },
  };
});

export const deleteTenantSchema = (slug: string) =>
  makeSchema<{ confirm_slug: string; reason: string }>((value) => {
    if (!value || typeof value !== "object") return { success: false };
    const obj = value as Record<string, unknown>;
    if (obj.confirm_slug !== slug) return { success: false };
    if (typeof obj.reason !== "string") return { success: false };
    const reason = obj.reason.trim();
    if (reason.length < 1 || reason.length > 500) return { success: false };
    return { success: true, data: { confirm_slug: slug, reason } };
  });

export function deletionRemainingDays(deleteAfter: string, now = new Date()): number {
  return Math.max(0, Math.ceil((new Date(deleteAfter).getTime() - now.getTime()) / 86_400_000));
}

export const exportRangeSchema = makeSchema<{ from: string; to: string }>((value) => {
  if (!value || typeof value !== "object") return { success: false };
  const obj = value as Record<string, unknown>;
  const from = obj.from;
  const to = obj.to;
  if (from !== "" && !isIsoDate(from)) return { success: false };
  if (to !== "" && !isIsoDate(to)) return { success: false };
  if (from === "" && to === "") {
    return { success: true, data: { from: "", to: "" } };
  }
  if (from === "" || to === "") return { success: false };
  const start = Date.parse(from);
  const end = Date.parse(to);
  if (
    !Number.isFinite(start) ||
    !Number.isFinite(end) ||
    end < start ||
    end - start > 365 * 86_400_000
  ) {
    return { success: false };
  }
  return { success: true, data: { from, to } };
});
