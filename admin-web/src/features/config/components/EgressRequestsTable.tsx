import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { InboxIcon, RotateCcwIcon, SearchIcon, TriangleAlertIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { FilterSelect } from "~/components/FilterSelect";
import { StatusBadge } from "~/components/StatusBadge";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { Textarea } from "~/components/ui/textarea";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { configKeys, egressRequestsQuery } from "~/features/config/api";
import { classifyTarget, parsePorts } from "~/features/config/egress";
import { projectQuery, useMemberNames } from "~/features/projects/api";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatRelative } from "~/lib/format";

type Request = components["schemas"]["EgressRuleRequest"];
type DecisionDialogProps = {
  tenant: string;
  req: Request;
  kind: "approve" | "reject";
  projectName: string;
  onClose: () => void;
};
export type RequestStatus = "pending" | "approved" | "rejected";

type EgressRequestsTableProps = {
  tenant: string;
  status: RequestStatus;
  onStatusChange: (s: RequestStatus) => void;
  projectId?: string;
  canDecide: boolean;
};

export function EgressRequestsTable(props: EgressRequestsTableProps) {
  return <EgressRequestsScope key={`${props.tenant}\u0000${props.projectId ?? ""}`} {...props} />;
}

function EgressRequestsScope(props: EgressRequestsTableProps) {
  const [selectedProjectId, setSelectedProjectId] = useState<string | undefined>(undefined);
  const effectiveProjectId = props.projectId ?? selectedProjectId;
  const scopeKey = `${props.tenant}\u0000${effectiveProjectId ?? ""}\u0000${props.status}`;
  return (
    <EgressRequestsTableContent
      key={scopeKey}
      {...props}
      selectedProjectId={selectedProjectId}
      onSelectedProjectIdChange={setSelectedProjectId}
    />
  );
}

type EgressRequestsTableContentProps = EgressRequestsTableProps & {
  selectedProjectId?: string;
  onSelectedProjectIdChange: (projectId?: string) => void;
};

