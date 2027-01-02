import { useQuery } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import {
  FlaskConicalIcon,
  PencilIcon,
  PlusIcon,
  ShieldCheckIcon,
  Trash2Icon,
} from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { LazyDeferredDialog, LazyPanelBoundary } from "~/components/LazyPanelBoundary";
import { PageHeader } from "~/components/PageHeader";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "~/components/ui/empty";
import { Skeleton } from "~/components/ui/skeleton";
import { Switch } from "~/components/ui/switch";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "~/components/ui/table";
import { useCan } from "~/features/access/useCan";
import {
  allGatewayProvidersQuery,
  allRouteGroupsQuery,
  gatewayPoliciesQuery,
  type GatewayPolicy,
  modelGatewayKeys,
} from "~/features/model-gateway/api";
import { GatewayDisabledNotice } from "~/features/model-gateway/components/GatewayDisabledNotice";
import { GatewaySettingsButton } from "~/features/model-gateway/components/GatewaySettingsDrawer";
import { PolicyActionBadges } from "~/features/model-gateway/components/PolicyActionBadges";
import { PolicyDialog } from "~/features/model-gateway/components/PolicyDialog";
import { POLICIES_TABS, type PoliciesTab } from "~/features/model-gateway/search";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useMeasuredVirtualWindow } from "~/hooks/useMeasuredVirtualWindow";

const POLICIES_VIRTUAL_THRESHOLD = 50;
const POLICIES_ROW_HEIGHT = 64;
const EMPTY_POLICIES: readonly GatewayPolicy[] = [];

const loadPolicySimulatorSheet = () =>
  import("~/features/model-gateway/components/PolicySimulatorSheet").then((m) => ({
    default: m.PolicySimulatorSheet,
  }));

const loadPIIMaskingSection = () =>
  import("~/features/model-gateway/components/PIIMaskingPage").then((m) => ({
    default: m.PIIMaskingSection,
  }));

type PoliciesPageProps = {
  tenant: string;
  cursor?: string;
  tab?: PoliciesTab;
  onTabChange?: (tab: PoliciesTab) => void;
};

