import { errorMessage, isApiError } from "~/api/errors";
import { i18n } from "~/i18n";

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

export function gatewayErrorMessage(err: unknown, context: GatewayErrorContext): string {
  if (!isApiError(err)) return errorMessage(err);
  const index = err.details.member_index;
  if (context === "publish" && err.code === "INVALID_STATE" && typeof index === "number") {
    return i18n.t("modelGateway:errors.publish.INVALID_STATE_MEMBER", { n: index + 1 });
  }
  if (
    err.code === "MODEL_GATEWAY_DEDICATED_NOT_ALLOWED" &&
    err.details.reason === "bundled_backend"
  ) {
    return i18n.t("modelGateway:errors.dedicated.bundled_backend");
  }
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

export function isVersionConflict(err: unknown): boolean {
  return isApiError(err, "CONFLICT");
}

export function isResetOutcomeUnknown(err: unknown): boolean {
  return (
    isApiError(err, "UNAVAILABLE") &&
    (err.details.outcome_unknown === true || err.details.reason === "outcome_unknown")
  );
}
