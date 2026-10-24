import { useQuery } from "@tanstack/react-query";
import { CircleCheckIcon, CircleXIcon, PlusIcon, RefreshCwIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { toast } from "~/components/ui/toast";
import {
  type GatewayProvider,
  modelGatewayKeys,
  modelSyncQuery,
  type SyncResult,
  type UpstreamModel,
} from "~/features/model-gateway/api";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { useApiMutation } from "~/hooks/useApiMutation";
import { formatDateTime, formatNumber } from "~/lib/format";

type ModelSyncCardProps = {
  tenant: string;
  provider: GatewayProvider;
  /** 把"上游有、目录没有"的模型带入"添加模型"对话框（仍需管理员确认保存）。 */
  onAdd: (model: UpstreamModel) => void;
};

/**
 * 模型同步（产品决策 2026-10-23）：上次同步的时间与结果、"立即同步"，以及上游有、目录中没有的模型。同步从不新增目录条目，
 * 列表中的模型由管理员逐个确认添加；开启"上游下线自动停用"时，上游已没有的模型对应的条目会被停用（目录中显示原因）。
 */
export function ModelSyncCard({ tenant, provider, onAdd }: ModelSyncCardProps) {
  const { t, i18n } = useTranslation(["modelGateway", "common"]);
  const query = useQuery(modelSyncQuery(tenant, provider.id));
  // 同步结果的文案：成功、Gateway 不可达，其余与连接测试的失败分类相同。
  const resultText = (result: SyncResult) => {
    if (result === "ok") return t("modelGateway:modelSync.resultOk");
    if (result === "gateway_unavailable") return t("modelGateway:modelSync.gatewayUnavailable");
    return t(`modelGateway:connectionTest.classes.${result}`);
  };
  const sync = useApiMutation({
    mutationFn: () => api.modelGateway.syncProviderModels({ path: { provider: provider.id } }),
    invalidate: [
      modelGatewayKeys.provider(tenant, provider.id),
      modelGatewayKeys.providers(tenant),
      modelGatewayKeys.models(tenant, provider.id),
    ],
    error: (err) => gatewayErrorMessage(err, "modelSync"),
    onSuccess: (r) => {
      const ok = r.result === "ok";
      const disabled = r.disabled_entries?.length ?? 0;
      toast.add({
        type: ok ? "success" : "error",
        title: t(ok ? "modelGateway:modelSync.synced" : "modelGateway:modelSync.syncFailed", {
          name: provider.name,
        }),
        description: ok
          ? [
              t("modelGateway:modelSync.summary", {
                addable: r.addable.length,
                disabled,
              }),
              r.auto_disable_skipped
                ? t(`modelGateway:modelSync.skipped.${r.auto_disable_skipped}`)
                : "",
            ]
              .filter(Boolean)
              .join(" ")
          : resultText(r.result ?? "internal"),
      });
    },
  });

  const s = query.data;
  return (
    <Card>
      <CardHeader className="flex flex-row flex-wrap items-start justify-between gap-3">
        <div className="flex flex-col gap-1.5">
          <CardTitle>{t("modelGateway:modelSync.title")}</CardTitle>
          <CardDescription>
            {t(
              provider.model_sync === "on"
                ? "modelGateway:modelSync.periodicOn"
                : "modelGateway:modelSync.periodicOff",
            )}
            {t("modelGateway:listSeparator")}
            {t(
              provider.auto_disable_missing
                ? "modelGateway:modelSync.autoDisableOn"
                : "modelGateway:modelSync.autoDisableOff",
            )}
            {provider.auto_disable_missing && provider.disable_on_empty_list
              ? t("modelGateway:listSeparator") + t("modelGateway:modelSync.disableOnEmptyOn")
              : null}
            {provider.auto_disable_missing && provider.notify_email
              ? t("modelGateway:listSeparator") + t("modelGateway:modelSync.notifyEmailOn")
              : null}
          </CardDescription>
        </div>
        <Button variant="outline" size="sm" disabled={sync.isPending} onClick={() => sync.mutate()}>
          {sync.isPending ? (
            <Spinner data-icon="inline-start" />
          ) : (
            <RefreshCwIcon data-icon="inline-start" />
          )}
          {t("modelGateway:modelSync.syncNow")}
        </Button>
      </CardHeader>
      <CardContent className="flex flex-col gap-4 text-sm">
        {query.isPending ? (
          <div className="flex flex-col gap-2" aria-busy="true">
            <Skeleton className="h-5 w-64" />
            <Skeleton className="h-16" />
          </div>
        ) : query.isError ? (
          <ErrorAlert error={query.error} />
        ) : s ? (
          <>
            <div
              className="flex flex-wrap items-center gap-2"
              role="status"
              data-testid="model-sync-last"
            >
              <span className="text-muted-foreground">{t("modelGateway:modelSync.lastSync")}</span>
              {s.last_synced_at && s.result ? (
                <>
                  {s.result === "ok" ? (
                    <CircleCheckIcon className="size-3.5 text-success-foreground" aria-hidden />
                  ) : (
                    <CircleXIcon className="size-3.5 text-destructive" aria-hidden />
                  )}
                  <span className={s.result === "ok" ? undefined : "text-destructive"}>
                    {resultText(s.result)}
                  </span>
                  <span className="text-muted-foreground">{formatDateTime(s.last_synced_at)}</span>
                </>
              ) : (
                <span>{t("modelGateway:modelSync.never")}</span>
              )}
            </div>
            <div className="flex flex-col gap-2">
              <div className="flex flex-col gap-0.5">
                <span className="font-medium">{t("modelGateway:modelSync.addableTitle")}</span>
                <span className="text-xs text-muted-foreground">
                  {s.models_checked_at
                    ? t("modelGateway:modelSync.addableHelp", {
                        time: formatDateTime(s.models_checked_at),
                      })
                    : t("modelGateway:modelSync.addableNever")}
                </span>
              </div>
              {s.truncated ? (
                <span className="text-xs text-muted-foreground">
                  {t("modelGateway:modelSync.truncated")}
                </span>
              ) : null}
              {s.models_checked_at && s.addable.length === 0 ? (
                <span className="text-muted-foreground">
                  {t("modelGateway:modelSync.addableEmpty")}
                </span>
              ) : null}
              {s.addable.length > 0 ? (
                <ul
                  className="flex max-h-64 flex-col divide-y overflow-y-auto rounded-md border"
                  aria-label={t("modelGateway:modelSync.addableTitle")}
                >
                  {s.addable.map((m) => (
                    <li key={m.id} className="flex items-center justify-between gap-3 px-3 py-1.5">
                      <div className="flex min-w-0 flex-col">
                        <span className="truncate font-mono">{m.id}</span>
                        {m.display_name || m.context_tokens ? (
                          <span className="truncate text-xs text-muted-foreground">
                            {[
                              m.display_name,
                              m.context_tokens
                                ? t("modelGateway:upstreamModels.context", {
                                    tokens: formatNumber(m.context_tokens, i18n.language),
                                  })
                                : "",
                            ]
                              .filter(Boolean)
                              .join(" · ")}
                          </span>
                        ) : null}
                      </div>
                      <Button
                        variant="ghost"
                        size="sm"
                        aria-label={t("modelGateway:modelSync.addModel", { model: m.id })}
                        onClick={() => onAdd(m)}
                      >
                        <PlusIcon data-icon="inline-start" />
                        {t("modelGateway:modelSync.add")}
                      </Button>
                    </li>
                  ))}
                </ul>
              ) : null}
            </div>
          </>
        ) : null}
      </CardContent>
    </Card>
  );
}
