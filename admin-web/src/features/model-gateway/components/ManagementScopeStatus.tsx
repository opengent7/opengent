import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import { Spinner } from "~/components/ui/spinner";
import { type GatewayProvider, modelGatewayKeys } from "~/features/model-gateway/api";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { useApiMutation } from "~/hooks/useApiMutation";
import { formatDateTime } from "~/lib/format";

/** 有自己文案的探测结果；其余（管理读取的失败分类）显示为 failed，并说明原因。 */
const PROBE_STATES = new Set([
  "pending",
  "ok",
  "identity_mismatch",
  "privileged_credential",
  "unavailable",
  "not_privileged",
  "shared_backend",
  "bundled_backend",
]);

type ManagementScopeStatusProps = { tenant: string; provider: GatewayProvider };

/**
 * 外部连接的管理级别与最近一次级别探测（plan §6.1.1）：级别、探测结果、读到的后端身份（用户 ID）与时间；申请了级别的连接可以
 * "重新核对"（`:check-management`）。只有结果为 ok 时连接具备申请的级别；dedicated 另显示租户管理员的确认（谁、何时）。
 */
export function ManagementScopeStatus({ tenant, provider: p }: ManagementScopeStatusProps) {
  const { t } = useTranslation("modelGateway");
  const recheck = useApiMutation({
    mutationFn: () => api.modelGateway.checkProviderManagement({ path: { provider: p.id } }),
    invalidate: [modelGatewayKeys.provider(tenant, p.id), modelGatewayKeys.providers(tenant)],
    success: t("managementScope.rechecked"),
    error: (err) => gatewayErrorMessage(err, "managementCheck"),
  });
  const scope = p.management_scope ?? "none";
  if (scope === "none") {
    return <span>{t("managementScope.scopes.none")}</span>;
  }
  const result = p.management_result ?? "";
  const state = PROBE_STATES.has(result) ? result : "failed";
  return (
    <div className="flex flex-col gap-1.5">
      <div className="flex flex-wrap items-center gap-2">
        <span>{t(`managementScope.scopes.${scope}`)}</span>
        {result ? <StatusBadge kind="managementProbe" status={state} /> : null}
        <Button
          variant="outline"
          size="xs"
          disabled={recheck.isPending}
          onClick={() => recheck.mutate()}
        >
          {recheck.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("managementScope.recheck")}
        </Button>
      </div>
      <p className="text-xs text-muted-foreground">
        {t(`managementScope.results.${state}` as "managementScope.results.ok", {
          id: p.management_identity,
        })}
        {state === "failed" ? (
          <>
            {" "}
            {t("managementScope.failedReason", {
              reason: t(`external.classes.${result}` as "external.classes.internal", {
                defaultValue: result,
              }),
            })}
          </>
        ) : null}
      </p>
      <p className="text-xs text-muted-foreground tabular-nums">
        {p.management_identity && state !== "identity_mismatch"
          ? `${t("managementScope.identity", { id: p.management_identity })} · `
          : null}
        {p.management_checked_at
          ? t("managementScope.checkedAt", {
              time: formatDateTime(p.management_checked_at),
            })
          : t("managementScope.notChecked")}
      </p>
      {scope === "dedicated" && p.dedicated_attested_at ? (
        <p className="text-xs text-muted-foreground" data-testid="dedicated-attestation">
          {t("managementScope.attested", {
            by: p.dedicated_attested_by ?? "—",
            time: formatDateTime(p.dedicated_attested_at),
          })}
        </p>
      ) : null}
    </div>
  );
}