export function PoliciesPage({ tenant, cursor, tab, onTabChange }: PoliciesPageProps) {
  const { t } = useTranslation(["modelGateway", "nav", "common"]);
  const canRead = useCan("model_gateway_policy.read");
  const canManage = useCan("model_gateway.manage");
  const navigate = useNavigate();
  const setCursor = (c: string | undefined) =>
    void navigate({ to: ".", search: (prev) => ({ ...prev, cursor: c }), replace: true });
  const [localTab, setLocalTab] = useState<PoliciesTab>("rules");
  const [piiDirty, setPiiDirty] = useState(false);
  const [pendingTab, setPendingTab] = useState<PoliciesTab | null>(null);
  const activeTab: PoliciesTab = canManage ? (tab ?? localTab) : "rules";
  const commitTab = (next: PoliciesTab) => {
    setLocalTab(next);
    onTabChange?.(next);
  };
  const setTab = (next: PoliciesTab) => {
    if (next === activeTab) return;
    if (activeTab === "pii" && piiDirty) {
      setPendingTab(next);
      return;
    }
    commitTab(next);
  };

  const [editing, setEditing] = useState<GatewayPolicy | "new" | null>(null);
  const [deleting, setDeleting] = useState<GatewayPolicy | null>(null);
  const [simOpen, setSimOpen] = useState(false);

  const needsEditRefs = Boolean(editing);
  const query = useQuery({
    ...gatewayPoliciesQuery(tenant, cursor),
    enabled: canRead && activeTab === "rules",
  });
  const policyItems = query.data?.items ?? EMPTY_POLICIES;
  const hasPolicyProjects = policyItems.some((p) => (p.conditions.project_ids?.length ?? 0) > 0);
  const projectsQuery = useQuery({
    ...tenantProjectsQuery(tenant),
    enabled: canRead && ((activeTab === "rules" && hasPolicyProjects) || needsEditRefs),
  });
  const providersQuery = useQuery({
    ...allGatewayProvidersQuery(tenant),
    enabled: canManage && needsEditRefs,
  });
  const routeGroupsQuery = useQuery({
    ...allRouteGroupsQuery(tenant),
    enabled: canManage && needsEditRefs,
  });

  const pagination = useCursorPage(
    cursor,
    setCursor,
    query.data?.next_page_token,
    query.isPlaceholderData,
    { list: "model_gateway_policies", tenant },
  );

  const toggleMutation = useApiMutation({
    mutationFn: ({ id, enabled }: { id: string; enabled: boolean }) =>
      api.modelGatewayPolicies.update({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { policy: id },
        body: { enabled },
      }),
    invalidate: [modelGatewayKeys.policies(tenant)],
    success: (_, vars) =>
      t(
        vars.enabled
          ? "modelGateway:policies.toast.toggledOn"
          : "modelGateway:policies.toast.toggledOff",
      ),
  });

  const deleteMutation = useApiMutation({
    mutationFn: (id: string) =>
      api.modelGatewayPolicies.delete({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { policy: id },
      }),
    invalidate: [modelGatewayKeys.policies(tenant)],
    success: () => t("modelGateway:policies.toast.deleted"),
    onSuccess: () => setDeleting(null),
  });

  if (!canRead) {
    return (
      <div className="flex flex-col gap-6">
        <PageHeader title={t("nav:items.modelGatewayPolicies")} />
        <Alert>
          <AlertDescription>{t("modelGateway:gate.description")}</AlertDescription>
        </Alert>
      </div>
    );
  }

  const projects = projectsQuery.data ?? [];
  const projectNameMap = new Map(projects.map((p) => [p.id, p.name]));
  const providers = providersQuery.data ?? [];
  const routeGroups = routeGroupsQuery.data ?? [];

  const rulesContent = query.isPending ? (
    <div className="flex flex-col gap-3" aria-busy="true" data-testid="policies-loading">
      {[0, 1, 2].map((i) => (
        <Skeleton key={i} className="h-14" />
      ))}
    </div>
  ) : query.isError ? (
    <ErrorAlert error={query.error} />
  ) : query.data.items.length === 0 ? (
    <Empty>
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <ShieldCheckIcon />
        </EmptyMedia>
        <EmptyTitle>{t("modelGateway:policies.empty.title")}</EmptyTitle>
        <EmptyDescription>{t("modelGateway:policies.empty.description")}</EmptyDescription>
      </EmptyHeader>
      {canManage ? (
        <EmptyContent>
          <Button onClick={() => setEditing("new")}>
            <PlusIcon className="mr-1.5 size-4" />
            {t("modelGateway:policies.actions.create")}
          </Button>
        </EmptyContent>
      ) : null}
    </Empty>
  ) : (
    <div className="flex flex-col gap-4">
      <PoliciesTable
        items={policyItems}
        canManage={canManage}
        projectNameMap={projectNameMap}
        togglePending={toggleMutation.isPending}
        onToggle={(id, enabled) => toggleMutation.mutate({ id, enabled })}
        onEdit={setEditing}
        onDelete={setDeleting}
      />

      {pagination.hasPrev || pagination.hasNext ? (
        <div className="flex items-center justify-end gap-2 pt-1">
          <Button
            variant="outline"
            size="sm"
            disabled={!pagination.hasPrev || query.isFetching}
            onClick={pagination.onPrev}
          >
            {t("common:table.prev")}
          </Button>
          <Button
            variant="outline"
            size="sm"
            disabled={!pagination.hasNext || query.isFetching}
            onClick={pagination.onNext}
          >
            {t("common:table.next")}
          </Button>
        </div>
      ) : null}
    </div>
  );

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.modelGatewayPolicies")}
        actions={
          <div className="flex flex-wrap items-center gap-2">
            {canManage ? <GatewaySettingsButton tenant={tenant} focusSection="protection" /> : null}
            {activeTab === "rules" ? (
              <>
                <Button variant="outline" onClick={() => setSimOpen(true)}>
                  <FlaskConicalIcon className="mr-1.5 size-4" />
                  {t("modelGateway:policies.actions.simulate")}
                </Button>
                {canManage ? (
                  <Button onClick={() => setEditing("new")}>
                    <PlusIcon className="mr-1.5 size-4" />
                    {t("modelGateway:policies.actions.create")}
                  </Button>
                ) : null}
              </>
            ) : null}
          </div>
        }
      />

      {canManage ? <GatewayDisabledNotice tenant={tenant} /> : null}

      {!canManage ? (
        <Alert>
          <AlertDescription>{t("modelGateway:policies.readOnlyNotice")}</AlertDescription>
        </Alert>
      ) : null}

      {canManage ? (
        <Tabs value={activeTab} onValueChange={(v) => setTab(v as PoliciesTab)}>
          <TabsList variant="line">
            {POLICIES_TABS.map((x) => (
              <TabsTrigger key={x} value={x}>
                {t(`modelGateway:gatewaySettings.policyTabs.${x}`)}
              </TabsTrigger>
            ))}
          </TabsList>
          <TabsContent value="rules" className="pt-4">
            {rulesContent}
          </TabsContent>
          <TabsContent value="pii" className="pt-4">
            {activeTab === "pii" ? (
              <LazyPanelBoundary
                load={loadPIIMaskingSection}
                componentProps={{ tenant, onDirtyChange: setPiiDirty }}
              />
            ) : null}
          </TabsContent>
        </Tabs>
      ) : (
        rulesContent
      )}

      {editing ? (
        <PolicyDialog
          tenant={tenant}
          policy={editing === "new" ? null : editing}
          projects={projects}
          providers={providers}
          routeGroups={routeGroups}
          refsReady={{
            projects: projectsQuery.isSuccess,
            providers: providersQuery.isSuccess,
            routeGroups: routeGroupsQuery.isSuccess,
          }}
          refsError={projectsQuery.isError || providersQuery.isError || routeGroupsQuery.isError}
          onClose={() => setEditing(null)}
        />
      ) : null}

      {simOpen ? (
        <LazyDeferredDialog
          load={loadPolicySimulatorSheet}
          componentProps={{
            tenant,
            canManage,
            projects: projectsQuery.data,
            routeGroups: routeGroupsQuery.data,
            onClose: () => setSimOpen(false),
          }}
          onClose={() => setSimOpen(false)}
        />
      ) : null}

      {deleting ? (
        <ConfirmDialog
          open
          onOpenChange={(open) => {
            if (!open) setDeleting(null);
          }}
          title={t("modelGateway:policies.deleteConfirm.title", { name: deleting.name })}
          description={t("modelGateway:policies.deleteConfirm.description")}
          confirmLabel={t("modelGateway:policies.actions.delete")}
          destructive
          onConfirm={async () => {
            await deleteMutation.mutateAsync(deleting.id);
          }}
        />
      ) : null}

      <ConfirmDialog
        open={pendingTab !== null}
        onOpenChange={(open) => {
          if (!open) setPendingTab(null);
        }}
        title={t("common:unsavedChanges.title")}
        description={t("common:unsavedChanges.description")}
        confirmLabel={t("common:unsavedChanges.discard")}
        destructive
        onConfirm={async () => {
          const target = pendingTab;
          setPendingTab(null);
          setPiiDirty(false);
          if (target) commitTab(target);
        }}
      />
    </div>
  );
}

