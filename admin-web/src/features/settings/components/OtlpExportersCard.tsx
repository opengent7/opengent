import type { components } from "@opengent/sdk";
import { useMutation, useQuery } from "@tanstack/react-query";
import { ActivityIcon, PencilIcon, PlusIcon, SendIcon, Trash2Icon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { errorMessage } from "~/api/errors";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardAction,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Checkbox } from "~/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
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
import { Textarea } from "~/components/ui/textarea";
import { toast } from "~/components/ui/toast";
import { sameOriginUrl } from "~/features/capabilities/components/mcpDialogTypes";
import { isForbiddenMcpHeader } from "~/features/capabilities/secretFilter";
import { otlpExportersQuery, settingsKeys } from "~/features/settings/api";
import { tenantQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type OtlpExporter = components["schemas"]["TenantOtlpExporter"];

const HEADER_NAME_RE = /^[A-Za-z0-9-]{1,128}$/;
// oxlint-disable-next-line no-control-regex -- 与后端 controlCharPattern 一致，拒绝控制字符。
const CONTROL_RE = /[\x00-\x1f\x7f]/;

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

function parseHeadersInput(raw: string): {
  headers: Record<string, string> | undefined;
  invalidLines: number[];
  tooMany: boolean;
} {
  const lines = raw.split("\n");
  const out: Record<string, string> = {};
  const invalidLines: number[] = [];
  for (let i = 0; i < lines.length; i++) {
    const trimmed = lines[i]?.trim() ?? "";
    if (!trimmed) continue;
    const idx = trimmed.indexOf(":");
    if (idx <= 0) {
      invalidLines.push(i + 1);
      continue;
    }
    const k = trimmed.slice(0, idx).trim();
    const v = trimmed.slice(idx + 1).trim();
    if (
      !HEADER_NAME_RE.test(k) ||
      isForbiddenMcpHeader(k) ||
      !v ||
      v.length > 1024 ||
      CONTROL_RE.test(v)
    ) {
      invalidLines.push(i + 1);
      continue;
    }
    out[k] = v;
  }
  const count = Object.keys(out).length;
  return {
    headers: count > 0 ? out : undefined,
    invalidLines,
    tooMany: count > 10,
  };
}

export function OtlpExportersCard({ tenant }: { tenant: string }) {
  const { t } = useTranslation(["settings", "common"]);
  const query = useQuery(otlpExportersQuery(tenant));
  const [editing, setEditing] = useState<OtlpExporter | "new" | null>(null);
  const [deleting, setDeleting] = useState<OtlpExporter | null>(null);
  const [testingIds, setTestingIds] = useState<Set<string>>(() => new Set());

  const tenantHeaders = { "X-OpenGent-Tenant": tenant };

  const remove = useApiMutation({
    mutationFn: (exp: OtlpExporter) =>
      api.tenants.deleteOtlpExporter({ path: { exporter: exp.id }, headers: tenantHeaders }),
    invalidate: [settingsKeys.otlpExporters(tenant)],
    success: t("settings:otlp.deleted"),
    onSuccess: () => setDeleting(null),
  });

  const probe = useMutation({
    mutationFn: (exp: OtlpExporter) =>
      api.tenants.testOtlpExporter({ path: { exporter: exp.id }, headers: tenantHeaders }),
    onMutate: (exp) =>
      setTestingIds((prev) => {
        const next = new Set(prev);
        next.add(exp.id);
        return next;
      }),
    onSuccess: (res, exp) => {
      if (res.ok) {
        toast.add({
          type: "success",
          title: t("settings:otlp.testOk", { name: exp.name, ms: res.latency_ms }),
        });
      } else {
        toast.add({
          type: "error",
          title: t("settings:otlp.testFailed", {
            name: exp.name,
            reason: res.error_class
              ? `${res.error_class}${res.status_code ? ` (HTTP ${res.status_code})` : ""}`
              : `HTTP ${res.status_code ?? 0}`,
          }),
        });
      }
    },
    onError: (err) => toast.add({ type: "error", title: errorMessage(err) }),
    onSettled: (_data, _err, exp) =>
      setTestingIds((prev) => {
        const next = new Set(prev);
        next.delete(exp.id);
        return next;
      }),
  });

  const items = query.data?.items ?? [];

  return (
    <>
      <Card>
        <CardHeader>
          <CardTitle className="flex items-center gap-2">
            <ActivityIcon className="size-4" />
            {t("settings:otlp.title")}
          </CardTitle>
          <CardDescription>{t("settings:otlp.description")}</CardDescription>
          <CardAction>
            <Button size="sm" onClick={() => setEditing("new")}>
              <PlusIcon data-icon="inline-start" />
              {t("settings:otlp.create")}
            </Button>
          </CardAction>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          {query.isPending ? (
            <div className="flex justify-center py-6">
              <Spinner />
            </div>
          ) : query.isError ? (
            <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
          ) : items.length === 0 ? (
            <div className="rounded-lg border border-dashed p-6 text-center text-sm text-muted-foreground">
              <p className="font-medium text-foreground">{t("settings:otlp.empty")}</p>
              <p className="mt-1 text-xs">{t("settings:otlp.emptyDescription")}</p>
            </div>
          ) : (
            <div className="overflow-x-auto rounded-md border">
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>{t("settings:otlp.name")}</TableHead>
                    <TableHead>{t("settings:otlp.endpoint")}</TableHead>
                    <TableHead>{t("settings:otlp.signals")}</TableHead>
                    <TableHead className="w-36 text-right">{t("common:table.actions")}</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {items.map((exp) => (
                    <TableRow key={exp.id}>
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
                              <Badge key={h} variant="outline" className="font-mono text-[10px]">
                                {h}
                              </Badge>
                            ))}
                          </div>
                        ) : null}
                      </TableCell>
                      <TableCell>
                        <div className="flex flex-wrap gap-1">
                          {exp.export_traces ? (
                            <Badge variant="outline" className="text-[10px]">
                              {t("settings:otlp.tracesBadge")}
                            </Badge>
                          ) : null}
                          {exp.export_metrics ? (
                            <Badge variant="outline" className="text-[10px]">
                              {t("settings:otlp.metricsBadge")}
                            </Badge>
                          ) : null}
                          {exp.include_bodies ? (
                            <Badge variant="secondary" className="text-[10px]">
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
  const [headersText, setHeadersText] = useState("");
  const [clearHeaders, setClearHeaders] = useState(false);
  const [enabled, setEnabled] = useState(initial?.enabled ?? true);
  const [exportTraces, setExportTraces] = useState(initial?.export_traces ?? true);
  const [exportMetrics, setExportMetrics] = useState(initial?.export_metrics ?? true);
  const [includeBodies, setIncludeBodies] = useState(initial?.include_bodies ?? false);
  const [error, setError] = useState<unknown>(null);

  const parsedHeaders = clearHeaders
    ? { headers: {}, invalidLines: [] as number[], tooMany: false }
    : parseHeadersInput(headersText);
  const hasInvalidHeaderLines = parsedHeaders.invalidLines.length > 0 || parsedHeaders.tooMany;
  const nameTrimmed = name.trim();
  const nameValid =
    nameTrimmed.length > 0 && Array.from(nameTrimmed).length <= 80 && !/[\r\n\0]/.test(nameTrimmed);
  const endpointTrimmed = endpoint.trim();
  const endpointValid = isValidOtlpEndpoint(endpointTrimmed);
  const endpointInvalid = endpointTrimmed !== "" && !endpointValid;
  const originNeedsHeadersReplacement =
    Boolean(initial) &&
    (initial?.header_names.length ?? 0) > 0 &&
    endpointValid &&
    !sameOriginUrl(initial!.endpoint, endpointTrimmed) &&
    !clearHeaders &&
    parsedHeaders.headers === undefined;
  const valid =
    nameValid && endpointValid && !hasInvalidHeaderLines && !originNeedsHeadersReplacement;

  const save = useApiMutation({
    mutationFn: () => {
      const headersPayload = clearHeaders ? {} : parsedHeaders.headers;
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

  const dirty =
    name !== (initial?.name ?? "") ||
    endpoint !== (initial?.endpoint ?? "") ||
    headersText !== "" ||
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
            {originNeedsHeadersReplacement ? (
              <Alert>
                <AlertDescription>{t("settings:otlp.originChangeNotice")}</AlertDescription>
              </Alert>
            ) : null}
            <Field>
              <FieldLabel htmlFor="otlp-headers">{t("settings:otlp.headers")}</FieldLabel>
              {initial && initial.header_names.length > 0 ? (
                <div className="flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
                  <span>{t("settings:otlp.existingHeaders")}</span>
                  {initial.header_names.map((h) => (
                    <Badge key={h} variant="secondary" className="font-mono text-[10px]">
                      {h}
                    </Badge>
                  ))}
                </div>
              ) : null}
              <Textarea
                id="otlp-headers"
                rows={3}
                className="font-mono text-xs"
                placeholder="Authorization: Bearer ..."
                disabled={clearHeaders}
                value={headersText}
                onChange={(e) => setHeadersText(e.target.value)}
              />
              {hasInvalidHeaderLines ? (
                <FieldError>
                  {parsedHeaders.tooMany
                    ? t("settings:alerts.headersTooMany")
                    : t("settings:otlp.headersInvalid", {
                        lines: parsedHeaders.invalidLines.join(", "),
                      })}
                </FieldError>
              ) : (
                <FieldDescription>
                  {initial && initial.header_names.length > 0
                    ? t("settings:otlp.headersReplaceWarning")
                    : t("settings:otlp.headersHelp")}
                </FieldDescription>
              )}
              {initial && initial.header_names.length > 0 ? (
                <label className="mt-1 flex items-center gap-2 text-xs">
                  <Checkbox
                    checked={clearHeaders}
                    onCheckedChange={(c) => {
                      const next = Boolean(c);
                      setClearHeaders(next);
                      if (next) setHeadersText("");
                    }}
                  />
                  <span>{t("settings:otlp.clearHeaders")}</span>
                </label>
              ) : null}
            </Field>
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
            <Field
              orientation="horizontal"
              className="items-center justify-between rounded-md border p-3"
            >
              <FieldLabel htmlFor="otlp-enabled">{t("settings:alerts.enabled")}</FieldLabel>
              <Switch id="otlp-enabled" checked={enabled} onCheckedChange={setEnabled} />
            </Field>
          </FieldGroup>
        </div>
        <DialogFooter>
          <Button variant="outline" disabled={save.isPending} onClick={guard.requestClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button
            disabled={!valid || save.isPending}
            onClick={() => {
              setError(null);
              save.mutate(undefined, { onError: setError });
            }}
          >
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </DialogFooter>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
