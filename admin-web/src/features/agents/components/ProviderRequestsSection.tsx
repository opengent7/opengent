import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { InboxIcon, RotateCcwIcon, SearchIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Checkbox } from "~/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
} from "~/components/ui/field";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { Textarea } from "~/components/ui/textarea";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import {
  providerRequestKeys,
  providerRequestsQuery,
  type ProviderRequestStatusFilter,
  tenantAgentKeys,
  tenantProviderKeys,
  tenantProvidersQuery,
} from "~/features/agents/api";
import { configKeys } from "~/features/config/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useMemberNames } from "~/features/projects/api";
import { tenantKeys, tenantProjectsQuery, tenantQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useCursorPage } from "~/hooks/useCursorPage";
import { formatRelative } from "~/lib/format";

type ProviderEnableRequest = components["schemas"]["ProviderEnableRequest"];
type ApproveProviderEnableRequest = components["schemas"]["ApproveProviderEnableRequest"];
type TenantSecurityPolicy = components["schemas"]["TenantSecurityPolicy"];

type ProviderRequestsSectionProps = {
  tenant: string;
};

const ALL_PROJECTS = "__all__";

const STATUS_FILTERS: readonly ProviderRequestStatusFilter[] = [
  "pending",
  "approved",
  "rejected",
  "all",
];

function providerCode(req: Pick<ProviderEnableRequest, "driver" | "acp_key">): string {
  return req.acp_key ? `${req.driver}/${req.acp_key}` : req.driver;
}

export function ProviderRequestsSection({ tenant }: ProviderRequestsSectionProps) {
  return <ProviderRequestsScope key={tenant} tenant={tenant} />;
}

function ProviderRequestsScope({ tenant }: ProviderRequestsSectionProps) {
  const { t } = useTranslation("agents");
  const [status, setStatus] = useState<ProviderRequestStatusFilter>("pending");
  const [projectId, setProjectId] = useState<string | undefined>(undefined);
  const [projectFilterOpened, setProjectFilterOpened] = useState(false);
  const tenantRes = useQuery({
    ...tenantQuery(tenant),
    retry: false,
  });

  const tenantData = tenantRes.data;
  const allowMemberRequests = tenantData?.security_policy.allow_member_provider_requests ?? true;

  const updateAllowRequests = useApiMutation({
    mutationFn: (checked: boolean) => {
      const targetTenant = tenantData?.slug ?? tenant;
      const body: TenantSecurityPolicy = {
        ...(tenantData?.security_policy ?? {
          min_sandbox_level: "standard",
          allow_member_capabilities: true,
        }),
        allow_member_provider_requests: checked,
      };
      return api.tenants.setSecurityPolicy({
        path: { tenant: targetTenant },
        body,
      });
    },
    invalidate: [
      tenantKeys.detail(tenant),
      ...(tenantData && tenantData.slug !== tenant ? [tenantKeys.detail(tenantData.slug)] : []),
    ],
    success: t("providerRequests.allowMemberRequestsSaved"),
  });

  return (
    <Card data-testid="provider-requests-section">
      <CardHeader>
        <CardTitle>{t("providerRequests.title")}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        {tenantData ? (
          <div className="rounded-lg bg-muted/30 p-3">
            <Field orientation="horizontal">
              <Switch
                id="tenant-allow-member-provider-requests"
                checked={allowMemberRequests}
                disabled={updateAllowRequests.isPending}
                onCheckedChange={(checked) => updateAllowRequests.mutate(checked)}
              />
              <FieldContent>
                <FieldLabel htmlFor="tenant-allow-member-provider-requests">
                  {t("providerRequests.allowMemberRequests")}
                </FieldLabel>
                <FieldDescription>{t("providerRequests.allowMemberRequestsHelp")}</FieldDescription>
              </FieldContent>
            </Field>
          </div>
        ) : null}

        <ProviderRequestsTableContent
          key={`${tenant}\u0000${projectId ?? ""}\u0000${status}`}
          tenant={tenant}
          status={status}
          projectId={projectId}
          projectFilterOpened={projectFilterOpened}
          onProjectFilterOpen={() => setProjectFilterOpened(true)}
          onStatusChange={setStatus}
          onProjectIdChange={setProjectId}
        />
      </CardContent>
    </Card>
  );
}

