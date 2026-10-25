import { useQuery, useQueryClient } from "@tanstack/react-query";
import { KeyRoundIcon } from "lucide-react";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import {
  type GatewayOperation,
  type GatewayProvider,
  gatewayOperationQuery,
  modelGatewayKeys,
  operationInProgress,
  providerCapabilitiesQuery,
  providerOperationsQuery,
} from "~/features/model-gateway/api";
import { RotationOriginalKeyOption } from "~/features/model-gateway/components/ConnectionOptions";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { useApiMutation } from "~/hooks/useApiMutation";
import { formatDateTime } from "~/lib/format";

type KeyRotationCardProps = { tenant: string; provider: GatewayProvider };

/**
 * 外部连接的托管推理 Key 轮换（tokens.issue，plan §6.1.1 PR E.7）：平台在后端创建新的推理 Key，以推理探测验证后保存，再删除旧 Key；
 * 任何一步失败时旧 Key 照常可用，半途创建的 Key 会被清理。新 Key 从不显示。轮换是异步操作：受理后每 2 秒查询进度，结束后刷新连接
 * （推理凭据的末 4 位）与操作列表。能力不可用时按钮停用并说明原因。
 */
export function KeyRotationCard({ tenant, provider }: KeyRotationCardProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const qc = useQueryClient();
  const caps = useQuery(providerCapabilitiesQuery(tenant, provider.id));
  const capability = caps.data?.items.find((c) => c.capability === "tokens.issue");
  const supported = capability?.status === "supported";
  const ops = useQuery(providerOperationsQuery(tenant, provider.id));
  const latest = ops.data?.items.find((o) => o.type === "rotate_inference_key");
  const [activeId, setActiveId] = useState<string | null>(null);
  // 本页发起的轮换，或打开页面时仍在进行的轮换：轮询它的进度。
  const watchId = activeId ?? (latest && operationInProgress(latest.status) ? latest.id : null);
  const op = useQuery({ ...gatewayOperationQuery(tenant, watchId ?? ""), enabled: !!watchId });
  const current = (watchId ? op.data : undefined) ?? latest;
  const [confirming, setConfirming] = useState(false);
  const [confirmError, setConfirmError] = useState<unknown>(null);

  const finished = op.data && !operationInProgress(op.data.status) ? op.data : null;
  useEffect(() => {
    if (!finished) return;
    // exact：连接本身（推理凭据末 4 位）与操作列表；不重读后端上报的数据。
    void qc.invalidateQueries({
      queryKey: modelGatewayKeys.provider(tenant, provider.id),
      exact: true,
    });
    void qc.invalidateQueries({ queryKey: modelGatewayKeys.providers(tenant) });
    void qc.invalidateQueries({ queryKey: modelGatewayKeys.operations(tenant, provider.id) });
  }, [finished, qc, tenant, provider.id]);

  const rotate = useApiMutation({
    mutationFn: () =>
      api.modelGateway.rotateProviderInferenceKey({ path: { provider: provider.id } }),
    success: t("modelGateway:keyRotation.accepted", { name: provider.name }),
    error: (err) => gatewayErrorMessage(err, "keyRotation"),
    onSuccess: (o) => {
      qc.setQueryData(modelGatewayKeys.operation(tenant, o.id), o);
      setActiveId(o.id);
      void qc.invalidateQueries({ queryKey: modelGatewayKeys.operations(tenant, provider.id) });
    },
  });
  const busy = rotate.isPending || (current ? operationInProgress(current.status) : false);

  return (
    <Card data-testid="key-rotation-card">
      <CardHeader className="flex flex-row flex-wrap items-start justify-between gap-3">
        <div className="flex flex-col gap-1.5">
          <CardTitle>{t("modelGateway:keyRotation.title")}</CardTitle>
          <CardDescription>{t("modelGateway:keyRotation.description")}</CardDescription>
        </div>
        <Button
          variant="outline"
          size="sm"
          disabled={!supported || busy}
          aria-describedby={caps.isSuccess && !supported ? "key-rotation-unavailable" : undefined}
          onClick={() => {
            setConfirmError(null);
            setConfirming(true);
          }}
        >
          <KeyRoundIcon data-icon="inline-start" />
          {t("modelGateway:keyRotation.rotate")}
        </Button>
      </CardHeader>
      <CardContent className="flex flex-col gap-3 text-sm">
        <RotationOriginalKeyOption tenant={tenant} provider={provider} />
        {caps.isPending ? null : caps.isError ? (
          <ErrorAlert error={caps.error} />
        ) : !supported ? (
          <p
            id="key-rotation-unavailable"
            className="text-muted-foreground"
            data-testid="key-rotation-unavailable"
          >
            {t("modelGateway:keyRotation.unavailable", {
              reason: t(`modelGateway:external.reasons.${capability?.reason ?? "not_offered"}`),
            })}
          </p>
        ) : null}
        {ops.isPending ? (
          <Skeleton className="h-10" aria-busy="true" data-testid="key-rotation-loading" />
        ) : ops.isError ? (
          <ErrorAlert error={ops.error} />
        ) : !current ? (
          <p className="text-muted-foreground" data-testid="key-rotation-empty">
            {t("modelGateway:keyRotation.never")}
          </p>
        ) : (
          <OperationView operation={current} />
        )}
      </CardContent>
      <ConfirmDialog
        open={confirming}
        onOpenChange={setConfirming}
        title={t("modelGateway:keyRotation.confirmTitle", { name: provider.name })}
        description={
          <>
            {t("modelGateway:keyRotation.confirmIntro")}
            <ol className="mt-2 list-decimal pl-5 text-left">
              {(provider.rotation_delete_original_key === false
                ? (["create", "verify", "store", "revoke", "keep"] as const)
                : (["create", "verify", "store", "revoke"] as const)
              ).map((step) => (
                <li key={step}>{t(`modelGateway:keyRotation.steps.${step}`)}</li>
              ))}
            </ol>
            <span className="mt-2 block">{t("modelGateway:keyRotation.confirmSafety")}</span>
          </>
        }
        error={
          confirmError ? (
            <ErrorAlert
              error={confirmError}
              message={gatewayErrorMessage(confirmError, "keyRotation")}
            />
          ) : null
        }
        confirmLabel={t("modelGateway:keyRotation.rotate")}
        onConfirm={async () => {
          setConfirmError(null);
          try {
            await rotate.mutateAsync();
          } catch (err) {
            setConfirmError(err);
            throw err;
          }
        }}
      />
    </Card>
  );
}

