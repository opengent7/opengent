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
 * 带 `details.reason` 的拒绝原因（与操作无关）：审批前不能构建（第 50 项）、成员不能选择标准镜像（第 77 项）、超级管理员只读
 * （第 64 项）。没有登记的原因返回 undefined。
 */
export function imageReasonMessage(err: unknown): string | undefined {
  if (!isApiError(err)) return undefined;
  const reason = err.details.reason;
  if (typeof reason !== "string" || reason === "") return undefined;
  const key = `customImages:errors.reasons.${reason}`;
  return i18n.exists(key) ? String(i18n.t(key as never)) : undefined;
}

/**
 * 自定义镜像页面的错误文案：先按 `details.reason`（imageReasonMessage），再按操作与错误码取
 * customImages:errors.<context>.<CODE>，没有专门文案时用通用的错误码文案（AGENTS.md §4.6，只按 code 与 details 判断，
 * 不解析 message）。
 */
export function imageErrorMessage(err: unknown, context: ImageErrorContext): string {
  if (!isApiError(err)) return errorMessage(err);
  const reason = imageReasonMessage(err);
  if (reason) return reason;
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

const UNSELECTABLE_REASONS = ["not_published", "deprecated", "not_available_to_project"] as const;

/**
 * 设置项目默认 / 租户默认镜像失败时的文案：镜像不可选时按 `details.reason`（未发布、已弃用、对该项目不可用）说明，
 * 其余按错误码的通用文案。
 */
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
