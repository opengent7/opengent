import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import {
  ActivityIcon,
  LockIcon,
  PencilIcon,
  PlusIcon,
  SendIcon,
  Trash2Icon,
} from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { FormDialogFooter } from "~/components/FormDialogFooter";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardAction, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "~/components/ui/dialog";
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "~/components/ui/empty";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "~/components/ui/table";
import { sameOriginUrl } from "~/features/capabilities/components/mcpDialogTypes";
import { otlpExportersQuery, settingsKeys } from "~/features/settings/api";
import {
  type HeaderRow,
  HeadersEditorField,
  parseHeaderRows,
} from "~/features/settings/components/HeadersEditorField";
import { useEndpointProbe } from "~/features/settings/components/useEndpointProbe";
import { tenantQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";
import { useRowWindow } from "~/hooks/useRowWindow";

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

export function OtlpExportersCard({ tenant }: { tenant: string }) {
  const { t } = useTranslation(["settings", "common"]);
  const query = useQuery(otlpExportersQuery(tenant));
  const [editing, setEditing] = useState<OtlpExporter | "new" | null>(null);
  const [deleting, setDeleting] = useState<OtlpExporter | null>(null);

  const tenantHeaders = { "X-OpenGent-Tenant": tenant };

  const remove = useApiMutation({
    mutationFn: (exp: OtlpExporter) =>
      api.tenants.deleteOtlpExporter({ path: { exporter: exp.id }, headers: tenantHeaders }),
    invalidate: [settingsKeys.otlpExporters(tenant)],
    success: t("settings:otlp.deleted"),
    onSuccess: () => setDeleting(null),
  });

  const { testingIds, probe } = useEndpointProbe<OtlpExporter>({
    mutationFn: (exp) =>
      api.tenants.testOtlpExporter({ path: { exporter: exp.id }, headers: tenantHeaders }),
    okTitle: (exp, ms) => t("settings:otlp.testOk", { name: exp.name, ms }),
    failedTitle: (exp, reason) => t("settings:otlp.testFailed", { name: exp.name, reason }),
  });

  const items = query.data?.items ?? [];
  const {
    range: exporterRows,
    ref: exportersScroller,
    enabled: virtualizeExporters,
  } = useRowWindow<HTMLDivElement>(
    query.isPending || query.isError ? 0 : items.length,
    56,
    560,
    50,
  );
  const visibleExporters = items.slice(exporterRows.startIndex, exporterRows.endIndex);

  return (
    <>
      <Card>
        <CardHeader>
          <CardTitle>{t("settings:otlp.title")}</CardTitle>
          <CardAction>
            <Button size="sm" onClick={() => setEditing("new")}>
              <PlusIcon data-icon="inline-start" />
              {t("settings:otlp.create")}
            </Button>
          </CardAction>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          {query.isPending ? (
            <Skeleton className="h-32" />
          ) : query.isError ? (
            <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
          ) : items.length === 0 ? (
            <Empty>
              <EmptyHeader>
                <EmptyMedia variant="icon">
                  <ActivityIcon />
                </EmptyMedia>
                <EmptyTitle>{t("settings:otlp.empty")}</EmptyTitle>
                <EmptyDescription>{t("settings:otlp.emptyDescription")}</EmptyDescription>
              </EmptyHeader>
            </Empty>
          ) : (
            <div className="overflow-x-auto">
              <Table
                containerRef={exportersScroller}
                containerClassName={
                  virtualizeExporters ? "max-h-[560px] overflow-y-auto" : undefined
                }
              >
                <TableHeader
                  className={virtualizeExporters ? "sticky top-0 z-10 bg-muted" : undefined}
                >
                  <TableRow>
                    <TableHead>{t("settings:otlp.name")}</TableHead>
                    <TableHead>{t("settings:otlp.endpoint")}</TableHead>
                    <TableHead>{t("settings:otlp.signals")}</TableHead>
                    <TableHead className="w-36 text-right">{t("common:table.actions")}</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {exporterRows.topSpacer > 0 ? (
                    <tr aria-hidden="true" data-slot="table-spacer">
                      <td
                        colSpan={4}
                        style={{ height: exporterRows.topSpacer, padding: 0, border: 0 }}
                      />
                    </tr>
                  ) : null}
                  {visibleExporters.map((exp) => (
                    <TableRow key={exp.id} style={virtualizeExporters ? { height: 56 } : undefined}>
                      <TableCell>
                        <div className="flex items-center gap-2">
                          <span className="font-medium">{exp.name}</span>
                          <Badge variant={exp.enabled ? "secondary" : "outline"}>
                            {exp.enabled
                              ? t("settings:alerts.enabled")
                              : t("settings:alerts.disabled")}
                          </Badge>
                        </div>
                      </TableCell>
                      <TableCell className="max-w-64">
                        <div className="truncate font-mono text-xs text-muted-foreground">
                          {exp.endpoint}
                        </div>
                        {exp.header_names.length > 0 ? (
                          <div className="mt-1 flex flex-wrap gap-1">
                            {exp.header_names.map((h) => (
                              <Badge key={h} variant="outline" className="font-mono text-xs">
                                {h}
                              </Badge>
                            ))}
                          </div>
                        ) : null}
                      </TableCell>
                      <TableCell>
                        <div className="flex flex-wrap gap-1">
                          {exp.export_traces ? (
                            <Badge variant="outline" className="text-xs">
                              {t("settings:otlp.tracesBadge")}
                            </Badge>
                          ) : null}
                          {exp.export_metrics ? (
                            <Badge variant="outline" className="text-xs">
                              {t("settings:otlp.metricsBadge")}
                            </Badge>
                          ) : null}
                          {exp.include_bodies ? (
                            <Badge variant="secondary" className="text-xs">
                              {t("settings:otlp.bodiesBadge")}
                            </Badge>
                          ) : null}
                        </div>
                      </TableCell>
                      <TableCell className="text-right">
                        <div className="inline-flex items-center gap-1">
                          <Button
                            size="icon-sm"
                            variant="ghost"
                            aria-label={t("settings:otlp.test")}
                            disabled={testingIds.has(exp.id)}
                            onClick={() => probe.mutate(exp)}
                          >
                            {testingIds.has(exp.id) ? (
                              <Spinner />
                            ) : (
                              <SendIcon className="size-3.5" />
                            )}
                          </Button>
                          <Button
                            size="icon-sm"
                            variant="ghost"
                            aria-label={t("common:actions.edit")}
                            onClick={() => setEditing(exp)}
                          >
                            <PencilIcon className="size-3.5" />
                          </Button>
                          <Button
                            size="icon-sm"
                            variant="ghost"
                            aria-label={t("common:actions.delete")}
                            onClick={() => setDeleting(exp)}
                          >
                            <Trash2Icon className="size-3.5 text-destructive" />
                          </Button>
                        </div>
                      </TableCell>
                    </TableRow>
                  ))}
                  {exporterRows.bottomSpacer > 0 ? (
                    <tr aria-hidden="true" data-slot="table-spacer">
                      <td
                        colSpan={4}
                        style={{ height: exporterRows.bottomSpacer, padding: 0, border: 0 }}
                      />
                    </tr>
                  ) : null}
                </TableBody>
              </Table>
            </div>
          )}
        </CardContent>
      </Card>

      {editing ? (
        <OtlpExporterDialog
          tenant={tenant}
          initial={editing === "new" ? null : editing}
          onClose={() => setEditing(null)}
        />
      ) : null}

      <ConfirmDialog
        open={deleting !== null}
        onOpenChange={(o) => !o && setDeleting(null)}
        title={t("settings:otlp.deleteTitle")}
        description={t("settings:otlp.deleteDescription", { name: deleting?.name ?? "" })}
        confirmLabel={t("common:actions.delete")}
        destructive
        onConfirm={async () => {
          if (deleting) await remove.mutateAsync(deleting);
        }}
      />
    </>
  );
}

function OtlpExporterDialog({
  tenant,
  initial,
  onClose,
}: {
  tenant: string;
  initial: OtlpExporter | null;
  onClose: () => void;
}) {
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
                    disabled={!platformOtlpBodiesAllowed && !includeBodies}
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
