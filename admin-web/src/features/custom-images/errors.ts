import { errorMessage, isApiError } from "~/api/errors";
import type { SpecViolation } from "~/features/custom-images/api";
import { i18n } from "~/i18n";

/** 同一错误码在不同操作中的含义不同（例如构建时的 CONFLICT 是"已有进行中的构建"，新建时是"key 已存在"）。 */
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

/**
 * 自定义镜像页面的错误文案：按操作与错误码取 customImages:errors.<context>.<CODE>，没有专门文案时用通用的错误码文案
 * （AGENTS.md §4.6，只按 code 与 details 判断，不解析 message）。
 */
export function imageErrorMessage(err: unknown, context: ImageErrorContext): string {
  if (!isApiError(err)) return errorMessage(err);
  const key = `customImages:errors.${context}.${err.code}`;
  if (!i18n.exists(key)) return errorMessage(err);
  const instances = err.details.instances;
  return String(i18n.t(key as never, { count: typeof instances === "number" ? instances : 0 }));
}

/** IMAGE_SPEC_INVALID 的逐项违规（details.violations）。 */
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

/** 构建冲突时已有的进行中构建（details.build_id）。 */
export function conflictingBuildId(err: unknown): string | undefined {
  if (!isApiError(err, "CONFLICT")) return undefined;
  const id = err.details.build_id;
  return typeof id === "string" ? id : undefined;
}

/** 发布被扫描阻断时最近一次构建（IMAGE_SCAN_BLOCKED / IMAGE_NOT_READY 的 details.build_id），用于跳转到构建详情。 */
export function blockingBuildId(err: unknown): string | undefined {
  if (!isApiError(err, "IMAGE_SCAN_BLOCKED", "IMAGE_NOT_READY")) return undefined;
  const id = err.details.build_id;
  return typeof id === "string" && id !== "" ? id : undefined;
}
