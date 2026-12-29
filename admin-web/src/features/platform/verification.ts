import { isApiError } from "~/api/errors";
import { defineSearchSchema, parseEnum, parseOptionalString } from "~/lib/searchParams";

export const signupStatuses = [
  "pending_email",
  "pending_approval",
  "approved",
  "rejected",
  "expired",
] as const;

const SIGNUP_STATUS_FILTERS = [...signupStatuses, "all"] as const;

export const signupRequestsSearch = defineSearchSchema((raw) => ({
  status: parseEnum(SIGNUP_STATUS_FILTERS, raw.status, "pending_approval"),
  cursor: parseOptionalString(raw.cursor),
}));

const INSTANCE_CLASS_RE = /^[a-z0-9][a-z0-9._-]*$/i;

export const forceReasonSchema = {
  safeParse(value: unknown): { success: true; data: string } | { success: false } {
    if (typeof value !== "string") return { success: false };
    const trimmed = value.trim();
    if (trimmed.length < 1 || trimmed.length > 500) return { success: false };
    return { success: true, data: trimmed };
  },
};

const instanceClassSchema = {
  safeParse(value: unknown): { success: true; data: string } | { success: false } {
    if (typeof value !== "string") return { success: false };
    if (value === "") return { success: true, data: "" };
    const trimmed = value.trim();
    if (trimmed.length <= 64 && INSTANCE_CLASS_RE.test(trimmed)) {
      return { success: true, data: trimmed };
    }
    return { success: false };
  },
};

export const verificationSettingsSchema = {
  shape: {
    instance_class: instanceClassSchema,
  },
  safeParse(value: unknown):
    | {
        success: true;
        data: {
          tenant_id: string;
          project_id: string;
          owner_id: string;
          instance_class: string;
        };
      }
    | { success: false } {
    if (!value || typeof value !== "object") return { success: false };
    const obj = value as Record<string, unknown>;
    if (
      typeof obj.tenant_id !== "string" ||
      obj.tenant_id.length < 1 ||
      typeof obj.project_id !== "string" ||
      obj.project_id.length < 1 ||
      typeof obj.owner_id !== "string" ||
      obj.owner_id.length < 1
    ) {
      return { success: false };
    }
    const cls = instanceClassSchema.safeParse(obj.instance_class);
    if (!cls.success) return { success: false };
    return {
      success: true,
      data: {
        tenant_id: obj.tenant_id,
        project_id: obj.project_id,
        owner_id: obj.owner_id,
        instance_class: cls.data,
      },
    };
  },
};

export function isVerificationGateError(error: unknown): boolean {
  return isApiError(error, "INVALID_STATE");
}
