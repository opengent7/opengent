import type { components } from "@opengent/sdk";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { errorMessage } from "~/api/errors";
import { ErrorAlert } from "~/components/ErrorAlert";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { toast } from "~/components/ui/toast";
import { invalidateInstanceViews } from "~/features/instances/useInstanceAction";
import { operationKeys, operationQuery } from "~/features/operations/api";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Operation = components["schemas"]["Operation"];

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
              <CancelWaitingButton tenant={tenant} operation={operation} />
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
              {operation.waiting_reason ? (
                <Field label={t("operation.waiting.label")}>
                  <span>
                    {t(`operation.waiting.reasons.${operation.waiting_reason}`)}
                    {operation.waiting_since
                      ? ` · ${t("operation.waiting.since", { time: formatDateTime(operation.waiting_since) })}`
                      : ""}
                  </span>
                  {operation.waiting_message ? (
                    <span className="block text-xs text-muted-foreground">
                      {operation.waiting_message}
                    </span>
                  ) : null}
                </Field>
              ) : null}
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

type CancelWaitingButtonProps = { tenant: string; operation: Operation };

/** 取消正在等待容量的创建、重试、启动或唤醒（cancelOperation）；取消异步完成，请求后显示"正在取消"。 */
function CancelWaitingButton({ tenant, operation }: CancelWaitingButtonProps) {
  const { t } = useTranslation("instances");
  const queryClient = useQueryClient();
  const cancel = useMutation({
    mutationFn: () => api.instances.cancelOperation({ path: { operation: operation.id } }),
    onSuccess: (op) => {
      queryClient.setQueryData(operationKeys.detail(tenant, op.id), op);
      toast.add({ type: "success", title: t("operation.cancel.requested") });
    },
    onError: (err) => toast.add({ type: "error", title: errorMessage(err) }),
    onSettled: () => void invalidateInstanceViews(queryClient, tenant),
  });
  if (operation.cancel_requested_at && ["pending", "running"].includes(operation.status)) {
    return (
      <span className="text-xs font-normal text-muted-foreground">
        {t("operation.cancel.pending")}
      </span>
    );
  }
  if (!operation.cancellable) {
    return null;
  }
  return (
    <Button
      variant="outline"
      size="sm"
      className="ml-auto"
      disabled={cancel.isPending}
      onClick={() => cancel.mutate()}
    >
      {t("operation.cancel.action")}
    </Button>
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
