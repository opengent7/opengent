import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { operationQuery } from "~/features/operations/api";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type OperationDetailPageProps = { tenant: string; operationId: string };

export function OperationDetailPage({ tenant, operationId }: OperationDetailPageProps) {
  const { formatDateTime } = useTimeZoneFormats();
  const { t } = useTranslation("instances");
  const query = useQuery(operationQuery(tenant, operationId));
  const operation = query.data;
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("operation.title")}
        description={t("operation.description", { id: operationId })}
      />
      {query.isPending ? (
        <Skeleton className="h-64" />
      ) : query.isError ? (
        <ErrorAlert error={query.error} />
      ) : operation ? (
        <Card>
          <CardHeader>
            <CardTitle className="flex items-center gap-2">
              <span className="font-mono text-base">{operation.id}</span>
              <StatusBadge kind="operation" status={operation.status} />
            </CardTitle>
          </CardHeader>
          <CardContent>
            <dl className="grid gap-4 text-sm sm:grid-cols-2">
              <Field label={t("operation.type")}>{t(`operation.types.${operation.type}`)}</Field>
              <Field label={t("operation.instance")}>
                <Link
                  to="/t/$tenantSlug/instances/$instanceId"
                  params={{ tenantSlug: tenant, instanceId: operation.instance_id }}
                  className="font-mono text-primary hover:underline"
                >
                  {operation.instance_id}
                </Link>
              </Field>
              <Field label={t("operation.created")}>{formatDateTime(operation.created_at)}</Field>
              <Field label={t("operation.started")}>
                {operation.started_at ? formatDateTime(operation.started_at) : "—"}
              </Field>
              <Field label={t("operation.finished")}>
                {operation.finished_at ? formatDateTime(operation.finished_at) : "—"}
              </Field>
              {operation.error_code ? (
                <Field label={t("operation.error")}>
                  <span className="text-destructive">
                    {operation.error_code}: {operation.error_message}
                  </span>
                </Field>
              ) : null}
            </dl>
          </CardContent>
        </Card>
      ) : null}
    </div>
  );
}

type FieldProps = { label: string; children: React.ReactNode };

function Field({ label, children }: FieldProps) {
  return (
    <div className="flex flex-col gap-1">
      <dt className="text-muted-foreground">{label}</dt>
      <dd>{children}</dd>
    </div>
  );
}
