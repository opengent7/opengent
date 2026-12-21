import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { UsersIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import type { z } from "zod";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { FilterSelect } from "~/components/FilterSelect";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import { platformKeys, signupRequestsQuery } from "~/features/platform/api";
import { ReasonDialog } from "~/features/platform/components/ReasonDialog";
import { signupStatuses, type signupRequestsSearch } from "~/features/platform/verification";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Request = components["schemas"]["SignupRequestRecord"];
type SignupRequestsPageProps = { search: z.infer<typeof signupRequestsSearch> };

export function SignupRequestsPage({ search }: SignupRequestsPageProps) {
  const { t } = useTranslation(["platform", "nav", "status", "common"]);
  const navigate = useNavigate({ from: "/platform/signup-requests" });
  const { formatDateTime } = useTimeZoneFormats();
  const query = useQuery(
    signupRequestsQuery(search.status === "all" ? undefined : search.status, search.cursor),
  );
  const pagination = useCursorPage(
    search.cursor,
    (cursor) => void navigate({ search: { ...search, cursor }, replace: true }),
    query.data?.next_page_token,
    query.isPlaceholderData,
    { list: "signup_requests", status: search.status === "all" ? undefined : search.status },
  );
  const [approving, setApproving] = useState<Request | null>(null);
  const [rejecting, setRejecting] = useState<Request | null>(null);
  const approve = useApiMutation({
    mutationFn: (r: Request) =>
      api.platform.approveSignupRequest({ path: { signup_request: r.id } }),
    invalidate: [
      platformKeys.signupRequests(),
      platformKeys.tenants(),
      platformKeys.overviewAll(),
      ["platform", "projects"],
      ["platform", "users"],
    ],
    success: t("platform:signupRequests.approved"),
  });
  const reject = useApiMutation({
    mutationFn: ({ request, reason }: { request: Request; reason: string }) =>
      api.platform.rejectSignupRequest({
        path: { signup_request: request.id },
        body: { reason: reason || undefined },
      }),
    invalidate: [platformKeys.signupRequests(), platformKeys.overviewAll()],
    success: t("platform:signupRequests.rejected"),
  });
  const columns: ColumnDef<Request>[] = [
    { accessorKey: "email", header: t("platform:signupRequests.email") },
    { accessorKey: "name", header: t("platform:signupRequests.name") },
    {
      id: "tenant",
      header: t("platform:signupRequests.tenant"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          {row.original.status === "approved" &&
          row.original.tenant_id &&
          row.original.tenant_slug ? (
            <Link
              to="/t/$tenantSlug"
              params={{ tenantSlug: row.original.tenant_slug }}
              className="font-medium hover:underline"
            >
              {row.original.tenant_name}
            </Link>
          ) : (
            <span>{row.original.tenant_name}</span>
          )}
          <span className="font-mono text-muted-foreground">{row.original.tenant_slug}</span>
        </div>
      ),
    },
    {
      id: "status",
      header: t("platform:signupRequests.status"),
      cell: ({ row }) => (
        <div className="flex flex-col gap-1">
          <StatusBadge kind="signup" status={row.original.status} />
          {row.original.reject_reason ? (
            <span className="text-muted-foreground">{row.original.reject_reason}</span>
          ) : null}
        </div>
      ),
    },
    {
      id: "created",
      header: t("platform:signupRequests.created"),
      cell: ({ row }) => formatDateTime(row.original.created_at),
    },
    {
      id: "decided",
      header: t("platform:signupRequests.decided"),
      cell: ({ row }) => (row.original.decided_at ? formatDateTime(row.original.decided_at) : "—"),
    },
    {
      id: "actions",
      header: t("common:table.actions"),
      cell: ({ row }) =>
        row.original.status === "pending_approval" ? (
          <div className="flex gap-2">
            <Button size="sm" variant="outline" onClick={() => setApproving(row.original)}>
              {t("platform:signupRequests.approve")}
            </Button>
            <Button size="sm" variant="destructive" onClick={() => setRejecting(row.original)}>
              {t("platform:signupRequests.reject")}
            </Button>
          </div>
        ) : null,
    },
  ];
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("nav:items.signupRequests")} />
      <DataTable
        columns={columns}
        data={query.data?.items}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(r) => r.id}
        pagination={pagination}
        empty={
          search.status !== "all"
            ? {
                icon: UsersIcon,
                title: t("common:table.noMatch"),
                description: t("common:table.noMatchDescription"),
                action: (
                  <Button
                    variant="outline"
                    size="sm"
                    onClick={() => void navigate({ search: { status: "all" }, replace: true })}
                  >
                    {t("common:actions.resetFilters")}
                  </Button>
                ),
              }
            : { icon: UsersIcon, title: t("platform:signupRequests.empty") }
        }
        toolbar={
          <FilterSelect
            label={t("platform:signupRequests.status")}
            allLabel={t("platform:signupRequests.all")}
            value={search.status === "all" ? undefined : search.status}
            options={signupStatuses.map((value) => ({
              value,
              label: t(`status:signup.${value}`),
            }))}
            onChange={(status) =>
              void navigate({
                search: { status: (status ?? "all") as typeof search.status },
                replace: true,
              })
            }
          />
        }
      />
      {approving ? (
        <ConfirmDialog
          open
          onOpenChange={(open) => !open && setApproving(null)}
          title={t("platform:signupRequests.approve")}
          description={t("platform:signupRequests.approveHelp", {
            email: approving.email,
            tenant: approving.tenant_name,
          })}
          confirmLabel={t("platform:signupRequests.approve")}
          onConfirm={() => approve.mutateAsync(approving)}
        />
      ) : null}
      {rejecting ? (
        <ReasonDialog
          title={t("platform:signupRequests.reject")}
          description={t("platform:signupRequests.rejectHelp", { email: rejecting.email })}
          label={t("platform:signupRequests.reason")}
          confirmLabel={t("platform:signupRequests.reject")}
          optional
          maxLength={500}
          onConfirm={(reason) => reject.mutateAsync({ request: rejecting, reason })}
          onClose={() => setRejecting(null)}
        />
      ) : null}
    </div>
  );
}