type PoliciesTableProps = {
  items: readonly GatewayPolicy[];
  canManage: boolean;
  projectNameMap: ReadonlyMap<string, string>;
  togglePending: boolean;
  onToggle: (id: string, enabled: boolean) => void;
  onEdit: (policy: GatewayPolicy) => void;
  onDelete: (policy: GatewayPolicy) => void;
};

function PoliciesTable({
  items,
  canManage,
  projectNameMap,
  togglePending,
  onToggle,
  onEdit,
  onDelete,
}: PoliciesTableProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const colSpan = canManage ? 7 : 6;
  const { scrollerRef, measureRow, isVirtualized, virtualWindow } =
    useMeasuredVirtualWindow<HTMLDivElement>({
      totalCount: items.length,
      estimatedRowHeight: POLICIES_ROW_HEIGHT,
      threshold: POLICIES_VIRTUAL_THRESHOLD,
      resetKey: items,
    });
  const startOffset = virtualWindow?.startIndex ?? 0;
  const renderedItems = virtualWindow
    ? items.slice(virtualWindow.startIndex, virtualWindow.endIndex)
    : items;

  return (
    <div className="rounded-lg border border-border bg-card">
      <Table
        containerRef={scrollerRef}
        containerClassName={isVirtualized ? "max-h-[70vh] overflow-y-auto" : undefined}
        aria-rowcount={isVirtualized ? items.length + 1 : undefined}
      >
        <TableHeader
          className={isVirtualized ? "sticky top-0 z-10 bg-muted in-surface:bg-card" : undefined}
        >
          <TableRow aria-rowindex={isVirtualized ? 1 : undefined}>
            <TableHead className="w-20">{t("modelGateway:policies.table.priority")}</TableHead>
            <TableHead>{t("modelGateway:policies.table.name")}</TableHead>
            <TableHead className="w-36">{t("modelGateway:policies.table.mode")}</TableHead>
            <TableHead>{t("modelGateway:policies.table.conditions")}</TableHead>
            <TableHead>{t("modelGateway:policies.table.actions")}</TableHead>
            <TableHead className="w-20">{t("modelGateway:policies.table.enabled")}</TableHead>
            {canManage ? (
              <TableHead className="w-28 text-right">
                {t("modelGateway:policies.table.ops")}
              </TableHead>
            ) : null}
          </TableRow>
        </TableHeader>
        <TableBody>
          {virtualWindow && virtualWindow.topSpacer > 0 ? (
            <tr aria-hidden="true" data-slot="table-spacer">
              <td
                colSpan={colSpan}
                style={{ height: virtualWindow.topSpacer, padding: 0, border: 0 }}
              />
            </tr>
          ) : null}
          {renderedItems.map((p, i) => (
            <TableRow
              key={p.id}
              ref={isVirtualized ? measureRow : undefined}
              data-virtual-index={isVirtualized ? startOffset + i : undefined}
              aria-rowindex={isVirtualized ? startOffset + i + 2 : undefined}
            >
              <TableCell className="font-mono text-xs tabular-nums">
                <Badge variant="outline">
                  {t("modelGateway:policies.table.priorityBadge", { priority: p.priority })}
                </Badge>
              </TableCell>
              <TableCell>
                <div className="flex flex-col gap-0.5">
                  <span className="font-medium text-foreground">{p.name}</span>
                  {p.description ? (
                    <span className="text-xs text-muted-foreground">{p.description}</span>
                  ) : null}
                </div>
              </TableCell>
              <TableCell>
                <Badge variant={p.mode === "enforce" ? "default" : "secondary"}>
                  {t(`modelGateway:policies.modes.${p.mode}`)}
                </Badge>
              </TableCell>
              <TableCell>
                <ConditionPills policy={p} projectNames={projectNameMap} />
              </TableCell>
              <TableCell>
                <ActionPills policy={p} />
              </TableCell>
              <TableCell>
                <Switch
                  checked={p.enabled}
                  disabled={!canManage || togglePending}
                  aria-label={p.name}
                  onCheckedChange={(checked) => onToggle(p.id, checked)}
                />
              </TableCell>
              {canManage ? (
                <TableCell className="text-right">
                  <div className="flex items-center justify-end gap-1">
                    <Button
                      variant="ghost"
                      size="icon-sm"
                      aria-label={t("modelGateway:policies.actions.edit")}
                      onClick={() => onEdit(p)}
                    >
                      <PencilIcon className="size-4" />
                    </Button>
                    <Button
                      variant="ghost"
                      size="icon-sm"
                      aria-label={t("modelGateway:policies.actions.delete")}
                      onClick={() => onDelete(p)}
                    >
                      <Trash2Icon className="size-4 text-destructive" />
                    </Button>
                  </div>
                </TableCell>
              ) : null}
            </TableRow>
          ))}
          {virtualWindow && virtualWindow.bottomSpacer > 0 ? (
            <tr aria-hidden="true" data-slot="table-spacer">
              <td
                colSpan={colSpan}
                style={{ height: virtualWindow.bottomSpacer, padding: 0, border: 0 }}
              />
            </tr>
          ) : null}
        </TableBody>
      </Table>
    </div>
  );
}

