import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { ActivityIcon, PencilIcon, PlusIcon, SendIcon, Trash2Icon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { LazyDeferredDialog } from "~/components/LazyPanelBoundary";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardAction, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "~/components/ui/empty";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "~/components/ui/table";
import { otlpExportersQuery, settingsKeys } from "~/features/settings/api";
import { useEndpointProbe } from "~/features/settings/components/useEndpointProbe";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useRowWindow } from "~/hooks/useRowWindow";

type OtlpExporter = components["schemas"]["TenantOtlpExporter"];

const loadOtlpExporterDialog = () =>
  import("~/features/settings/components/OtlpExporterDialog").then((m) => ({
    default: m.OtlpExporterDialog,
  }));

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
        <LazyDeferredDialog
          load={loadOtlpExporterDialog}
          onClose={() => setEditing(null)}
          componentProps={{
            tenant,
            initial: editing === "new" ? null : editing,
            onClose: () => setEditing(null),
          }}
        />
      ) : null}

      {deleting ? (
        <ConfirmDialog
          open
          onOpenChange={(o) => !o && setDeleting(null)}
          title={t("settings:otlp.deleteTitle")}
          description={t("settings:otlp.deleteDescription", { name: deleting.name })}
          confirmLabel={t("common:actions.delete")}
          destructive
          onConfirm={() => remove.mutateAsync(deleting)}
        />
      ) : null}
    </>
  );
}
