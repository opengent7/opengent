import { z } from "zod";

/** Days name the local start day; elapsed duration may cross midnight. */
export const maintenanceWindowSchema = z.object({
  days: z
    .array(z.number().int().min(0).max(6))
    .min(1)
    .max(7)
    .refine((days) => new Set(days).size === days.length),
  start: z.string().regex(/^([01]\d|2[0-3]):[0-5]\d$/),
  duration_minutes: z.number().int().min(30).max(720),
});

export const deleteTenantSchema = (slug: string) =>
  z.object({
    confirm_slug: z.literal(slug),
    reason: z.string().trim().min(1).max(2000),
  });

export function deletionRemainingDays(deleteAfter: string, now = new Date()): number {
  return Math.max(0, Math.ceil((new Date(deleteAfter).getTime() - now.getTime()) / 86_400_000));
}

/** Empty dates delegate the rolling 90-day default to the server. */
export const exportRangeSchema = z
  .object({ from: z.iso.date().or(z.literal("")), to: z.iso.date().or(z.literal("")) })
  .refine(({ from, to }) => {
    if (!from && !to) return true;
    const start = Date.parse(from);
    const end = Date.parse(to);
    return (
      Number.isFinite(start) &&
      Number.isFinite(end) &&
      end > start &&
      end - start <= 366 * 86_400_000
    );
  });