function ConditionPills({
  policy,
  projectNames,
}: {
  policy: GatewayPolicy;
  projectNames: ReadonlyMap<string, string>;
}) {
  const { t } = useTranslation("modelGateway");
  const c = policy.conditions;
  const pills: { label: string; title?: string }[] = [];
  if (c.caller_kinds?.length) {
    pills.push({
      label: t("policies.summary.caller", {
        value: c.caller_kinds.map((k) => t(`policies.callerKinds.${k}`)).join(", "),
      }),
    });
  }
  if (c.project_ids?.length) {
    pills.push({
      label: t("policies.summary.projects", { count: c.project_ids.length }),
      title: c.project_ids.map((id) => projectNames.get(id) ?? id).join(", "),
    });
  }
  if (c.route_group_ids?.length) {
    pills.push({
      label: t("policies.summary.routeGroups", { count: c.route_group_ids.length }),
      title: c.route_group_ids.join(", "),
    });
  }
  if (c.model_slugs?.length) {
    pills.push({ label: t("policies.summary.models", { value: c.model_slugs.join(", ") }) });
  }
  if (c.protocols?.length) {
    pills.push({ label: t("policies.summary.protocols", { value: c.protocols.join(", ") }) });
  }
  if (c.stream === true) pills.push({ label: t("policies.summary.streamYes") });
  if (c.stream === false) pills.push({ label: t("policies.summary.streamNo") });
  if (c.request_bytes_gt !== undefined) {
    pills.push({ label: t("policies.summary.bytesGt", { bytes: c.request_bytes_gt }) });
  }
  if (c.time_window_utc) {
    pills.push({
      label: t("policies.summary.windowUtc", {
        start: c.time_window_utc.start_hour,
        end: c.time_window_utc.end_hour,
      }),
    });
  }
  if (c.has_tools === true) pills.push({ label: t("policies.summary.hasToolsYes") });
  if (c.has_tools === false) pills.push({ label: t("policies.summary.hasToolsNo") });
  if (c.has_images === true) pills.push({ label: t("policies.summary.hasImagesYes") });
  if (c.has_images === false) pills.push({ label: t("policies.summary.hasImagesNo") });
  if (c.min_message_chars !== undefined) {
    pills.push({ label: t("policies.summary.minChars", { count: c.min_message_chars }) });
  }
  if (c.max_message_chars !== undefined) {
    pills.push({ label: t("policies.summary.maxChars", { count: c.max_message_chars }) });
  }
  if (c.prompt_regexes?.length) {
    pills.push({ label: t("policies.summary.promptRegexes", { count: c.prompt_regexes.length }) });
  }

  if (pills.length === 0) {
    return <span className="text-xs text-muted-foreground">{t("policies.table.allTraffic")}</span>;
  }
  return (
    <div className="flex flex-wrap gap-1">
      {pills.map((pill) => (
        <Badge
          key={pill.label}
          variant="outline"
          className="text-xs font-normal"
          title={pill.title}
        >
          {pill.label}
        </Badge>
      ))}
    </div>
  );
}

function ActionPills({ policy }: { policy: GatewayPolicy }) {
  const a = policy.actions;
  return (
    <PolicyActionBadges
      deny={a.deny}
      capMaxTokens={a.cap_max_tokens}
      reasoningEffort={a.set_reasoning_effort}
      preferProviderCount={a.prefer_provider_ids?.length}
      requirePiiRedaction={a.require_pii_redaction}
      injectSystemPrompt={a.inject_system_prompt}
      className="gap-1"
      badgeClassName="text-xs font-normal"
    />
  );
}
