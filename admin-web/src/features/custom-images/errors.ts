import { errorMessage, isApiError } from "~/api/errors";
import type { SpecViolation } from "~/features/custom-images/api";
import { i18n } from "~/i18n";

export type ImageErrorContext =
  | "save"
  | "revision"
  | "update"
  | "delete"
  | "build"
  | "cancel"
  | "review"
  | "render"
  | "logs"
  | "publish"
  | "deprecate"
  | "waive"
  | "rescan"
  | "policy";

export function imageReasonMessage(err: unknown): string | undefined {
  if (!isApiError(err)) return undefined;
  const reason = err.details.reason;
  if (typeof reason !== "string" || reason === "") return undefined;
  const key = `customImages:errors.reasons.${reason}`;
  return i18n.exists(key) ? String(i18n.t(key as never)) : undefined;
}

export function imageErrorMessage(err: unknown, context: ImageErrorContext): string {
  if (!isApiError(err)) return errorMessage(err);
  const reason = imageReasonMessage(err);
  if (reason) return reason;
  if (context === "update" && err.code === "INVALID_ARGUMENT") {
    const field = typeof err.details.field === "string" ? err.details.field : "";
    if (field !== "" && !field.startsWith("verification")) {
      return errorMessage(err);
    }
  }
  const key = `customImages:errors.${context}.${err.code}`;
  if (!i18n.exists(key)) return errorMessage(err);
  const instances = err.details.instances;
  return String(i18n.t(key as never, { count: typeof instances === "number" ? instances : 0 }));
}

export function specViolations(err: unknown): SpecViolation[] {
  if (!isApiError(err, "IMAGE_SPEC_INVALID")) return [];
  const v = err.details.violations;
  return Array.isArray(v)
    ? v.filter(
        (x): x is SpecViolation =>
          typeof x === "object" &&
          x !== null &&
          typeof (x as SpecViolation).field === "string" &&
          typeof (x as SpecViolation).message === "string",
      )
    : [];
}

export function conflictingBuildId(err: unknown): string | undefined {
  if (!isApiError(err, "CONFLICT")) return undefined;
  const id = err.details.build_id;
  return typeof id === "string" ? id : undefined;
}

export function blockingBuildId(err: unknown): string | undefined {
  if (!isApiError(err, "IMAGE_SCAN_BLOCKED", "IMAGE_NOT_READY")) return undefined;
  const id = err.details.build_id;
  return typeof id === "string" && id !== "" ? id : undefined;
}

const UNSELECTABLE_REASONS = ["not_published", "deprecated", "not_available_to_project"] as const;

export function defaultImageErrorMessage(err: unknown): string {
  const reason = imageReasonMessage(err);
  if (reason) return reason;
  if (isApiError(err, "INVALID_ARGUMENT")) {
    const reason = err.details.reason;
    if ((UNSELECTABLE_REASONS as readonly unknown[]).includes(reason)) {
      return String(i18n.t(`customImages:defaultImage.reasons.${reason as string}` as never));
    }
  }
  return errorMessage(err);
}