/** 一次轮换的状态、时间、失败原因与警告。 */
function OperationView({ operation: o }: { operation: GatewayOperation }) {
  const { t, i18n } = useTranslation("modelGateway");
  const running = operationInProgress(o.status);
  const time = o.finished_at ?? o.started_at ?? o.created_at;
  const errorText = (code: string) => {
    for (const key of [`keyRotation.errorCodes.${code}`, `external.classes.${code}`]) {
      if (i18n.exists(`modelGateway:${key}`)) return t(key as never);
    }
    return t("keyRotation.errorCodes.unknown", { code });
  };
  return (
    <div className="flex flex-col gap-2" data-testid="key-rotation-latest" aria-live="polite">
      <div className="flex flex-wrap items-center gap-2">
        <span className="text-muted-foreground">{t("keyRotation.latest")}</span>
        <StatusBadge kind="gatewayOperation" status={o.status} />
        <span className="text-xs text-muted-foreground">
          {t(running ? "keyRotation.startedAt" : "keyRotation.finishedAt", {
            time: formatDateTime(time),
          })}
        </span>
      </div>
      {running ? (
        <p className="text-muted-foreground">{t("keyRotation.running")}</p>
      ) : o.status === "succeeded" ? (
        <p>{t("keyRotation.succeeded")}</p>
      ) : (
        <p className="text-destructive" role="status">
          {t("keyRotation.failed", { reason: errorText(o.error_code) })}
        </p>
      )}
      {o.warnings.map((w) => (
        <p key={w} className="text-xs text-warning-foreground">
          {t(`keyRotation.warnings.${w}`)}
        </p>
      ))}
    </div>
  );
}
