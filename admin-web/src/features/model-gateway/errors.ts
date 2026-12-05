import { errorMessage, isApiError } from "~/api/errors";
import { i18n } from "~/i18n";

/** 同一错误码在不同操作中的含义不同（例如删除时的 CONFLICT 是"仍被引用"，发布时是"版本冲突"）。 */
export type GatewayErrorContext =
  | "providerSave"
  | "providerDelete"
  | "providerTest"
  | "upstreamModels"
  | "modelSync"
  | "accountSave"
  | "modelSave"
  | "modelDelete"
  | "routeGroupSave"
  | "routeGroupDraft"
  | "routeGroupDelete"
  | "routeHealth"
  | "publish"
  | "pluginToggle"
  | "managementCheck"
  | "keyRotation";

/**
 * 模型网关页面的错误文案：按操作与错误码取 modelGateway:errors.<context>.<CODE>，没有专门文案时用通用的错误码文案
 * （AGENTS.md §4.6，只按 code 判断，不解析 message）。发布校验失败时带上出错的成员序号（details.member_index）。
 */
export function gatewayErrorMessage(err: unknown, context: GatewayErrorContext): string {
  if (!isApiError(err)) return errorMessage(err);
  const index = err.details.member_index;
  if (context === "publish" && err.code === "INVALID_STATE" && typeof index === "number") {
    return i18n.t("modelGateway:errors.publish.INVALID_STATE_MEMBER", { n: index + 1 });
  }
  // 专属后端被拒绝的原因（平台未允许 / 平台自带的后端）各有文案。
  if (
    err.code === "MODEL_GATEWAY_DEDICATED_NOT_ALLOWED" &&
    err.details.reason === "bundled_backend"
  ) {
    return i18n.t("modelGateway:errors.dedicated.bundled_backend");
  }
  // 能力不可用：按 details.reason 说明（能力的不可用原因，或其他租户指向同一后端）。
  if (err.code === "MODEL_GATEWAY_CAPABILITY_UNAVAILABLE") {
    const reason = typeof err.details.reason === "string" ? err.details.reason : "";
    if (reason === "shared_backend") return i18n.t("modelGateway:errors.capability.shared_backend");
    const reasonKey = `modelGateway:external.reasons.${reason}`;
    if (reason && i18n.exists(reasonKey)) {
      return i18n.t("modelGateway:errors.capability.reason", {
        reason: i18n.t(reasonKey as never),
      });
    }
  }
  if (context === "routeHealth" && isResetOutcomeUnknown(err)) {
    return i18n.t("modelGateway:errors.routeHealth.OUTCOME_UNKNOWN");
  }
  const key = `modelGateway:errors.${context}.${err.code}`;
  return i18n.exists(key) ? i18n.t(key as never) : errorMessage(err);
}

/** 版本冲突（草稿已被其他管理员修改）：页面据此重新加载草稿。 */
export function isVersionConflict(err: unknown): boolean {
  return isApiError(err, "CONFLICT");
}

/** 冷却重置在 Gateway 侧可能已部分生效（如多批重置中途失败或传输超时）：面板应立即刷新运行态视图并提示核对。 */
export function isResetOutcomeUnknown(err: unknown): boolean {
  return (
    isApiError(err, "UNAVAILABLE") &&
    (err.details.outcome_unknown === true || err.details.reason === "outcome_unknown")
  );
}
