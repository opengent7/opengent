import { useQuery, useQueryClient } from "@tanstack/react-query";
import { KeyRoundIcon } from "~/components/icons";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import { Card, CardAction, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Checkbox } from "~/components/ui/checkbox";
import { Skeleton } from "~/components/ui/skeleton";
import { getSessionEpoch } from "~/features/auth/session";
import {
  type GatewayOperation,
  type GatewayProvider,
  gatewayOperationQuery,
  modelGatewayKeys,
  operationInProgress,
  providerCapabilitiesQuery,
  providerOperationsQuery,
} from "~/features/model-gateway/api";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type KeyRotationCardProps = { tenant: string; provider: GatewayProvider };

export function KeyRotationCard({ tenant, provider }: KeyRotationCardProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const qc = useQueryClient();
  const caps = useQuery(providerCapabilitiesQuery(tenant, provider.id));
  const capability = caps.data?.items.find((c) => c.capability === "tokens.issue");
  const supported = capability?.status === "supported";
  const ops = useQuery(providerOperationsQuery(tenant, provider.id));
  const latest = ops.data?.items.find((o) => o.type === "rotate_inference_key");
  const [activeId, setActiveId] = useState<string | null>(null);
  const watchId = activeId ?? (latest && operationInProgress(latest.status) ? latest.id : null);
  const op = useQuery({ ...gatewayOperationQuery(tenant, watchId ?? ""), enabled: !!watchId });
  const current = (watchId ? op.data : undefined) ?? latest;
  const [confirming, setConfirming] = useState(false);
  const [confirmError, setConfirmError] = useState<unknown>(null);
  const savedDeleteOriginal = provider.rotation_delete_original_key ?? true;
  const [deleteOriginalKey, setDeleteOriginalKey] = useState(savedDeleteOriginal);

  const finished = op.data && !operationInProgress(op.data.status) ? op.data : null;
  useEffect(() => {
    if (!finished) return;
    void qc.invalidateQueries({
      queryKey: modelGatewayKeys.provider(tenant, provider.id),
      exact: true,
    });
    void qc.invalidateQueries({ queryKey: modelGatewayKeys.providers(tenant) });
    void qc.invalidateQueries({ queryKey: modelGatewayKeys.operations(tenant, provider.id) });
  }, [finished, qc, tenant, provider.id]);

  const rotate = useApiMutation({
    mutationFn: async (nextDeleteOriginal: boolean) => {
      const epoch = getSessionEpoch();
      if (nextDeleteOriginal !== savedDeleteOriginal) {
        const updated = await api.modelGateway.updateProvider({
          headers: { "X-OpenGent-Tenant": tenant },
          path: { provider: provider.id },
          body: { rotation_delete_original_key: nextDeleteOriginal },
        });
        if (getSessionEpoch() !== epoch) return null;
        qc.setQueryData(modelGatewayKeys.provider(tenant, provider.id), updated);
        void qc.invalidateQueries({ queryKey: modelGatewayKeys.providers(tenant) });
      }
      if (getSessionEpoch() !== epoch) return null;
      return api.modelGateway.rotateProviderInferenceKey({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { provider: provider.id },
      });
    },
    success: (o) =>
      o ? t("modelGateway:keyRotation.accepted", { name: provider.name }) : undefined,
    toastError: false,
    onSuccess: (o) => {
      if (!o) return;
      qc.setQueryData(modelGatewayKeys.operation(tenant, o.id), o);
      setActiveId(o.id);
      void qc.invalidateQueries({ queryKey: modelGatewayKeys.operations(tenant, provider.id) });
    },
  });
  const busy = rotate.isPending || (current ? operationInProgress(current.status) : false);

  return (
    <Card data-testid="key-rotation-card">
      <CardHeader>
        <CardTitle>{t("modelGateway:keyRotation.title")}</CardTitle>
        <CardAction>
          <Button
            variant="outline"
            size="sm"
            disabled={!supported || busy}
            aria-describedby={caps.isSuccess && !supported ? "key-rotation-unavailable" : undefined}
            onClick={() => {
              setDeleteOriginalKey(savedDeleteOriginal);
              setConfirmError(null);
              setConfirming(true);
            }}
          >
            <KeyRoundIcon data-icon="inline-start" />
            {t("modelGateway:keyRotation.rotate")}
          </Button>
        </CardAction>
      </CardHeader>
      <CardContent className="flex flex-col gap-3 text-sm">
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
              {(deleteOriginalKey
                ? (["create", "verify", "store", "revoke"] as const)
                : (["create", "verify", "store", "revoke", "keep"] as const)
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
            await rotate.mutateAsync(deleteOriginalKey);
          } catch (err) {
            setConfirmError(err);
            throw err;
          }
        }}
      >
        {supported ? (
          <div className="flex flex-col gap-1 rounded-md border bg-muted/20 p-3">
            <label
              htmlFor="rotation-delete-original-key"
              className="flex cursor-pointer items-center gap-2 text-xs font-medium"
            >
              <Checkbox
                id="rotation-delete-original-key"
                checked={deleteOriginalKey}
                onCheckedChange={(c) => setDeleteOriginalKey(Boolean(c))}
              />
              <span>{t("modelGateway:connectionOptions.deleteOriginalKey")}</span>
            </label>
            <p className="pl-6 text-xs text-muted-foreground">
              {t(
                deleteOriginalKey
                  ? "modelGateway:connectionOptions.deleteOriginalKeyOn"
                  : "modelGateway:connectionOptions.deleteOriginalKeyOff",
              )}
            </p>
          </div>
        ) : null}
      </ConfirmDialog>
    </Card>
  );
}

function OperationView({ operation: o }: { operation: GatewayOperation }) {
  const { t, i18n } = useTranslation("modelGateway");
  const { formatDateTime } = useTimeZoneFormats();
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
