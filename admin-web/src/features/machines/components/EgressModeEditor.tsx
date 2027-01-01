import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { TriangleAlertIcon } from "~/components/icons";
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
import { SandboxStaleRevisionAlert } from "~/features/machines/components/SandboxTargetSettingsEditor";
import {
  isStaleSandboxRevision,
  type SandboxRevision,
} from "~/features/machines/sandboxCapabilities";
import { useApiMutation } from "~/hooks/useApiMutation";

export type EgressMode = components["schemas"]["SandboxEgressMode"];
type EgressTranslation = components["schemas"]["EgressTranslation"];

type EgressModeFieldsProps = {
  targetId: string;
  current: EgressMode;
  mode: EgressMode;
  modes: EgressMode[];
  pending: number;
  acknowledged: boolean;
  disabled?: boolean;
  preview: {
    isPending: boolean;
    error: unknown;
    data: EgressTranslation | undefined;
    refetch: () => Promise<unknown>;
  };
  onModeChange: (next: EgressMode) => void;
  onAcknowledgedChange: (acknowledged: boolean) => void;
};

export function EgressModeFields({
  targetId,
  current,
  mode,
  modes,
  pending,
  acknowledged,
  disabled = false,
  preview,
  onModeChange,
  onAcknowledgedChange,
}: EgressModeFieldsProps) {
  const { t } = useTranslation("machines");
  const supported = modes.includes("platform");
  return (
    <div className="flex flex-col gap-2">
      <Field>
        <div className="flex items-center gap-1.5">
          <FieldLabel>{t("sandbox.egressMode.label")}</FieldLabel>
          <HelpTip content={t(`sandbox.egressMode.help.${mode}`)} />
        </div>
        <ToggleGroup
          variant="outline"
          size="sm"
          aria-label={t("sandbox.egressMode.label")}
          value={[mode]}
          disabled={disabled}
          onValueChange={(v) => {
            if (v[0] === "tunnel" || v[0] === "platform") {
              onModeChange(v[0]);
            }
          }}
        >
          <ToggleGroupItem value="tunnel">{t("sandbox.egressMode.modes.tunnel")}</ToggleGroupItem>
          <ToggleGroupItem value="platform" disabled={!supported && current !== "platform"}>
            {t("sandbox.egressMode.modes.platform")}
          </ToggleGroupItem>
        </ToggleGroup>
        {supported ? null : (
          <FieldDescription>{t("sandbox.egressMode.unsupported")}</FieldDescription>
        )}
      </Field>
      {pending > 0 ? (
        <p className="text-xs text-destructive tabular-nums">
          {t("sandbox.egressMode.pending", { count: pending })}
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
      {mode !== current && mode === "platform" ? (
        <Field orientation="horizontal">
          <Checkbox
            id={`egress-ack-${targetId}`}
            checked={acknowledged}
            disabled={disabled}
            onCheckedChange={(c) => onAcknowledgedChange(c === true)}
          />
          <FieldLabel htmlFor={`egress-ack-${targetId}`} className="font-normal">
            {t("sandbox.egressMode.acknowledge")}
          </FieldLabel>
        </Field>
      ) : null}
    </div>
  );
}

type EgressModeEditorProps = {
  tenant: string;
  revision?: SandboxRevision;
  targetId: string;
  current: EgressMode;
  modes: EgressMode[];
  pending: number;
};

export function EgressModeEditor({
  tenant,
  targetId,
  revision,
  current,
  modes,
  pending,
}: EgressModeEditorProps) {
  const { t } = useTranslation(["machines", "common"]);
  const queryClient = useQueryClient();
  const [mode, setMode] = useState<EgressMode>(current);
  const [acknowledged, setAcknowledged] = useState(false);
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
            ? { ...revision, egress_mode: mode, acknowledge_egress_losses: acknowledged }
            : { ...revision, egress_mode: mode },
      }),
    invalidate: [machineKeys.target(tenant, targetId), machineKeys.targetLists(tenant)],
    success: t("machines:sandbox.egressMode.saved"),
    toastError: false,
  });
  const blocked = mode === "platform" && (!acknowledged || !preview.data || !!preview.data.error);
  const reloadTarget = () => {
    save.reset();
    void queryClient.invalidateQueries({ queryKey: machineKeys.target(tenant, targetId) });
  };
  return (
    <div className="flex flex-col gap-2">
      {isStaleSandboxRevision(save.error) ? (
        <SandboxStaleRevisionAlert error={save.error} onReload={reloadTarget} />
      ) : save.error ? (
        <ErrorAlert error={save.error} />
      ) : null}
      <EgressModeFields
        targetId={targetId}
        current={current}
        mode={mode}
        modes={modes}
        pending={pending}
        acknowledged={acknowledged}
        disabled={save.isPending}
        preview={preview}
        onModeChange={(next) => {
          setMode(next);
          setAcknowledged(false);
        }}
        onAcknowledgedChange={setAcknowledged}
      />
      {mode !== current ? (
        <div className="flex flex-col gap-2">
          <p className="text-xs text-muted-foreground">
            {t(`machines:sandbox.egressMode.effect.${mode}`)}
          </p>
          <div>
            <Button
              size="sm"
              disabled={save.isPending || blocked || isStaleSandboxRevision(save.error)}
              onClick={() => save.mutate()}
            >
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

function EgressTranslationPreview({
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
