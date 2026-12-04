import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { TriangleAlertIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { egressTranslationQuery, machineKeys, tenantHeaders } from "~/features/machines/api";
import { useApiMutation } from "~/hooks/useApiMutation";

export type EgressMode = components["schemas"]["SandboxEgressMode"];
type EgressTranslation = components["schemas"]["EgressTranslation"];

type EgressModeEditorProps = {
  tenant: string;
  targetId: string;
  current: EgressMode;
  modes: EgressMode[];
  pending: number;
};

/**
 * 沙箱目标的出站方式（M7-6）：tunnel 经实例隧道交给平台判定；platform 把出站规则翻译为沙箱平台的原生策略直连。只对支持的
 * 驱动可选；选择 platform 时展示翻译结果与损失，需要确认后才能保存。
 */
export function EgressModeEditor({
  tenant,
  targetId,
  current,
  modes,
  pending,
}: EgressModeEditorProps) {
  const { t } = useTranslation(["machines", "common"]);
  const [mode, setMode] = useState<EgressMode>(current);
  const [acknowledged, setAcknowledged] = useState(false);
  const supported = modes.includes("platform");
  const preview = useQuery({
    ...egressTranslationQuery(tenant, targetId),
    enabled: mode === "platform",
  });
  const save = useApiMutation({
    mutationFn: () =>
      api.targets.update({
        path: { target: targetId },
        headers: tenantHeaders(tenant),
        body:
          mode === "platform"
            ? { egress_mode: mode, acknowledge_egress_losses: acknowledged }
            : { egress_mode: mode },
      }),
    invalidate: [machineKeys.targets(tenant)],
    success: t("machines:sandbox.egressMode.saved"),
  });
  const blocked = mode === "platform" && (!acknowledged || !preview.data || !!preview.data.error);
  return (
    <div className="flex flex-col gap-2">
      <Field>
        <div className="flex items-center gap-1.5">
          <FieldLabel>{t("machines:sandbox.egressMode.label")}</FieldLabel>
          <HelpTip content={t(`machines:sandbox.egressMode.help.${mode}`)} />
        </div>
        <ToggleGroup
          variant="outline"
          size="sm"
          aria-label={t("machines:sandbox.egressMode.label")}
          value={[mode]}
          disabled={save.isPending}
          onValueChange={(v) => {
            if (v[0] === "tunnel" || v[0] === "platform") {
              setMode(v[0]);
              setAcknowledged(false);
            }
          }}
        >
          <ToggleGroupItem value="tunnel">
            {t("machines:sandbox.egressMode.modes.tunnel")}
          </ToggleGroupItem>
          <ToggleGroupItem value="platform" disabled={!supported && current !== "platform"}>
            {t("machines:sandbox.egressMode.modes.platform")}
          </ToggleGroupItem>
        </ToggleGroup>
        {supported ? null : (
          <FieldDescription>{t("machines:sandbox.egressMode.unsupported")}</FieldDescription>
        )}
      </Field>
      {pending > 0 ? (
        <p className="text-xs text-destructive tabular-nums">
          {t("machines:sandbox.egressMode.pending", { count: pending })}
        </p>
      ) : null}
      {mode === "platform" ? (
        <EgressTranslationPreview
          loading={preview.isPending}
          error={preview.error}
          data={preview.data}
          onRetry={() => void preview.refetch()}
        />
      ) : null}
      {mode !== current ? (
        <div className="flex flex-col gap-2">
          <p className="text-xs text-muted-foreground">
            {t(`machines:sandbox.egressMode.effect.${mode}`)}
          </p>
          {mode === "platform" ? (
            <Field orientation="horizontal">
              <Checkbox
                id={`egress-ack-${targetId}`}
                checked={acknowledged}
                onCheckedChange={(c) => setAcknowledged(c === true)}
              />
              <FieldLabel htmlFor={`egress-ack-${targetId}`} className="font-normal">
                {t("machines:sandbox.egressMode.acknowledge")}
              </FieldLabel>
            </Field>
          ) : null}
          <div>
            <Button size="sm" disabled={save.isPending || blocked} onClick={() => save.mutate()}>
              {save.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("common:actions.save")}
            </Button>
          </div>
        </div>
      ) : null}
    </div>
  );
}

type EgressTranslationPreviewProps = {
  loading: boolean;
  error: unknown;
  data: EgressTranslation | undefined;
  onRetry: () => void;
};

/** 翻译预览的三态：加载（Skeleton）、错误（可重试）、结果（放行数量、整体错误与逐类损失）。 */
export function EgressTranslationPreview({
  loading,
  error,
  data,
  onRetry,
}: EgressTranslationPreviewProps) {
  const { t } = useTranslation(["machines", "common"]);
  if (loading) {
    return (
      <div className="flex flex-col gap-2" data-testid="egress-translation-loading">
        <Skeleton className="h-4 w-1/2" />
        <Skeleton className="h-16 w-full" />
      </div>
    );
  }
  if (error || !data) {
    return (
      <div className="flex flex-col gap-2">
        <ErrorAlert error={error} title={t("machines:sandbox.egressMode.previewFailed")} />
        <div>
          <Button size="sm" variant="outline" onClick={onRetry}>
            {t("common:actions.retry")}
          </Button>
        </div>
      </div>
    );
  }
  if (!data.supported) {
    return (
      <p className="text-xs text-muted-foreground">
        {t("machines:sandbox.egressMode.unsupported")}
      </p>
    );
  }
  return (
    <div className="flex flex-col gap-2" data-testid="egress-translation">
      <p className="text-xs font-medium">{t("machines:sandbox.egressMode.previewTitle")}</p>
      <p className="text-xs text-muted-foreground tabular-nums">
        {t("machines:sandbox.egressMode.summary", {
          domains: data.allow_domains.length,
          platform: data.platform_addresses.length,
        })}
      </p>
      {data.error ? (
        <Alert variant="destructive">
          <TriangleAlertIcon />
          <AlertTitle>{t(`machines:sandbox.egressMode.errors.${data.error}.title`)}</AlertTitle>
          <AlertDescription>
            {t(`machines:sandbox.egressMode.errors.${data.error}.description`, {
              max: data.max_rules,
            })}
          </AlertDescription>
        </Alert>
      ) : null}
      <Alert>
        <TriangleAlertIcon />
        <AlertTitle>{t("machines:sandbox.egressMode.noBlockRecords.title")}</AlertTitle>
        <AlertDescription>
          {t("machines:sandbox.egressMode.noBlockRecords.description")}
        </AlertDescription>
      </Alert>
      {data.losses.length === 0 ? (
        <p className="text-xs text-muted-foreground">{t("machines:sandbox.egressMode.noLosses")}</p>
      ) : (
        <ul
          className="flex flex-col divide-y border-y text-xs"
          aria-label={t("machines:sandbox.egressMode.lossesLabel")}
        >
          {data.losses.map((l) => (
            <li key={l.code} className="flex flex-col gap-1 px-3 py-2">
              <div className="flex items-center justify-between gap-2">
                <span className="font-medium">
                  {t(`machines:sandbox.egressMode.losses.${l.code}`)}
                </span>
                <Badge variant={l.dropped ? "destructive" : "secondary"}>
                  {l.dropped
                    ? t("machines:sandbox.egressMode.dropped")
                    : t("machines:sandbox.egressMode.narrowed")}
                </Badge>
              </div>
              {l.rules.length > 0 ? (
                <p className="font-mono break-all text-muted-foreground">{l.rules.join(", ")}</p>
              ) : null}
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}