type ProviderRequestsTableContentProps = {
  tenant: string;
  status: ProviderRequestStatusFilter;
  projectId?: string;
  projectFilterOpened: boolean;
  onProjectFilterOpen: () => void;
  onStatusChange: (status: ProviderRequestStatusFilter) => void;
  onProjectIdChange: (projectId?: string) => void;
};

function ProviderRequestsTableContent({
  tenant,
  status,
  projectId,
  projectFilterOpened,
  onProjectFilterOpen,
  onStatusChange,
  onProjectIdChange,
}: ProviderRequestsTableContentProps) {
  const { t } = useTranslation(["agents", "common"]);
  const [cursor, setCursor] = useState<string | undefined>(undefined);
  const queryStatus = status === "all" ? undefined : status;
  const query = useQuery(
    providerRequestsQuery(tenant, queryStatus, { project_id: projectId, cursor }),
  );
  const items = query.data?.items ?? [];
  const pagination = useCursorPage(
    cursor,
    setCursor,
    query.data?.next_page_token,
    query.isPlaceholderData,
    { list: "provider_requests", tenant, status, projectId },
  );
  const providers = useQuery({
    ...tenantProvidersQuery(tenant),
    enabled: items.length > 0,
  });
  const projects = useQuery({
    ...tenantProjectsQuery(tenant),
    enabled: items.length > 0 || Boolean(projectId) || projectFilterOpened,
  });
  const members = useMemberNames(
    tenant,
    items.map((r) => r.requested_by),
  );
  const [approving, setApproving] = useState<ProviderEnableRequest | null>(null);
  const [rejecting, setRejecting] = useState<ProviderEnableRequest | null>(null);

  const projectItems = projects.data ?? [];
  const providerNameByKey = new Map(
    (providers.data?.items ?? []).map((p) => [
      `${p.driver}\u0000${p.acp_key ?? ""}`,
      p.display_name,
    ]),
  );
  const projectNameById = new Map(projectItems.map((p) => [p.id, p.name]));
  const showProjectFilter = Boolean(projectId) || !projects.isSuccess || projectItems.length > 0;
  const projectOptions = [
    { value: ALL_PROJECTS, label: t("agents:providerRequests.fields.allProjects") },
    ...(projectId && !projectNameById.has(projectId)
      ? [{ value: projectId, label: projectId }]
      : []),
    ...projectItems.map((p) => ({ value: p.id, label: p.name })),
  ];
  const providerLabel = (req: Pick<ProviderEnableRequest, "driver" | "acp_key">) =>
    providerNameByKey.get(`${req.driver}\u0000${req.acp_key ?? ""}`) ?? providerCode(req);
  const projectName = (id: string) => projectNameById.get(id) ?? id;

  const columns: ColumnDef<ProviderEnableRequest>[] = [
    {
      id: "provider",
      header: t("agents:providerRequests.fields.provider"),
      cell: ({ row }) => {
        const req = row.original;
        const label = providerLabel(req);
        const code = providerCode(req);
        return (
          <div className="flex flex-col gap-1">
            <span className="font-medium text-foreground">{label}</span>
            <Badge variant="outline" className="w-fit font-mono text-xs">
              {code}
            </Badge>
          </div>
        );
      },
    },
    {
      id: "mode",
      header: t("agents:providerRequests.fields.mode"),
      cell: ({ row }) => (
        <Badge
          variant="ghost"
          className={
            row.original.requested_mode === "personal_login"
              ? "bg-warning/10 text-warning-foreground"
              : "bg-info/10 text-info-foreground"
          }
        >
          {t(`agents:providerRequests.modes.${row.original.requested_mode}`)}
        </Badge>
      ),
    },
    {
      id: "project",
      header: t("agents:providerRequests.fields.project"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          <span>{projectName(row.original.project_id)}</span>
          <span className="text-xs text-muted-foreground">
            {members.name(row.original.requested_by)} / {formatRelative(row.original.created_at)}
          </span>
        </div>
      ),
    },
    {
      id: "reason",
      header: t("agents:providerRequests.fields.reason"),
      cell: ({ row }) => <span className="line-clamp-2 max-w-72">{row.original.reason}</span>,
    },
    {
      id: "decision",
      header: t("agents:providerRequests.fields.decision"),
      cell: ({ row }) => {
        const req = row.original;
        return (
          <div className="flex flex-col gap-1">
            <StatusBadge kind="approvalRequest" status={req.status} className="w-fit" />
            {req.decision_reason ? (
              <span className="text-xs text-muted-foreground">{req.decision_reason}</span>
            ) : null}
            {req.applied_egress_rule_ids.length > 0 ? (
              <span className="text-xs text-muted-foreground">
                {t("agents:providerRequests.appliedEgressCount", {
                  count: req.applied_egress_rule_ids.length,
                })}
              </span>
            ) : null}
          </div>
        );
      },
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      meta: { className: "w-36 text-right" },
      cell: ({ row }) =>
        row.original.status === "pending" ? (
          <div className="flex justify-end gap-1">
            <Button size="sm" variant="outline" onClick={() => setRejecting(row.original)}>
              {t("agents:providerRequests.reject")}
            </Button>
            <Button size="sm" onClick={() => setApproving(row.original)}>
              {t("agents:providerRequests.approve")}
            </Button>
          </div>
        ) : null,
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
              aria-label={t("agents:providerRequests.fields.status")}
              value={[status]}
              onValueChange={(v) => {
                if (v[0]) onStatusChange(v[0] as ProviderRequestStatusFilter);
              }}
            >
              {STATUS_FILTERS.map((s) => (
                <ToggleGroupItem key={s} value={s}>
                  {t(`agents:providerRequests.statuses.${s}`)}
                </ToggleGroupItem>
              ))}
            </ToggleGroup>
            {showProjectFilter ? (
              <OptionSelect
                className="w-44"
                label={t("agents:providerRequests.fields.projectFilter")}
                value={projectId ?? ALL_PROJECTS}
                options={projectOptions}
                searchable
                loading={projects.isFetching}
                onOpenChange={(open) => {
                  if (!open) return;
                  onProjectFilterOpen();
                  if (projects.isError && !projects.isFetching) {
                    void projects.refetch({ cancelRefetch: false });
                  }
                }}
                onChange={(v) => onProjectIdChange(v === ALL_PROJECTS ? undefined : v)}
              />
            ) : null}
            {projectId ? (
              <Button variant="ghost" size="sm" onClick={() => onProjectIdChange(undefined)}>
                <RotateCcwIcon data-icon="inline-start" />
                {t("common:actions.resetFilters")}
              </Button>
            ) : null}
          </div>
        }
        empty={
          projectId
            ? {
                icon: SearchIcon,
                title: t("common:table.noMatch"),
                description: t("common:table.noMatchDescription"),
                action: (
                  <Button variant="outline" size="sm" onClick={() => onProjectIdChange(undefined)}>
                    {t("common:actions.resetFilters")}
                  </Button>
                ),
              }
            : { icon: InboxIcon, title: t(`agents:providerRequests.empty.${status}`) }
        }
      />

      {approving ? (
        <ApproveProviderRequestDialog
          tenant={tenant}
          req={approving}
          providerName={providerLabel(approving)}
          projectName={projectName(approving.project_id)}
          onClose={() => setApproving(null)}
        />
      ) : null}

      {rejecting ? (
        <RejectProviderRequestDialog
          tenant={tenant}
          req={rejecting}
          providerName={providerLabel(rejecting)}
          onClose={() => setRejecting(null)}
        />
      ) : null}
    </>
  );
}

