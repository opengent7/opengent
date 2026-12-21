import { Link } from "@tanstack/react-router";
import { ExternalLinkIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { toast } from "~/components/ui/toast";
import { AuthLayout } from "~/features/auth/components/AuthLayout";
import {
  openBreakGlassSession,
  useBreakGlassAction,
  useBreakGlassGrant,
} from "~/features/breakGlass/api";
import { BreakGlassError } from "~/features/breakGlass/components/BreakGlassError";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type BreakGlassApprovalPageProps = {
  tenantId: string;
  grantId: string;
  currentUser: { id: string; name: string };
  canRevokeAsAdmin?: boolean;
  instanceTenantSlug?: string;
};

export function BreakGlassApprovalPage({
  tenantId,
  grantId,
  currentUser,
  canRevokeAsAdmin = false,
  instanceTenantSlug,
}: BreakGlassApprovalPageProps) {
  const { t } = useTranslation(["breakGlass", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const query = useBreakGlassGrant(tenantId, grantId);
  const mutation = useBreakGlassAction(tenantId);
  const [confirmRevoke, setConfirmRevoke] = useState(false);
  const grant = query.data;
  const isOwner = grant?.owner_id === currentUser.id;
  const isRequester = grant?.requester_id === currentUser.id;
  const canDecide = isOwner && grant?.status === "pending";
  const canConnect = isRequester && grant?.status === "active";
  const canRevoke =
    (isOwner || isRequester || canRevokeAsAdmin) &&
    (grant?.status === "pending" || grant?.status === "active");

  const act = async (action: "approve" | "deny" | "revoke") => {
    if (!grant) return;
    await mutation.mutateAsync({ grant, action });
    toast.add({ title: t(`breakGlass:success.${action}`), type: "success" });
  };

  return (
    <AuthLayout>
      {() => (
        <Card>
          <CardHeader>
            <CardTitle>
              <h1>{t("breakGlass:approval.title")}</h1>
            </CardTitle>
            <CardDescription>{t("breakGlass:approval.description")}</CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            {!tenantId ? (
              <ErrorAlert error={null} message={t("breakGlass:errors.invalidLink")} />
            ) : query.isError ? (
              <>
                <BreakGlassError error={query.error} />
                <Button variant="outline" onClick={() => void query.refetch()}>
                  {t("common:actions.retry")}
                </Button>
              </>
            ) : query.isPending ? (
              <div className="flex flex-col gap-3" aria-busy="true">
                <Skeleton className="h-5 w-2/3" />
                <Skeleton className="h-20 w-full" />
                <Skeleton className="h-5 w-1/2" />
              </div>
            ) : grant ? (
              <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-3">
                <dt className="text-muted-foreground">{t("breakGlass:fields.instance")}</dt>
                <dd className="flex flex-col gap-0.5 break-words">
                  {grant.instance_name ? (
                    <>
                      {instanceTenantSlug ? (
                        <Link
                          to="/t/$tenantSlug/instances/$instanceId"
                          params={{ tenantSlug: instanceTenantSlug, instanceId: grant.instance_id }}
                          className="font-medium text-primary hover:underline"
                        >
                          {grant.instance_name}
                        </Link>
                      ) : (
                        <span className="font-medium">{grant.instance_name}</span>
                      )}
                      <span className="font-mono text-xs text-muted-foreground">
                        {grant.instance_id}
                      </span>
                    </>
                  ) : instanceTenantSlug ? (
                    <Link
                      to="/t/$tenantSlug/instances/$instanceId"
                      params={{ tenantSlug: instanceTenantSlug, instanceId: grant.instance_id }}
                      className="font-mono text-primary hover:underline"
                    >
                      {grant.instance_id}
                    </Link>
                  ) : (
                    <span className="font-mono">{grant.instance_id}</span>
                  )}
                </dd>
                {grant.project_name ? (
                  <>
                    <dt className="text-muted-foreground">{t("breakGlass:fields.project")}</dt>
                    <dd className="break-words">{grant.project_name}</dd>
                  </>
                ) : null}
                <dt className="text-muted-foreground">{t("breakGlass:fields.requester")}</dt>
                <dd className="flex flex-col gap-0.5 break-words">
                  {grant.requester_name || grant.requester_email ? (
                    <>
                      <span className="font-medium">
                        {grant.requester_name || grant.requester_email}
                      </span>
                      {grant.requester_name && grant.requester_email ? (
                        <span className="text-xs text-muted-foreground">
                          {grant.requester_email}
                        </span>
                      ) : null}
                      <span className="font-mono text-xs text-muted-foreground">
                        {grant.requester_id}
                      </span>
                    </>
                  ) : (
                    <span>
                      {isRequester && currentUser.name ? currentUser.name : grant.requester_id}
                    </span>
                  )}
                </dd>
                <dt className="text-muted-foreground">{t("breakGlass:fields.status")}</dt>
                <dd>
                  <StatusBadge kind="breakGlass" status={grant.status} />
                </dd>
                <dt className="text-muted-foreground">{t("breakGlass:fields.reason")}</dt>
                <dd className="whitespace-pre-wrap break-words">{grant.reason}</dd>
                <dt className="text-muted-foreground">{t("breakGlass:fields.duration")}</dt>
                <dd className="tabular-nums">
                  {t("breakGlass:durationMinutes", { count: grant.duration_minutes })}
                </dd>
                <dt className="text-muted-foreground">{t("breakGlass:fields.includeFiles")}</dt>
                <dd>
                  {grant.include_filesystem
                    ? t("breakGlass:filesIncluded")
                    : t("breakGlass:filesExcluded")}
                </dd>
                <dt className="text-muted-foreground">{t("breakGlass:fields.approvalDeadline")}</dt>
                <dd className="tabular-nums">
                  {grant.approval_deadline
                    ? formatDateTime(grant.approval_deadline)
                    : t("breakGlass:noDeadline")}
                </dd>
                {grant.expires_at ? (
                  <>
                    <dt className="text-muted-foreground">{t("breakGlass:fields.expires")}</dt>
                    <dd className="tabular-nums">{formatDateTime(grant.expires_at)}</dd>
                  </>
                ) : null}
              </dl>
            ) : null}
            {mutation.error && !confirmRevoke ? <BreakGlassError error={mutation.error} /> : null}
          </CardContent>
          {tenantId && query.isSuccess && grant && (canDecide || canRevoke || canConnect) ? (
            <CardFooter className="flex flex-wrap justify-end gap-2">
              {canRevoke ? (
                <Button
                  variant="outline"
                  disabled={mutation.isPending}
                  onClick={() => {
                    mutation.reset();
                    setConfirmRevoke(true);
                  }}
                >
                  {t("breakGlass:actions.revoke")}
                </Button>
              ) : null}
              {canConnect ? (
                <Button
                  disabled={mutation.isPending}
                  onClick={() => openBreakGlassSession(tenantId, grant.id)}
                >
                  <ExternalLinkIcon data-icon="inline-start" />
                  {t("breakGlass:actions.connect")}
                </Button>
              ) : null}
              {canDecide ? (
                <>
                  <Button
                    variant="outline"
                    disabled={mutation.isPending}
                    onClick={() => void act("deny").catch(() => undefined)}
                  >
                    {t("breakGlass:actions.deny")}
                  </Button>
                  <Button
                    disabled={mutation.isPending}
                    onClick={() => void act("approve").catch(() => undefined)}
                  >
                    {t("breakGlass:actions.approve")}
                  </Button>
                </>
              ) : null}
            </CardFooter>
          ) : null}
          <ConfirmDialog
            open={confirmRevoke}
            onOpenChange={(open) => {
              setConfirmRevoke(open);
              if (!open) mutation.reset();
            }}
            title={t("breakGlass:revoke.title")}
            description={t("breakGlass:revoke.description")}
            error={mutation.error ? <BreakGlassError error={mutation.error} /> : null}
            confirmLabel={t("breakGlass:actions.revoke")}
            destructive
            onConfirm={() => act("revoke")}
          />
        </Card>
      )}
    </AuthLayout>
  );
}
