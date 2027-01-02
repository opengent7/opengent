import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { LockIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { FormDialogFooter } from "~/components/FormDialogFooter";
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "~/components/ui/dialog";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Switch } from "~/components/ui/switch";
import { sameOriginUrl } from "~/features/capabilities/components/mcpDialogTypes";
import { settingsKeys } from "~/features/settings/api";
import {
  type HeaderRow,
  HeadersEditorField,
  parseHeaderRows,
} from "~/features/settings/components/HeadersEditorField";
import { tenantQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type OtlpExporter = components["schemas"]["TenantOtlpExporter"];

function isValidOtlpEndpoint(raw: string): boolean {
  const s = raw.replace(/\/+$/, "");
  if (!s || s.length > 512 || /\s/.test(s) || s.includes("#") || s.includes("?")) return false;
  try {
    const u = new URL(s);
    return (
      u.protocol === "https:" &&
      u.host !== "" &&
      !u.username &&
      !u.password &&
      u.search === "" &&
      u.hash === ""
    );
  } catch {
    return false;
  }
}

export type OtlpExporterDialogProps = {
  tenant: string;
  initial: OtlpExporter | null;
  onClose: () => void;
};

export function OtlpExporterDialog({ tenant, initial, onClose }: OtlpExporterDialogProps) {
  const { t } = useTranslation(["settings", "common"]);
  const tenantInfo = useQuery(tenantQuery(tenant));
  const d129Gates = tenantInfo.data?.security_policy.platform_model_gateway_d129;
  const platformOtlpBodiesAllowed = Boolean(
    d129Gates?.allow_otlp_body_export && d129Gates?.allow_body_capture,
  );
  const tenantBodyCaptureOn = Boolean(tenantInfo.data?.security_policy.model_gateway_body_capture);
  const [name, setName] = useState(initial?.name ?? "");
  const [endpoint, setEndpoint] = useState(initial?.endpoint ?? "");
  const [headerRows, setHeaderRows] = useState<HeaderRow[]>([]);
  const [clearHeaders, setClearHeaders] = useState(false);
  const [enabled, setEnabled] = useState(initial?.enabled ?? true);
  const [exportTraces, setExportTraces] = useState(initial?.export_traces ?? true);
  const [exportMetrics, setExportMetrics] = useState(initial?.export_metrics ?? true);
  const [includeBodies, setIncludeBodies] = useState(initial?.include_bodies ?? false);
  const [error, setError] = useState<unknown>(null);

  const endpointTrimmed = endpoint.trim();
  const endpointValid = isValidOtlpEndpoint(endpointTrimmed);
  const endpointInvalid = endpointTrimmed !== "" && !endpointValid;
  const originChanged =
    Boolean(initial) && endpointValid && !sameOriginUrl(initial!.endpoint, endpointTrimmed);
  const parsedHeaders =
    !originChanged && clearHeaders
      ? { headers: {}, invalidLines: [] as number[], tooMany: false }
      : parseHeaderRows(headerRows);
  const hasInvalidHeaderLines = parsedHeaders.invalidLines.length > 0 || parsedHeaders.tooMany;
  const nameTrimmed = name.trim();
  const nameValid =
    nameTrimmed.length > 0 && Array.from(nameTrimmed).length <= 80 && !/[\r\n\0]/.test(nameTrimmed);
  const signalsValid = exportTraces || exportMetrics;
  const valid = nameValid && endpointValid && signalsValid && !hasInvalidHeaderLines;

  const save = useApiMutation({
    mutationFn: () => {
      const headersPayload =
        !originChanged && clearHeaders
          ? {}
          : parsedHeaders.headers !== undefined
            ? parsedHeaders.headers
            : originChanged && (initial?.header_names.length ?? 0) > 0
              ? {}
              : undefined;
      const tenantHeaders = { "X-OpenGent-Tenant": tenant };
      if (initial) {
        return api.tenants.updateOtlpExporter({
          path: { exporter: initial.id },
          headers: tenantHeaders,
          body: {
            name: name.trim(),
            endpoint: endpoint.trim(),
            enabled,
            export_traces: exportTraces,
            export_metrics: exportMetrics,
            include_bodies: includeBodies,
            ...(headersPayload !== undefined ? { headers: headersPayload } : {}),
          },
        });
      }
      return api.tenants.createOtlpExporter({
        headers: tenantHeaders,
        body: {
          name: name.trim(),
          endpoint: endpoint.trim(),
          enabled,
          export_traces: exportTraces,
          export_metrics: exportMetrics,
          include_bodies: includeBodies,
          ...(parsedHeaders.headers ? { headers: parsedHeaders.headers } : {}),
        },
      });
    },
    invalidate: [settingsKeys.otlpExporters(tenant)],
    success: initial ? t("settings:otlp.updated") : t("settings:otlp.created"),
    toastError: false,
    onSuccess: onClose,
  });

  const hasHeaderEdits = headerRows.some((r) => r.key.trim() !== "" || r.value.trim() !== "");
  const dirty =
    name !== (initial?.name ?? "") ||
    endpoint !== (initial?.endpoint ?? "") ||
    hasHeaderEdits ||
    clearHeaders ||
    enabled !== (initial?.enabled ?? true) ||
    exportTraces !== (initial?.export_traces ?? true) ||
    exportMetrics !== (initial?.export_metrics ?? true) ||
    includeBodies !== (initial?.include_bodies ?? false);
  const guard = useDirtyGuard({ dirty, blocked: save.isPending, onClose });

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>
            {initial ? t("settings:otlp.edit", { name: initial.name }) : t("settings:otlp.create")}
          </DialogTitle>
        </DialogHeader>
        <div className="max-h-[65vh] overflow-y-auto pr-1">
          <FieldGroup>
            {error ? <ErrorAlert error={error} /> : null}
            <Field data-invalid={name !== "" && !nameValid}>
              <FieldLabel htmlFor="otlp-name">{t("settings:otlp.name")}</FieldLabel>
              <Input
                id="otlp-name"
                maxLength={80}
                aria-invalid={name !== "" && !nameValid}
                value={name}
                onChange={(e) => setName(e.target.value)}
              />
            </Field>
            <Field data-invalid={endpointInvalid}>
              <FieldLabel htmlFor="otlp-endpoint">{t("settings:otlp.endpoint")}</FieldLabel>
              <Input
                id="otlp-endpoint"
                className="font-mono"
                placeholder="https://otlp-gateway.example.com/otlp"
                aria-invalid={endpointInvalid}
                value={endpoint}
                onChange={(e) => setEndpoint(e.target.value)}
              />
              {endpointInvalid ? (
                <FieldError>{t("settings:otlp.endpointInvalid")}</FieldError>
              ) : (
                <FieldDescription>{t("settings:otlp.endpointHelp")}</FieldDescription>
              )}
            </Field>
            <HeadersEditorField
              id="otlp-headers"
              label={t("settings:otlp.headers")}
              existingNames={initial?.header_names ?? []}
              originChanged={originChanged}
              rows={headerRows}
              onRowsChange={setHeaderRows}
              clearHeaders={clearHeaders}
              onClearHeadersChange={setClearHeaders}
              parsed={parsedHeaders}
              invalidMessage={t("settings:otlp.headersInvalidStructured")}
              helpMessage={t("settings:otlp.headersHelp")}
              tooManyMessage={t("settings:alerts.headersTooMany")}
            />
            <div className="flex flex-col gap-2">
              <Field
                orientation="horizontal"
                className="items-center justify-between rounded-md border p-3"
              >
                <FieldLabel htmlFor="otlp-traces">{t("settings:otlp.exportTraces")}</FieldLabel>
                <Switch id="otlp-traces" checked={exportTraces} onCheckedChange={setExportTraces} />
              </Field>
              <Field
                orientation="horizontal"
                className="items-center justify-between rounded-md border p-3"
              >
                <FieldLabel htmlFor="otlp-metrics">{t("settings:otlp.exportMetrics")}</FieldLabel>
                <Switch
                  id="otlp-metrics"
                  checked={exportMetrics}
                  onCheckedChange={setExportMetrics}
                />
              </Field>
              {!signalsValid ? <FieldError>{t("settings:otlp.signalsRequired")}</FieldError> : null}
            </div>
            {platformOtlpBodiesAllowed || includeBodies ? (
              <Field className="rounded-md border p-3">
                <div className="flex items-center justify-between gap-3">
                  <FieldLabel htmlFor="otlp-bodies">{t("settings:otlp.includeBodies")}</FieldLabel>
                  <Switch
                    id="otlp-bodies"
                    checked={includeBodies}
                    onCheckedChange={setIncludeBodies}
                  />
                </div>
                <FieldDescription>
                  {!platformOtlpBodiesAllowed
                    ? t("settings:otlp.includeBodiesPlatformOff")
                    : !tenantBodyCaptureOn
                      ? t("settings:otlp.includeBodiesTenantOff")
                      : t("settings:otlp.includeBodiesHelp")}
                </FieldDescription>
              </Field>
            ) : (
              <p
                data-testid="otlp-bodies-locked-note"
                className="flex items-start gap-2 rounded-md bg-muted/30 p-3 text-xs text-muted-foreground"
              >
                <LockIcon className="mt-0.5 size-3.5 shrink-0" />
                <span>{t("settings:otlp.includeBodiesPlatformOff")}</span>
              </p>
            )}
            <Field
              orientation="horizontal"
              className="items-center justify-between rounded-md border p-3"
            >
              <FieldLabel htmlFor="otlp-enabled">{t("settings:alerts.enabled")}</FieldLabel>
              <Switch id="otlp-enabled" checked={enabled} onCheckedChange={setEnabled} />
            </Field>
          </FieldGroup>
        </div>
        <FormDialogFooter
          cancelLabel={t("common:actions.cancel")}
          submitLabel={t("common:actions.save")}
          onCancel={guard.requestClose}
          onSubmit={() => {
            setError(null);
            save.mutate(undefined, { onError: setError });
          }}
          disabled={!valid}
          saving={save.isPending}
        />
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