type ApproveDialogProps = {
  tenant: string;
  req: ProviderEnableRequest;
  providerName: string;
  projectName: string;
  onClose: () => void;
};

function ApproveProviderRequestDialog({
  tenant,
  req,
  providerName,
  projectName,
  onClose,
}: ApproveDialogProps) {
  const { t } = useTranslation(["agents", "common"]);
  const isPersonalLogin = req.requested_mode === "personal_login";
  const presetDomains = req.egress_preset_domains ?? [];
  const hasPresetDomains = isPersonalLogin && presetDomains.length > 0;
  const [applyEgressPreset, setApplyEgressPreset] = useState(true);
  const [egressToTenant, setEgressToTenant] = useState(false);
  const [decisionReason, setDecisionReason] = useState("");
  const [error, setError] = useState<unknown>(null);

  const approve = useApiMutation({
    mutationFn: () => {
      const body: ApproveProviderEnableRequest = {};
      if (hasPresetDomains) {
        body.apply_egress_preset = applyEgressPreset;
        if (applyEgressPreset) {
          body.egress_to_tenant = egressToTenant;
        }
      }
      if (decisionReason.trim()) {
        body.decision_reason = decisionReason.trim();
      }
      return api.providers.approveRequest({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { provider_request: req.id },
        body,
      });
    },
    invalidate: [
      providerRequestKeys.all(tenant),
      tenantProviderKeys.all(tenant),
      tenantAgentKeys.all(tenant),
      tenantKeys.detail(tenant),
      configKeys.egress(tenant),
    ],
    success: t("agents:providerRequests.approved"),
    onSuccess: onClose,
    toastError: false,
  });

  return (
    <Dialog open onOpenChange={(o) => !o && !approve.isPending && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{t("agents:providerRequests.approveDialog.title")}</DialogTitle>
          <DialogDescription>
            {t("agents:providerRequests.approveDialog.description", {
              provider: providerName,
              mode: t(`agents:providerRequests.modes.${req.requested_mode}`),
            })}
          </DialogDescription>
        </DialogHeader>
        <FieldGroup>
          {error ? <ErrorAlert error={error} /> : null}

          <dl className="grid grid-cols-[6rem_1fr] items-center gap-x-3 gap-y-2 rounded-md bg-muted/30 p-3 text-xs">
            <dt className="text-muted-foreground">
              {t("agents:providerRequests.approveDialog.driver")}
            </dt>
            <dd className="flex flex-wrap items-center gap-2">
              <span className="font-medium text-foreground">{providerName}</span>
              <Badge variant="outline" className="font-mono">
                {req.driver}
              </Badge>
            </dd>
            {req.acp_key ? (
              <>
                <dt className="text-muted-foreground">
                  {t("agents:providerRequests.approveDialog.acpKey")}
                </dt>
                <dd className="font-mono">{req.acp_key}</dd>
              </>
            ) : null}
            <dt className="text-muted-foreground">
              {t("agents:providerRequests.approveDialog.mode")}
            </dt>
            <dd>
              <Badge variant="outline">
                {t(`agents:providerRequests.modes.${req.requested_mode}`)}
              </Badge>
            </dd>
          </dl>

          <div className="flex flex-col gap-1">
            <span className="text-xs font-medium text-muted-foreground">
              {t("agents:providerRequests.approveDialog.applicantReason")}
            </span>
            <p className="rounded-md bg-muted p-2.5 text-xs">{req.reason}</p>
          </div>

          {hasPresetDomains ? (
            <div className="flex flex-col gap-3 rounded-lg bg-muted/25 p-3">
              <div className="flex flex-col gap-1.5">
                <span className="text-xs font-medium text-foreground">
                  {t("agents:providerRequests.approveDialog.egressPresetTitle")}
                </span>
                <ul data-testid="approve-egress-preset-domains" className="flex flex-wrap gap-1.5">
                  {presetDomains.map((domain) => (
                    <li key={domain}>
                      <Badge variant="outline" className="font-mono">
                        {domain}
                      </Badge>
                    </li>
                  ))}
                </ul>
              </div>

              <Field orientation="horizontal">
                <Checkbox
                  id="approve-apply-egress-preset"
                  checked={applyEgressPreset}
                  disabled={approve.isPending}
                  onCheckedChange={(checked) => setApplyEgressPreset(checked === true)}
                />
                <FieldContent>
                  <FieldLabel htmlFor="approve-apply-egress-preset">
                    {t("agents:providerRequests.approveDialog.applyEgressPreset")}
                  </FieldLabel>
                  <FieldDescription>
                    {t("agents:providerRequests.approveDialog.applyEgressPresetHelp")}
                  </FieldDescription>
                </FieldContent>
              </Field>

              {applyEgressPreset ? (
                <Field>
                  <FieldLabel>
                    {t("agents:providerRequests.approveDialog.egressScopeLabel")}
                  </FieldLabel>
                  <ToggleGroup
                    variant="outline"
                    size="sm"
                    aria-label={t("agents:providerRequests.approveDialog.egressScopeLabel")}
                    value={[egressToTenant ? "tenant" : "project"]}
                    onValueChange={(v) => {
                      if (v[0] === "tenant") setEgressToTenant(true);
                      else if (v[0] === "project") setEgressToTenant(false);
                    }}
                  >
                    <ToggleGroupItem value="project" disabled={approve.isPending}>
                      {t("agents:providerRequests.approveDialog.egressScopeProject")}
                    </ToggleGroupItem>
                    <ToggleGroupItem value="tenant" disabled={approve.isPending}>
                      {t("agents:providerRequests.approveDialog.egressScopeTenant")}
                    </ToggleGroupItem>
                  </ToggleGroup>
                  <FieldDescription>
                    {egressToTenant
                      ? t("agents:providerRequests.approveDialog.egressToTenantHelpOn")
                      : t("agents:providerRequests.approveDialog.egressToTenantHelpOff", {
                          project: projectName,
                        })}
                  </FieldDescription>
                </Field>
              ) : null}
            </div>
          ) : null}

          <Field>
            <FieldLabel htmlFor="approve-decision-reason">
              {t("agents:providerRequests.approveDialog.decisionReason")}
            </FieldLabel>
            <Textarea
              id="approve-decision-reason"
              rows={2}
              maxLength={1000}
              placeholder={t("agents:providerRequests.approveDialog.decisionReasonPlaceholder")}
              value={decisionReason}
              disabled={approve.isPending}
              onChange={(e) => setDecisionReason(e.target.value)}
            />
          </Field>
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline" disabled={approve.isPending} onClick={onClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button
            disabled={approve.isPending}
            onClick={() => {
              setError(null);
              approve.mutate(undefined, { onError: setError });
            }}
          >
            {approve.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("agents:providerRequests.approve")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

type RejectDialogProps = {
  tenant: string;
  req: ProviderEnableRequest;
  providerName: string;
  onClose: () => void;
};

function RejectProviderRequestDialog({ tenant, req, providerName, onClose }: RejectDialogProps) {
  const { t } = useTranslation(["agents", "common"]);
  const [reason, setReason] = useState("");
  const [touched, setTouched] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const reasonInvalid = touched && reason.trim() === "";

  const reject = useApiMutation({
    mutationFn: () =>
      api.providers.rejectRequest({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { provider_request: req.id },
        body: { reason: reason.trim() },
      }),
    invalidate: [providerRequestKeys.all(tenant)],
    success: t("agents:providerRequests.rejected"),
    onSuccess: onClose,
    toastError: false,
  });

  return (
    <Dialog open onOpenChange={(o) => !o && !reject.isPending && onClose()}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{t("agents:providerRequests.rejectDialog.title")}</DialogTitle>
          <DialogDescription>
            {t("agents:providerRequests.rejectDialog.description", {
              provider: providerName,
              mode: t(`agents:providerRequests.modes.${req.requested_mode}`),
            })}
          </DialogDescription>
        </DialogHeader>
        <FieldGroup>
          {error ? <ErrorAlert error={error} /> : null}
          <p className="rounded-md bg-muted p-2.5 text-xs">{req.reason}</p>
          <Field data-invalid={reasonInvalid || undefined}>
            <FieldLabel htmlFor="reject-provider-request-reason">
              {t("agents:providerRequests.rejectDialog.reasonLabel")}
              <span aria-hidden="true" className="text-destructive">
                {" "}
                *
              </span>
            </FieldLabel>
            <Textarea
              id="reject-provider-request-reason"
              rows={3}
              maxLength={1000}
              required
              aria-invalid={reasonInvalid || undefined}
              placeholder={t("agents:providerRequests.rejectDialog.reasonPlaceholder")}
              value={reason}
              disabled={reject.isPending}
              onBlur={() => setTouched(true)}
              onChange={(e) => {
                setReason(e.target.value);
                if (!touched) setTouched(true);
              }}
            />
            {reasonInvalid ? (
              <FieldError>{t("agents:providerRequests.rejectDialog.reasonRequired")}</FieldError>
            ) : null}
          </Field>
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline" disabled={reject.isPending} onClick={onClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button
            variant="destructive"
            disabled={reason.trim() === "" || reject.isPending}
            onClick={() => {
              setTouched(true);
              if (reason.trim() === "") return;
              setError(null);
              reject.mutate(undefined, { onError: setError });
            }}
          >
            {reject.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("agents:providerRequests.reject")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
