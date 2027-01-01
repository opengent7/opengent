import type { components } from "@opengent/sdk";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { errorMessage } from "~/api/errors";
import { BackLink } from "~/components/BackLink";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { CopyButton } from "~/components/CopyButton";
import { ErrorAlert } from "~/components/ErrorAlert";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardAction, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { toast } from "~/components/ui/toast";
import { useCan } from "~/features/access/useCan";
import { getSessionEpoch } from "~/features/auth/session";
import { describeFailure } from "~/features/instances/failure";
import { invalidateInstanceViews } from "~/features/instances/useInstanceAction";
import { operationKeys, operationQuery } from "~/features/operations/api";
import { useMemberNames } from "~/features/projects/api";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Operation = components["schemas"]["Operation"];

type OperationDetailPageProps = { tenant: string; operationId: string };

export function OperationDetailPage({ tenant, operationId }: OperationDetailPageProps) {
  const { formatDateTime } = useTimeZoneFormats();
  const { t } = useTranslation("instances");
  const canInstances = useCan("instances.view");
  const canProjects = useCan("projects.view");
  const canOperationsList = canInstances || canProjects;
  const query = useQuery(operationQuery(tenant, operationId));
  const operation = query.data;
  const members = useMemberNames(
    tenant,
    operation?.actor_type === "user" && operation.requested_by ? [operation.requested_by] : [],
  );
  const instanceLabel = operation?.instance_name || operation?.instance_id || "";
  const actorLabel = operation
    ? operation.actor_type === "system"
      ? t("activity.system")
      : operation.requested_by
        ? members.name(operation.requested_by)
        : operation.actor_type === "user"
          ? t("operation.actorUser")
          : null
    : null;
  return (
    <div className="flex flex-col gap-6">
      <div className="flex flex-col gap-2">
        <div className="flex flex-wrap items-center gap-4">
          {operation && !operation.instance_purged ? (
            <BackLink
              to="/t/$tenantSlug/instances/$instanceId"
              params={{ tenantSlug: tenant, instanceId: operation.instance_id }}
            >
              {t("operation.backToInstance")}
            </BackLink>
          ) : null}
          {canOperationsList ? (
            <BackLink to="/t/$tenantSlug/operations" params={{ tenantSlug: tenant }}>
              {t("operation.backToOperations")}
            </BackLink>
          ) : null}
        </div>
        <PageHeader title={t("operation.title")} />
      </div>
      {query.isPending ? (
        <Skeleton className="h-64" />
      ) : query.isError ? (
        <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
      ) : operation ? (
        <Card>
          <CardHeader>
            <CardTitle className="flex flex-wrap items-center gap-2">
              <span className="font-mono text-sm">{operation.id}</span>
              <CopyButton value={operation.id} label={operation.id} />
              <StatusBadge kind="operation" status={operation.status} />
            </CardTitle>
            <CardAction>
              <CancelWaitingButton tenant={tenant} operation={operation} />
            </CardAction>
          </CardHeader>
          <CardContent>
            <dl className="grid gap-4 text-sm sm:grid-cols-2">
              <Field label={t("operation.type")}>{t(`operation.types.${operation.type}`)}</Field>
              <Field label={t("operation.instance")}>
                <span className="inline-flex flex-wrap items-center gap-1.5">
                  {operation.instance_purged ? (
                    <span className="font-medium text-muted-foreground">{instanceLabel}</span>
                  ) : (
                    <Link
                      to="/t/$tenantSlug/instances/$instanceId"
                      params={{ tenantSlug: tenant, instanceId: operation.instance_id }}
                      className="font-medium text-primary hover:underline"
                    >
                      {instanceLabel}
                    </Link>
                  )}
                  {operation.instance_name && operation.instance_name !== operation.instance_id ? (
                    <span className="font-mono text-xs text-muted-foreground">
                      ({operation.instance_id})
                    </span>
                  ) : null}
                  {operation.instance_purged ? (
                    <Badge variant="outline">{t("operation.instancePurged")}</Badge>
                  ) : null}
                </span>
              </Field>
              <Field label={t("operation.created")}>{formatDateTime(operation.created_at)}</Field>
              <Field label={t("operation.started")}>
                {operation.started_at ? formatDateTime(operation.started_at) : "—"}
              </Field>
              <Field label={t("operation.finished")}>
                {operation.finished_at ? formatDateTime(operation.finished_at) : "—"}
              </Field>
              {operation.phase ? (
                <Field label={t("operation.phase")}>
                  <span className="font-mono text-xs">{operation.phase}</span>
                </Field>
              ) : null}
              {actorLabel ? <Field label={t("operation.actor")}>{actorLabel}</Field> : null}
              {operation.snapshot_id ? (
                <Field label={t("operation.snapshot")}>
                  <span className="inline-flex items-center gap-1 font-mono text-xs">
                    {operation.snapshot_id}
                    <CopyButton value={operation.snapshot_id} label={operation.snapshot_id} />
                  </span>
                </Field>
              ) : null}
              {operation.restore_snapshot_id ? (
                <Field label={t("operation.restoreSnapshot")}>
                  <span className="inline-flex items-center gap-1 font-mono text-xs">
                    {operation.restore_snapshot_id}
                    <CopyButton
                      value={operation.restore_snapshot_id}
                      label={operation.restore_snapshot_id}
                    />
                  </span>
                </Field>
              ) : null}
              {operation.waiting_reason ? (
                <Field label={t("operation.waiting.label")}>
                  <span>
                    {t(`operation.waiting.reasons.${operation.waiting_reason}`)}
                    {operation.waiting_since
                      ? ` / ${t("operation.waiting.since", { time: formatDateTime(operation.waiting_since) })}`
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
                  <FailureDetail code={operation.error_code} message={operation.error_message} />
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

function CancelWaitingButton({ tenant, operation }: CancelWaitingButtonProps) {
  const { t } = useTranslation("instances");
  const queryClient = useQueryClient();
  const [confirmOpen, setConfirmOpen] = useState(false);
  const cancel = useMutation({
    mutationFn: () =>
      api.instances.cancelOperation({
        path: { operation: operation.id },
        headers: { "X-OpenGent-Tenant": tenant },
      }),
    onMutate: () => getSessionEpoch(),
    onSuccess: (op, _vars, epoch) => {
      if (getSessionEpoch() !== epoch) return;
      queryClient.setQueryData(operationKeys.detail(tenant, op.id), op);
      toast.add({ type: "success", title: t("operation.cancel.requested") });
    },
    onError: (err, _vars, epoch) => {
      if (getSessionEpoch() !== epoch) return;
      toast.add({ type: "error", title: errorMessage(err) });
    },
    onSettled: (_data, _error, _vars, epoch) => {
      if (getSessionEpoch() !== epoch) return;
      void invalidateInstanceViews(queryClient, tenant, [operation.instance_id]);
    },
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
    <>
      <Button
        variant="outline"
        size="sm"
        className="ml-auto"
        disabled={cancel.isPending}
        onClick={() => setConfirmOpen(true)}
      >
        {t("operation.cancel.action")}
      </Button>
      <ConfirmDialog
        open={confirmOpen}
        onOpenChange={setConfirmOpen}
        title={t("operation.cancel.confirmTitle")}
        description={t("operation.cancel.confirmDescription")}
        confirmLabel={t("operation.cancel.action")}
        destructive
        onConfirm={() => cancel.mutateAsync()}
      />
    </>
  );
}

type FailureDetailProps = { code: string; message?: string };

function FailureDetail({ code, message }: FailureDetailProps) {
  const failure = describeFailure(code, message);
  return (
    <div className="flex flex-col gap-1">
      <span className="text-destructive">{failure.reason}</span>
      {failure.action ? <span>{failure.action}</span> : null}
      {failure.detail ? (
        <span className="font-mono text-xs break-words text-muted-foreground">
          {failure.detail}
        </span>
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