function EgressRequestsTableContent({
  tenant,
  status,
  onStatusChange,
  projectId,
  selectedProjectId,
  onSelectedProjectIdChange,
  canDecide,
}: EgressRequestsTableContentProps) {
  const { formatDateTime } = useTimeZoneFormats();
  const { t } = useTranslation(["config", "common"]);
  const [cursor, setCursor] = useState<string | undefined>(undefined);
  const effectiveProjectId = projectId ?? selectedProjectId;
  const query = useQuery(
    egressRequestsQuery(tenant, { status, project_id: effectiveProjectId }, cursor),
  );
  const pagination = useCursorPage(
    cursor,
    setCursor,
    query.data?.next_page_token,
    query.isPlaceholderData,
    { list: "egress_requests", tenant, status, projectId: effectiveProjectId },
  );
  const projects = useQuery({ ...tenantProjectsQuery(tenant), enabled: !projectId });
  const singleProject = useQuery({
    ...projectQuery(tenant, projectId ?? ""),
    enabled: Boolean(projectId),
  });
  const members = useMemberNames(
    tenant,
    (query.data?.items ?? []).map((r) => r.requested_by),
  );
  const [deciding, setDeciding] = useState<{ req: Request; kind: "approve" | "reject" } | null>(
    null,
  );
  const projectNameById = new Map((projects.data ?? []).map((p) => [p.id, p.name]));
  if (projectId && singleProject.data?.name) {
    projectNameById.set(projectId, singleProject.data.name);
  }
  const projectName = (id: string) => projectNameById.get(id) ?? id;
  const memberName = (id: string) => members.name(id);
  const columns: ColumnDef<Request>[] = [
    {
      id: "target",
      header: t("config:egress.fields.target"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          <span className="flex items-center gap-1.5 font-mono">
            {row.original.domain || row.original.cidr}
            {row.original.private ? (
              <TriangleAlertIcon
                className="size-3.5 text-warning-foreground"
                aria-label={t("config:egress.private")}
              />
            ) : null}
          </span>
          <span className="text-muted-foreground tabular-nums">
            {row.original.ports.join(", ") || "80, 443"}
          </span>
        </div>
      ),
    },
    {
      id: "project",
      header: t("config:egress.fields.scope"),
      cell: ({ row }) => projectName(row.original.project_id),
    },
    {
      id: "reason",
      header: t("config:egress.fields.reason"),
      cell: ({ row }) => <span className="line-clamp-2 max-w-72">{row.original.reason}</span>,
    },
    {
      id: "requester",
      header: t("config:egress.fields.requester"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          <span>{memberName(row.original.requested_by)}</span>
          <span className="text-muted-foreground">{formatRelative(row.original.created_at)}</span>
        </div>
      ),
    },
    {
      id: "expires",
      header: t("config:egress.fields.expires"),
      meta: { label: t("config:egress.fields.expires") },
      cell: ({ row }) => (
        <span className="text-muted-foreground">
          {row.original.expires_at
            ? formatDateTime(row.original.expires_at)
            : t("config:egress.permanent")}
        </span>
      ),
    },
    {
      id: "decision",
      header:
        status === "pending"
          ? () => <span className="sr-only">{t("common:table.actions")}</span>
          : t("config:egress.fields.decision"),
      meta: { className: status === "pending" ? "w-36 text-right" : undefined },
      cell: ({ row }) =>
        status === "pending" ? (
          canDecide ? (
            <div className="flex justify-end gap-1">
              <Button
                size="sm"
                variant="outline"
                onClick={() => setDeciding({ req: row.original, kind: "reject" })}
              >
                {t("config:egress.reject")}
              </Button>
              <Button size="sm" onClick={() => setDeciding({ req: row.original, kind: "approve" })}>
                {t("config:egress.approve")}
              </Button>
            </div>
          ) : null
        ) : (
          <div className="flex flex-col">
            <StatusBadge kind="approvalRequest" status={row.original.status} className="w-fit" />
            {row.original.decision_reason ? (
              <span className="text-muted-foreground">{row.original.decision_reason}</span>
            ) : null}
          </div>
        ),
    },
  ];
  return (
    <>
      <DataTable
        columns={columns}
        data={query.data?.items}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(r) => r.id}
        pagination={pagination}
        toolbar={
          <div className="flex flex-wrap items-center gap-2">
            <ToggleGroup
              variant="outline"
              size="sm"
              aria-label={t("config:egress.fields.status")}
              value={[status]}
              onValueChange={(v) => v[0] && onStatusChange(v[0] as RequestStatus)}
            >
              {(["pending", "approved", "rejected"] as const).map((s) => (
                <ToggleGroupItem key={s} value={s}>
                  {t(`config:egress.statuses.${s}`)}
                </ToggleGroupItem>
              ))}
            </ToggleGroup>
            {!projectId && (projects.data?.length ?? 0) > 0 ? (
              <FilterSelect
                label={t("config:egress.fields.scope")}
                allLabel={t("config:egress.allProjects")}
                value={selectedProjectId}
                options={(projects.data ?? []).map((p) => ({ value: p.id, label: p.name }))}
                onChange={(v) => onSelectedProjectIdChange(v)}
              />
            ) : null}
            {!projectId && selectedProjectId ? (
              <Button
                variant="ghost"
                size="sm"
                onClick={() => onSelectedProjectIdChange(undefined)}
              >
                <RotateCcwIcon data-icon="inline-start" />
                {t("common:actions.resetFilters")}
              </Button>
            ) : null}
          </div>
        }
        empty={
          !projectId && selectedProjectId
            ? {
                icon: SearchIcon,
                title: t("common:table.noMatch"),
                description: t("common:table.noMatchDescription"),
                action: (
                  <Button
                    variant="outline"
                    size="sm"
                    onClick={() => onSelectedProjectIdChange(undefined)}
                  >
                    {t("common:actions.resetFilters")}
                  </Button>
                ),
              }
            : { icon: InboxIcon, title: t(`config:egress.noRequests.${status}`) }
        }
      />
      {deciding ? (
        <DecisionDialog
          tenant={tenant}
          req={deciding.req}
          kind={deciding.kind}
          projectName={projectName(deciding.req.project_id)}
          onClose={() => setDeciding(null)}
        />
      ) : null}
    </>
  );
}

