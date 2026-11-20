import type { components } from "@opengent/sdk";
import type { ColumnDef } from "@tanstack/react-table";
import { ExternalLinkIcon, ShieldCheckIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { toast } from "~/components/ui/toast";
import { can, isTenantAdmin } from "~/features/access/permissions";
import {
  type BreakGlassGrant,
  useBreakGlassAction,
  useBreakGlassGrants,
} from "~/features/breakGlass/api";
import { BreakGlassError } from "~/features/breakGlass/components/BreakGlassError";
import { RequestBreakGlassDialog } from "~/features/breakGlass/components/RequestBreakGlassDialog";
import { useMemberNames } from "~/features/projects/api";
import { useCurrentAccess, useMe } from "~/features/shell/context";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type InstanceBreakGlassCardProps = {
  tenantId: string;
  /** 租户 slug：成员姓名查询的缓存键与其他租户数据一样以 slug 为根。 */
  tenantSlug: string;
  instance: components["schemas"]["Instance"];
  approvalMode: BreakGlassGrant["approval_mode"];
};

/** Audited grants are separate from normal owner access and use a dedicated read-only route. */
export function InstanceBreakGlassCard({
  tenantId,
  tenantSlug,
  instance,
  approvalMode,
}: InstanceBreakGlassCardProps) {
  const { t } = useTranslation("breakGlass");
  const { formatDateTime } = useTimeZoneFormats();
  const me = useMe();
  const access = useCurrentAccess();
  const [requesting, setRequesting] = useState(false);
  const [revoking, setRevoking] = useState<BreakGlassGrant | null>(null);
  const [cursors, setCursors] = useState<(string | undefined)[]>([undefined]);
  const query = useBreakGlassGrants(tenantId, instance.id, cursors.at(-1));
  const action = useBreakGlassAction(tenantId);
  const canRequest =
    me.user.id !== instance.owner_id &&
    access !== null &&
    can(access, "project.manage", { projectId: instance.project_id });
  const members = useMemberNames(
    tenantSlug,
    (query.data?.items ?? []).flatMap((g) => [g.requester_id, g.decided_by, g.revoked_by]),
  );
  const name = (id: string | undefined) => members.name(id);
  const date = (value?: string) => (value ? formatDateTime(value) : t("notAvailable"));

  // The platform user web (outside the Admin Web router's /admin base path) connects with the grant
  // itself, so no read-only pairing credential is minted here and then thrown away.
  const openSession = (grant: BreakGlassGrant) => {
    const url = new URL(`/break-glass/${encodeURIComponent(grant.id)}`, window.location.origin);
    url.searchParams.set("tenant", tenantId);
    window.open(url.href, "_blank", "noopener,noreferrer");
  };

  const columns: ColumnDef<BreakGlassGrant>[] = [
    {
      id: "requester",
      header: t("fields.requester"),
      cell: ({ row: { original: grant } }) => name(grant.requester_id),
    },
    {
      id: "status",
      header: t("fields.status"),
      cell: ({ row: { original: grant } }) => (
        <StatusBadge kind="breakGlass" status={grant.status} />
      ),
    },
    {
      id: "reason",
      header: t("fields.reason"),
      cell: ({ row: { original: grant } }) => (
        <p className="min-w-40 max-w-sm whitespace-pre-wrap break-words">{grant.reason}</p>
      ),
    },
    {
      id: "duration",
      header: t("fields.duration"),
      cell: ({ row: { original: grant } }) => (
        <div className="flex flex-col gap-1">
          <span className="tabular-nums">
            {t("durationMinutes", { count: grant.duration_minutes })}
          </span>
          <span className="text-xs text-muted-foreground">
            {grant.include_filesystem ? t("filesIncluded") : t("filesExcluded")}
          </span>
        </div>
      ),
    },
    {
      id: "times",
      header: t("fields.times"),
      cell: ({ row: { original: grant } }) => (
        <dl className="grid gap-1 text-xs tabular-nums">
          <dt className="text-muted-foreground">{t("fields.created")}</dt>
          <dd>{date(grant.created_at)}</dd>
          <dt className="text-muted-foreground">{t("fields.expires")}</dt>
          <dd>{date(grant.expires_at)}</dd>
          <dt className="text-muted-foreground">{t("fields.approvalDeadline")}</dt>
          <dd>{date(grant.approval_deadline)}</dd>
        </dl>
      ),
    },
    {
      id: "decision",
      header: t("fields.decision"),
      cell: ({ row: { original: grant } }) => (
        <div className="flex flex-col gap-1 text-xs">
          {grant.decided_at ? (
            <>
              <span>
                {grant.decided_by
                  ? t("decision.by", { name: name(grant.decided_by) })
                  : t("decision.automatic")}
              </span>
              <span>{t("decision.at", { time: date(grant.decided_at) })}</span>
            </>
          ) : (
            <span>
              {grant.approval_mode === "notify"
                ? t("decision.notRequired")
                : grant.status === "pending"
                  ? t("decision.pending")
                  : t("notAvailable")}
            </span>
          )}
          {grant.revoked_by ? (
            <span>{t("decision.revokedBy", { name: name(grant.revoked_by) })}</span>
          ) : null}
          {grant.revoked_at ? (
            <span>{t("decision.revokedAt", { time: date(grant.revoked_at) })}</span>
          ) : null}
        </div>
      ),
    },
    {
      id: "actions",
      header: t("fields.actions"),
      cell: ({ row: { original: grant } }) => {
        const canRevoke =
          ["pending", "active"].includes(grant.status) &&
          (grant.owner_id === me.user.id ||
            grant.requester_id === me.user.id ||
            (access !== null && isTenantAdmin(access)));
        return (
          <div className="flex flex-col items-start gap-2">
            {grant.status === "active" && grant.requester_id === me.user.id ? (
              <Button variant="outline" size="sm" onClick={() => openSession(grant)}>
                <ExternalLinkIcon data-icon="inline-start" />
                {t("actions.connect")}
              </Button>
            ) : null}
            {canRevoke ? (
              <Button
                variant="outline"
                size="sm"
                disabled={action.isPending}
                onClick={() => {
                  action.reset();
                  setRevoking(grant);
                }}
              >
                {t("actions.revoke")}
              </Button>
            ) : null}
          </div>
        );
      },
    },
  ];

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("title")}</CardTitle>
        <CardDescription>{t("description")}</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        <DataTable
          columns={columns}
          data={query.data?.items}
          isPending={query.isPending}
          error={query.error}
          onRetry={() => void query.refetch()}
          getRowId={(grant) => grant.id}
          empty={{ icon: ShieldCheckIcon, title: t("empty"), description: t("emptyDescription") }}
          toolbar={
            canRequest ? (
              <Button onClick={() => setRequesting(true)}>{t("actions.request")}</Button>
            ) : undefined
          }
          pagination={{
            hasPrev: cursors.length > 1,
            hasNext: Boolean(query.data?.next_page_token),
            onPrev: () => setCursors((previous) => previous.slice(0, -1)),
            onNext: () => {
              const next = query.data?.next_page_token;
              if (next) setCursors((previous) => [...previous, next]);
            },
          }}
        />
      </CardContent>
      {requesting ? (
        <RequestBreakGlassDialog
          tenantId={tenantId}
          instanceId={instance.id}
          approvalMode={approvalMode}
          onClose={() => {
            setRequesting(false);
            setCursors([undefined]);
          }}
        />
      ) : null}
      {revoking ? (
        <ConfirmDialog
          open
          onOpenChange={(open) => !open && setRevoking(null)}
          title={t("revoke.title")}
          description={t("revoke.description")}
          error={action.error ? <BreakGlassError error={action.error} /> : null}
          confirmLabel={t("actions.revoke")}
          destructive
          onConfirm={async () => {
            await action.mutateAsync({ grant: revoking, action: "revoke" });
            toast.add({ type: "success", title: t("success.revoke") });
          }}
        />
      ) : null}
    </Card>
  );
}
