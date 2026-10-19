import { z } from "zod";
import { isApiError } from "~/api/errors";

export const signupStatuses = [
  "pending_email",
  "pending_approval",
  "approved",
  "rejected",
  "expired",
] as const;
export const signupRequestsSearch = z.object({
  status: z
    .enum([...signupStatuses, "all"])
    .catch("pending_approval")
    .default("pending_approval"),
  cursor: z.string().optional(),
});

export const forceReasonSchema = z.string().trim().min(1).max(500);
export const verificationSettingsSchema = z.object({
  tenant_id: z.string().min(1),
  project_id: z.string().min(1),
  owner_id: z.string().min(1),
  instance_class: z
    .string()
    .trim()
    .max(64)
    .regex(/^[a-z0-9][a-z0-9._-]*$/i)
    .or(z.literal("")),
});

/** The release gate currently uses INVALID_STATE without structured details (catalog.go). */
export function isVerificationGateError(error: unknown): boolean {
  return isApiError(error, "INVALID_STATE");
}