function DecisionDialog({ tenant, req, kind, projectName, onClose }: DecisionDialogProps) {
  const { t } = useTranslation(["config", "common"]);
  const { timeZone, localDateTimeToRFC3339, rfc3339ToLocalDateTime } = useTimeZoneFormats();
  const original = req.domain || req.cidr;
  const initialExpires = rfc3339ToLocalDateTime(req.expires_at);
  const [target, setTarget] = useState(original);
  const [portsText, setPortsText] = useState(req.ports.join(", "));
  const [expires, setExpires] = useState(initialExpires);
  const [toTenant, setToTenant] = useState(false);
  const [reason, setReason] = useState("");
  const [error, setError] = useState<unknown>(null);
  const kindOf = classifyTarget(target);
  const ports = parsePorts(portsText);
  const expiresUnchanged = expires === initialExpires;
  const expiresAt = expiresUnchanged ? req.expires_at : localDateTimeToRFC3339(expires);
  const invalidExpires = !expiresUnchanged && expires !== "" && expiresAt === undefined;
  const reqExpiresMs = req.expires_at ? Date.parse(req.expires_at) : Number.NaN;
  const [openedAt] = useState(() => Date.now());
  const reqExpired = Number.isFinite(reqExpiresMs) && reqExpiresMs <= openedAt;
  const expiresMs = expiresAt ? Date.parse(expiresAt) : Number.NaN;
  const expandsExpires =
    !expiresUnchanged &&
    Number.isFinite(reqExpiresMs) &&
    (!expiresAt || (Number.isFinite(expiresMs) && expiresMs > reqExpiresMs));
  const expiresInPast =
    !expiresUnchanged && !expandsExpires && Number.isFinite(expiresMs) && expiresMs <= openedAt;
  const expiresError = invalidExpires
    ? t("config:egress.invalidDateTime")
    : expandsExpires
      ? t("config:egress.expiresExpandError")
      : expiresInPast
        ? t("config:egress.expiresPastError")
        : null;
  const valid =
    kind === "reject"
      ? reason.trim() !== ""
      : kindOf !== null && ports !== null && !reqExpired && expiresError === null;
  const decide = useApiMutation({
    mutationFn: () =>
      kind === "reject"
        ? api.egress.rejectRuleRequest({
            headers: { "X-OpenGent-Tenant": tenant },
            path: { egress_request: req.id },
            body: { reason: reason.trim() },
          })
        : api.egress.approveRuleRequest({
            headers: { "X-OpenGent-Tenant": tenant },
            path: { egress_request: req.id },
            body: {
              domain: kindOf === "domain" ? target.trim() : undefined,
              cidr: kindOf === "cidr" ? target.trim() : undefined,
              ports: ports && ports.length > 0 ? ports : undefined,
              expires_at: expiresAt,
              to_tenant: toTenant,
            },
          }),
    invalidate: [configKeys.egress(tenant)],
    success: kind === "approve" ? t("config:egress.approved") : t("config:egress.rejected"),
    onSuccess: onClose,
    toastError: false,
  });
  const dirty =
    kind === "reject"
      ? reason.trim() !== ""
      : target !== original ||
        portsText !== req.ports.join(", ") ||
        expires !== initialExpires ||
        toTenant;
  const guard = useDirtyGuard({ dirty, blocked: decide.isPending, onClose });
  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>
            {kind === "approve" ? t("config:egress.approveTitle") : t("config:egress.rejectTitle")}
          </DialogTitle>
          <DialogDescription>
            {t("config:egress.decisionSummary", { target: original, project: projectName })}
          </DialogDescription>
        </DialogHeader>
        <FieldGroup>
          {error ? <ErrorAlert error={error} /> : null}
          <p className="rounded-md bg-muted p-2 text-xs">{req.reason}</p>
          {kind === "approve" ? (
            <>
              {reqExpired ? (
                <Alert variant="destructive">
                  <TriangleAlertIcon />
                  <AlertDescription>{t("config:egress.requestExpiredWarning")}</AlertDescription>
                </Alert>
              ) : null}
              {req.private ? (
                <Alert variant="destructive">
                  <TriangleAlertIcon />
                  <AlertDescription>{t("config:egress.privateWarning")}</AlertDescription>
                </Alert>
              ) : null}
              <Field data-invalid={kindOf === null}>
                <FieldLabel htmlFor="approve-target">{t("config:egress.fields.target")}</FieldLabel>
                <Input
                  id="approve-target"
                  className="font-mono"
                  value={target}
                  onChange={(e) => setTarget(e.target.value)}
                />
                <FieldDescription>{t("config:egress.narrowHelp")}</FieldDescription>
                {kindOf === null ? (
                  <FieldError>{t("config:egress.invalidTarget")}</FieldError>
                ) : null}
              </Field>
              <div className="grid grid-cols-2 gap-3">
                <Field data-invalid={ports === null}>
                  <FieldLabel htmlFor="approve-ports">{t("config:egress.fields.ports")}</FieldLabel>
                  <Input
                    id="approve-ports"
                    placeholder="80, 443"
                    value={portsText}
                    onChange={(e) => setPortsText(e.target.value)}
                  />
                  {ports === null ? (
                    <FieldError>{t("config:egress.invalidPorts")}</FieldError>
                  ) : null}
                </Field>
                <Field data-invalid={expiresError !== null}>
                  <FieldLabel htmlFor="approve-expires">
                    {t("config:egress.fields.expires")}
                  </FieldLabel>
                  <Input
                    id="approve-expires"
                    type="datetime-local"
                    max={initialExpires || undefined}
                    value={expires}
                    onChange={(e) => setExpires(e.target.value)}
                  />
                  <FieldDescription>
                    {t("config:egress.expiresTimeZoneHelp", { timeZone })}
                  </FieldDescription>
                  {expiresError ? <FieldError>{expiresError}</FieldError> : null}
                </Field>
              </div>
              <Field orientation="horizontal">
                <Switch id="approve-tenant" checked={toTenant} onCheckedChange={setToTenant} />
                <FieldLabel htmlFor="approve-tenant">{t("config:egress.toTenant")}</FieldLabel>
              </Field>
            </>
          ) : (
            <Field>
              <FieldLabel htmlFor="reject-reason">{t("config:egress.rejectReason")}</FieldLabel>
              <Textarea
                id="reject-reason"
                rows={3}
                maxLength={1000}
                value={reason}
                onChange={(e) => setReason(e.target.value)}
              />
            </Field>
          )}
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline" disabled={decide.isPending} onClick={guard.requestClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button
            variant={kind === "reject" ? "destructive" : "default"}
            disabled={!valid || decide.isPending}
            onClick={() => {
              setError(null);
              decide.mutate(undefined, { onError: setError });
            }}
          >
            {decide.isPending ? <Spinner data-icon="inline-start" /> : null}
            {kind === "approve" ? t("config:egress.approve") : t("config:egress.reject")}
          </Button>
        </DialogFooter>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
