import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import {
  ArrowDownIcon,
  ArrowUpIcon,
  ChevronDownIcon,
  ChevronLeftIcon,
  ChevronRightIcon,
  PlusIcon,
  RouteIcon,
  XIcon,
} from "lucide-react";
import { useMemo, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { StatusBadge } from "~/components/StatusBadge";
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
import { Input } from "~/components/ui/input";
import { Label } from "~/components/ui/label";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  AFFINITY_MODES,
  allGatewayProvidersQuery,
  FIRST_TOKEN_PRESETS,
  MAX_FIRST_TOKEN_SEC,
  MAX_PATIENCE_SEC,
  modelGatewayKeys,
  nextDraftMemberId,
  PATIENCE_PRESETS,
  ROUTE_STRATEGIES,
  type RouteAffinityMode,
  type RouteContentRouting,
  type RouteGroup,
  routeGroupQuery,
  type RouteMemberInput,
  type RouteSinkMode,
  type RouteStrategy,
  routeRevisionQuery,
  sameMembers,
  SINK_MODES,
  toMemberInput,
  validWeight,
} from "~/features/model-gateway/api";
import { ContentRoutingEditor } from "~/features/model-gateway/components/ContentRoutingEditor";
import { MemberDialog } from "~/features/model-gateway/components/MemberDialog";
import { ModelGatewayGate } from "~/features/model-gateway/components/ModelGatewayGate";
import { RevisionsTable } from "~/features/model-gateway/components/RevisionsTable";
import { RouteGroupEditorSheet } from "~/features/model-gateway/components/RouteGroupEditorSheet";
import { RouteGroupHealthPanel } from "~/features/model-gateway/components/RouteGroupHealthPanel";
import { RouteGroupProjectsCard } from "~/features/model-gateway/components/RouteGroupProjectsCard";
import { RouteMemberTable } from "~/features/model-gateway/components/RouteMemberTable";
import { gatewayErrorMessage, isVersionConflict } from "~/features/model-gateway/errors";
import { isSinkableStrategy } from "~/features/model-gateway/modelFamilies";
import { ROUTE_GROUP_TABS, type RouteGroupTab } from "~/features/model-gateway/search";
import { useApiMutation } from "~/hooks/useApiMutation";

/** 与服务端 domain.MaxRouteMembers 一致。 */
const MAX_MEMBERS = 20;

type RouteGroupDetailPageProps = {
  tenant: string;
  routeGroupId: string;
  tab: RouteGroupTab;
  onTabChange: (tab: RouteGroupTab) => void;
};

/** 路由组详情：草稿成员（排序即优先级）、路由策略与内容规则、可用项目、发布与发布版本。 */
export function RouteGroupDetailPage(props: RouteGroupDetailPageProps) {
  const { t } = useTranslation("nav");
  return (
    <div className="flex flex-col gap-6">
      <Button
        variant="link"
        className="h-7 w-fit px-0 text-muted-foreground hover:text-foreground hover:no-underline"
        nativeButton={false}
        render={
          <Link to="/t/$tenantSlug/config/route-groups" params={{ tenantSlug: props.tenant }} />
        }
      >
        <ChevronLeftIcon data-icon="inline-start" />
        {t("items.routeGroups")}
      </Button>
      <ModelGatewayGate>
        <RouteGroupDetail {...props} />
      </ModelGatewayGate>
    </div>
  );
}

function RouteGroupDetail({ tenant, routeGroupId, tab, onTabChange }: RouteGroupDetailPageProps) {
  const query = useQuery(routeGroupQuery(tenant, routeGroupId));
  if (query.isPending) {
    return (
      <div className="flex flex-col gap-3" aria-busy="true">
        <Skeleton className="h-7 w-48" />
        <Skeleton className="h-40" />
      </div>
    );
  }
  if (query.isError) return <ErrorAlert error={query.error} />;
  return <RouteGroupView tenant={tenant} group={query.data} tab={tab} onTabChange={onTabChange} />;
}

type DraftContent = {
  members: RouteMemberInput[];
  strategy: RouteStrategy;
  affinity_mode: RouteAffinityMode;
  sink_mode: RouteSinkMode;
  first_token_timeout_sec: number;
  patience_sec: number;
  manual_member_ref: string;
  content_routing: RouteContentRouting | undefined;
};
type Draft = DraftContent & { version: number };
type RouteGroupViewProps = GroupProps & Pick<RouteGroupDetailPageProps, "tab" | "onTabChange">;

function sameContentRouting(
  a: RouteContentRouting | undefined,
  b: RouteContentRouting | undefined,
): boolean {
  const norm = (x: RouteContentRouting | undefined) => ({
    rules: x?.rules ?? [],
    decision_model: x?.decision_model ?? null,
  });
  return JSON.stringify(norm(a)) === JSON.stringify(norm(b));
}

function RouteGroupView({ tenant, group: g, tab, onTabChange }: RouteGroupViewProps) {
  const { t } = useTranslation("modelGateway");
  // 本地草稿记录它所基于的 draft_version；服务端版本变化后（保存成功或并发修改）自动丢弃，显示服务端的最新成员。
  const [draft, setDraft] = useState<Draft | null>(null);
  const current = draft && draft.version === g.draft_version ? draft : null;

  const baseAffinity: RouteAffinityMode = g.affinity_mode ?? "session";
  const baseSink: RouteSinkMode = g.sink_mode ?? "sink";
  const baseFirstToken = g.first_token_timeout_sec ?? 0;
  const basePatience = g.patience_sec ?? 0;
  const baseManual = g.manual_member_ref ?? "";

  const content: DraftContent = current ?? {
    members: g.members.map(toMemberInput),
    strategy: g.strategy,
    affinity_mode: baseAffinity,
    sink_mode: baseSink,
    first_token_timeout_sec: baseFirstToken,
    patience_sec: basePatience,
    manual_member_ref: baseManual,
    content_routing: g.content_routing,
  };

  const dirty =
    !sameMembers(content.members, g.members) ||
    content.strategy !== g.strategy ||
    content.affinity_mode !== baseAffinity ||
    content.sink_mode !== baseSink ||
    content.first_token_timeout_sec !== baseFirstToken ||
    content.patience_sec !== basePatience ||
    content.manual_member_ref !== baseManual ||
    !sameContentRouting(content.content_routing, g.content_routing);

  return (
    <>
      <RouteGroupHeader tenant={tenant} group={g} dirty={dirty} />
      <Tabs value={tab} onValueChange={(v) => onTabChange(v as RouteGroupTab)}>
        <TabsList variant="line">
          {ROUTE_GROUP_TABS.map((x) => (
            <TabsTrigger key={x} value={x}>
              {t(`routeGroupTabs.${x}`)}
            </TabsTrigger>
          ))}
        </TabsList>
        <TabsContent value="members" className="pt-4">
          <MembersEditor
            tenant={tenant}
            group={g}
            draft={content}
            dirty={dirty}
            onChange={(next) => setDraft(next && { ...next, version: g.draft_version })}
          />
        </TabsContent>
        <TabsContent value="health" className="pt-4">
          <RouteGroupHealthPanel tenant={tenant} group={g} />
        </TabsContent>
        <TabsContent value="projects" className="pt-4">
          {/* 以草稿版本为 key：服务端版本变化（保存或并发修改）后重新载入。 */}
          <RouteGroupProjectsCard key={g.draft_version} tenant={tenant} group={g} />
        </TabsContent>
        <TabsContent value="revisions" className="pt-4">
          <RevisionsTable tenant={tenant} group={g} />
        </TabsContent>
      </Tabs>
    </>
  );
}

type GroupProps = { tenant: string; group: RouteGroup };

function RouteGroupHeader({ tenant, group: g, dirty }: GroupProps & { dirty: boolean }) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const [editing, setEditing] = useState(false);
  const [publishing, setPublishing] = useState(false);
  const [publishError, setPublishError] = useState<unknown>(null);
  const [deleting, setDeleting] = useState(false);
  const [deleteError, setDeleteError] = useState<unknown>(null);
  const published = useQuery({
    ...routeRevisionQuery(tenant, g.id, g.published_revision_id ?? ""),
    enabled: Boolean(g.published_revision_id) && g.has_unpublished_changes === undefined,
  });
  const unpublished =
    g.has_unpublished_changes !== undefined
      ? g.has_unpublished_changes
      : !g.published_revision_id ||
        (published.data !== undefined &&
          (!sameMembers(g.members, published.data.members) ||
            g.strategy !== published.data.strategy));
  const disabled = g.status === "disabled";
  const detailKeys = [
    modelGatewayKeys.routeGroup(tenant, g.id),
    modelGatewayKeys.routeGroups(tenant),
    modelGatewayKeys.routeGroupHealth(tenant, g.id),
  ];

  const publish = useApiMutation({
    mutationFn: () =>
      api.modelRouteGroups.publish({
        path: { route_group: g.id },
        body: { expected_version: g.draft_version },
      }),
    invalidate: [...detailKeys, modelGatewayKeys.revisions(tenant, g.id)],
    success: (r) => t("modelGateway:publish.done", { n: r.revision.revision_no }),
    error: (err) => gatewayErrorMessage(err, "publish"),
  });
  const toggle = useApiMutation({
    mutationFn: () =>
      api.modelRouteGroups.update({
        path: { route_group: g.id },
        body: {
          status: disabled ? (g.published_revision_id ? "published" : "draft") : "disabled",
          expected_version: g.draft_version,
        },
      }),
    invalidate: detailKeys,
    success: disabled
      ? t("modelGateway:routeGroups.enabled")
      : t("modelGateway:routeGroups.disabled"),
    error: (err) => gatewayErrorMessage(err, "routeGroupDraft"),
  });
  const remove = useApiMutation({
    mutationFn: () => api.modelRouteGroups.delete({ path: { route_group: g.id } }),
    invalidate: [modelGatewayKeys.routeGroups(tenant)],
    success: t("modelGateway:routeGroups.deleted"),
    error: (err) => gatewayErrorMessage(err, "routeGroupDelete"),
    onSuccess: () =>
      navigate({ to: "/t/$tenantSlug/config/route-groups", params: { tenantSlug: tenant } }),
  });
  const reload = () =>
    queryClient.invalidateQueries({ queryKey: modelGatewayKeys.routeGroup(tenant, g.id) });

  return (
    <div className="flex flex-wrap items-start justify-between gap-4">
      <div className="flex flex-col gap-1">
        <div className="flex flex-wrap items-center gap-3">
          <h1 className="text-2xl font-semibold tracking-tight">{g.name}</h1>
          <StatusBadge kind="routeGroup" status={g.status} />
          {g.published_revision_id && unpublished ? (
            <Badge variant="outline">{t("modelGateway:routeGroups.unpublishedChanges")}</Badge>
          ) : null}
        </div>
        <p className="text-sm text-muted-foreground">
          <span className="font-mono text-foreground">{g.model_slug}</span>
          {" · "}
          {t(`modelGateway:strategies.${g.strategy}`)}
          {" · "}
          <span className="tabular-nums">
            {t("modelGateway:routeGroups.version", { n: g.draft_version })}
          </span>
          {g.description ? ` · ${g.description}` : null}
        </p>
      </div>
      <div className="flex flex-wrap gap-2">
        <Button variant="outline" size="sm" onClick={() => setEditing(true)}>
          {t("common:actions.edit")}
        </Button>
        <Button
          variant="outline"
          size="sm"
          disabled={toggle.isPending}
          onClick={() =>
            toggle.mutate(undefined, { onError: (e) => isVersionConflict(e) && reload() })
          }
        >
          {toggle.isPending ? <Spinner data-icon="inline-start" /> : null}
          {disabled ? t("modelGateway:routeGroups.enable") : t("modelGateway:routeGroups.disable")}
        </Button>
        <Button
          variant="outline"
          size="sm"
          onClick={() => {
            setDeleteError(null);
            setDeleting(true);
          }}
        >
          {t("common:actions.delete")}
        </Button>
        <Button
          size="sm"
          title={dirty ? t("modelGateway:publish.saveFirst") : undefined}
          disabled={disabled || dirty || g.members.length === 0}
          onClick={() => {
            setPublishError(null);
            setPublishing(true);
          }}
        >
          {t("modelGateway:publish.action")}
        </Button>
      </div>
      {editing ? (
        <RouteGroupEditorSheet tenant={tenant} initial={g} onClose={() => setEditing(false)} />
      ) : null}
      <ConfirmDialog
        open={publishing}
        onOpenChange={setPublishing}
        title={t("modelGateway:publish.title", { name: g.name })}
        description={t("modelGateway:publish.description", {
          version: g.draft_version,
          count: g.members.length,
        })}
        error={
          publishError ? (
            <ErrorAlert
              error={publishError}
              message={gatewayErrorMessage(publishError, "publish")}
            />
          ) : null
        }
        confirmLabel={t("modelGateway:publish.action")}
        onConfirm={async () => {
          setPublishError(null);
          try {
            await publish.mutateAsync();
          } catch (err) {
            setPublishError(err);
            // 版本冲突：重新加载草稿，管理员确认最新内容后再发布。
            if (isVersionConflict(err)) await reload();
            throw err;
          }
        }}
      />
      <ConfirmDialog
        open={deleting}
        onOpenChange={setDeleting}
        title={t("modelGateway:routeGroups.deleteTitle")}
        description={t("modelGateway:routeGroups.deleteDescription", { name: g.name })}
        error={
          deleteError ? (
            <ErrorAlert
              error={deleteError}
              message={gatewayErrorMessage(deleteError, "routeGroupDelete")}
            />
          ) : null
        }
        confirmLabel={t("common:actions.delete")}
        destructive
        typeToConfirm={g.name}
        onConfirm={async () => {
          setDeleteError(null);
          try {
            await remove.mutateAsync();
          } catch (err) {
            setDeleteError(err);
            throw err;
          }
        }}
      />
    </div>
  );
}

type MembersEditorProps = GroupProps & {
  draft: DraftContent;
  dirty: boolean;
  /** 修改本地草稿（成员、策略与高级选项）；null 表示放弃修改。 */
  onChange: (draft: DraftContent | null) => void;
};

/**
 * 草稿编辑：策略、权重、高级选项、内容路由规则、添加、移除与上下移动只改本地草稿，
 * "保存草稿"或"保存并发布"时整体提交（带 expected_version；仅提交修改过的策略字段以保持兼容）。
 */
function MembersEditor({ tenant, group: g, draft, dirty, onChange }: MembersEditorProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const queryClient = useQueryClient();
  const providersQuery = useQuery(allGatewayProvidersQuery(tenant));
  const providerNames = useMemo(
    () => new Map((providersQuery.data ?? []).map((p) => [p.id, p.name])),
    [providersQuery.data],
  );
  const [adding, setAdding] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const [showPolicy, setShowPolicy] = useState(
    Boolean(
      (g.affinity_mode && g.affinity_mode !== "session") ||
      (g.sink_mode && g.sink_mode !== "sink") ||
      (g.first_token_timeout_sec ?? 0) > 0 ||
      (g.patience_sec ?? 0) > 0 ||
      (g.content_routing?.rules?.length ?? 0) > 0 ||
      Boolean(g.content_routing?.decision_model),
    ),
  );

  const { members, strategy } = draft;
  const patch = (partial: Partial<DraftContent>) => onChange({ ...draft, ...partial });
  const edit = (next: RouteMemberInput[]) => patch({ members: next });
  const weighted = strategy === "weighted";
  const weightsValid = !weighted || members.every((m) => validWeight(m.weight));
  const sinkable = isSinkableStrategy(strategy);

  const move = (from: number, to: number) => {
    const next = [...members];
    const [m] = next.splice(from, 1);
    if (m) next.splice(to, 0, m);
    edit(next);
  };

  const buildUpdateBody = (publishNow: boolean) => {
    const baseAffinity = g.affinity_mode ?? "session";
    const baseSink = g.sink_mode ?? "sink";
    const baseFirstToken = g.first_token_timeout_sec ?? 0;
    const basePatience = g.patience_sec ?? 0;
    const baseManual = g.manual_member_ref ?? "";

    return {
      members,
      expected_version: g.draft_version,
      ...(strategy !== g.strategy ? { strategy } : {}),
      ...(draft.affinity_mode !== baseAffinity ? { affinity_mode: draft.affinity_mode } : {}),
      ...(draft.sink_mode !== baseSink ? { sink_mode: draft.sink_mode } : {}),
      ...(draft.first_token_timeout_sec !== baseFirstToken
        ? { first_token_timeout_sec: draft.first_token_timeout_sec }
        : {}),
      ...(draft.patience_sec !== basePatience ? { patience_sec: draft.patience_sec } : {}),
      ...(draft.manual_member_ref !== baseManual
        ? { manual_member_ref: draft.manual_member_ref }
        : {}),
      ...(!sameContentRouting(draft.content_routing, g.content_routing)
        ? { content_routing: draft.content_routing ?? { rules: [] } }
        : {}),
      ...(publishNow ? { publish: true } : {}),
    };
  };

  const save = useApiMutation({
    mutationFn: (publishNow: boolean) =>
      api.modelRouteGroups.update({
        path: { route_group: g.id },
        body: buildUpdateBody(publishNow),
      }),
    invalidate: [
      modelGatewayKeys.routeGroup(tenant, g.id),
      modelGatewayKeys.routeGroups(tenant),
      modelGatewayKeys.revisions(tenant, g.id),
    ],
    success: (_res, publishNow) =>
      publishNow ? t("modelGateway:routeEditor.publishedSuccess") : t("modelGateway:members.saved"),
    error: (err) => gatewayErrorMessage(err, "routeGroupDraft"),
  });

  const submitSave = (publishNow: boolean) => {
    setError(null);
    save.mutate(publishNow, {
      onError: (err) => {
        setError(err);
        if (isVersionConflict(err)) {
          void queryClient.invalidateQueries({
            queryKey: modelGatewayKeys.routeGroup(tenant, g.id),
          });
        }
      },
    });
  };

  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <OptionSelect
            label={t("modelGateway:routeGroups.fields.strategy")}
            value={strategy}
            className="w-44"
            options={ROUTE_STRATEGIES.map((s) => ({
              value: s,
              label: t(`modelGateway:strategies.${s}`),
            }))}
            onChange={(s) => patch({ strategy: s as RouteStrategy })}
          />
          <HelpTip
            content={
              weighted ? t("modelGateway:members.helpWeighted") : t("modelGateway:members.help")
            }
          />
        </div>
        <div className="flex flex-wrap gap-2">
          {dirty ? (
            <Button variant="ghost" size="sm" onClick={() => onChange(null)}>
              {t("modelGateway:members.discard")}
            </Button>
          ) : null}
          <Button
            variant="outline"
            size="sm"
            disabled={members.length >= MAX_MEMBERS}
            onClick={() => setAdding(true)}
          >
            <PlusIcon data-icon="inline-start" />
            {t("modelGateway:members.add")}
          </Button>
          <Button
            variant="outline"
            size="sm"
            disabled={!dirty || !weightsValid || save.isPending}
            onClick={() => submitSave(false)}
          >
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("modelGateway:members.save")}
          </Button>
          <Button
            size="sm"
            disabled={
              !dirty ||
              !weightsValid ||
              save.isPending ||
              g.status === "disabled" ||
              members.filter((m) => m.enabled !== false).length === 0
            }
            onClick={() => submitSave(true)}
          >
            {t("modelGateway:routeEditor.saveAndPublish")}
          </Button>
        </div>
      </div>

      <p className="text-xs text-muted-foreground">{t(`modelGateway:strategyHints.${strategy}`)}</p>

      {error ? (
        <ErrorAlert error={error} message={gatewayErrorMessage(error, "routeGroupDraft")} />
      ) : null}
      {dirty ? (
        <p className="text-sm text-muted-foreground">{t("modelGateway:members.unsaved")}</p>
      ) : null}
      {weightsValid ? null : (
        <p role="alert" className="text-sm text-destructive">
          {t("modelGateway:validation.weight")}
        </p>
      )}
      {members.length === 0 ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <RouteIcon />
            </EmptyMedia>
            <EmptyTitle>{t("modelGateway:members.empty")}</EmptyTitle>
            <EmptyDescription>{t("modelGateway:members.emptyDescription")}</EmptyDescription>
          </EmptyHeader>
          <EmptyContent>
            <Button size="sm" onClick={() => setAdding(true)}>
              <PlusIcon data-icon="inline-start" />
              {t("modelGateway:members.add")}
            </Button>
          </EmptyContent>
        </Empty>
      ) : (
        <RouteMemberTable
          tenant={tenant}
          members={members}
          strategy={strategy}
          onWeightChange={(i, weight) =>
            edit(members.map((m, j) => (j === i ? { ...m, weight } : m)))
          }
          actions={(i) => (
            <div className="flex justify-end gap-1">
              <Button
                variant="ghost"
                size="icon-sm"
                aria-label={t("modelGateway:members.moveUp", { n: i + 1 })}
                disabled={i === 0}
                onClick={() => move(i, i - 1)}
              >
                <ArrowUpIcon />
              </Button>
              <Button
                variant="ghost"
                size="icon-sm"
                aria-label={t("modelGateway:members.moveDown", { n: i + 1 })}
                disabled={i === members.length - 1}
                onClick={() => move(i, i + 1)}
              >
                <ArrowDownIcon />
              </Button>
              <Button
                variant="ghost"
                size="icon-sm"
                aria-label={t("modelGateway:members.remove", { n: i + 1 })}
                onClick={() => edit(members.filter((_, j) => j !== i))}
              >
                <XIcon />
              </Button>
            </div>
          )}
        />
      )}

      {/* Collapsible Advanced Policy & Content Routing */}
      <div className="mt-2 rounded-lg border bg-muted/15 p-3.5">
        <button
          type="button"
          className="flex w-full items-center justify-between text-xs font-medium text-muted-foreground hover:text-foreground"
          onClick={() => setShowPolicy((v) => !v)}
        >
          <span>
            {t("modelGateway:routeEditor.advanced")} &amp;{" "}
            {t("modelGateway:routeEditor.rulesTitle")}
          </span>
          {showPolicy ? (
            <ChevronDownIcon className="size-4" />
          ) : (
            <ChevronRightIcon className="size-4" />
          )}
        </button>

        {showPolicy ? (
          <div className="mt-4 flex flex-col gap-5 border-t pt-4">
            {/* Affinity */}
            <div className="flex flex-col gap-1.5">
              <Label className="text-xs">{t("modelGateway:affinity.label")}</Label>
              <ToggleGroup
                value={[draft.affinity_mode]}
                onValueChange={(vals) => {
                  const next = vals[0] as RouteAffinityMode | undefined;
                  if (next) patch({ affinity_mode: next });
                }}
                variant="outline"
                size="sm"
                spacing={1}
                className="flex-wrap"
              >
                {AFFINITY_MODES.map((mode) => (
                  <ToggleGroupItem key={mode} value={mode}>
                    {t(`modelGateway:affinity.${mode}`)}
                  </ToggleGroupItem>
                ))}
              </ToggleGroup>
              <p className="text-xs text-muted-foreground">
                {t(`modelGateway:affinityHints.${draft.affinity_mode}`)}
              </p>
            </div>

            {/* Sink mode */}
            {sinkable ? (
              <div className="flex flex-col gap-1.5">
                <Label className="text-xs">{t("modelGateway:sink.label")}</Label>
                <ToggleGroup
                  value={[draft.sink_mode]}
                  onValueChange={(vals) => {
                    const next = vals[0] as RouteSinkMode | undefined;
                    if (next) patch({ sink_mode: next });
                  }}
                  variant="outline"
                  size="sm"
                  spacing={1}
                >
                  {SINK_MODES.map((mode) => (
                    <ToggleGroupItem key={mode} value={mode}>
                      {t(`modelGateway:sink.${mode}`)}
                    </ToggleGroupItem>
                  ))}
                </ToggleGroup>
                <p className="text-xs text-muted-foreground">
                  {t(`modelGateway:sinkHints.${draft.sink_mode}`)}
                </p>
              </div>
            ) : null}

            {/* First-token timeout & Patience */}
            <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
              <div className="flex flex-col gap-1.5">
                <Label className="text-xs">{t("modelGateway:firstToken.label")}</Label>
                <div className="flex flex-wrap items-center gap-2">
                  <ToggleGroup
                    value={
                      FIRST_TOKEN_PRESETS.includes(
                        draft.first_token_timeout_sec as (typeof FIRST_TOKEN_PRESETS)[number],
                      )
                        ? [String(draft.first_token_timeout_sec)]
                        : []
                    }
                    onValueChange={(vals) => {
                      if (vals[0] !== undefined) {
                        patch({ first_token_timeout_sec: Number(vals[0]) });
                      }
                    }}
                    variant="outline"
                    size="sm"
                    spacing={1}
                  >
                    <ToggleGroupItem value="0">{t("modelGateway:firstToken.wait")}</ToggleGroupItem>
                    <ToggleGroupItem value="30">{t("modelGateway:firstToken.s30")}</ToggleGroupItem>
                    <ToggleGroupItem value="60">{t("modelGateway:firstToken.m1")}</ToggleGroupItem>
                    <ToggleGroupItem value="120">{t("modelGateway:firstToken.m2")}</ToggleGroupItem>
                  </ToggleGroup>
                  <Input
                    type="number"
                    min={0}
                    max={MAX_FIRST_TOKEN_SEC}
                    className="h-8 w-24 text-xs tabular-nums"
                    aria-label={t("modelGateway:firstToken.custom")}
                    value={String(draft.first_token_timeout_sec)}
                    onChange={(e) => {
                      const v = Number.parseInt(e.target.value || "0", 10);
                      if (!Number.isNaN(v)) {
                        patch({
                          first_token_timeout_sec: Math.max(0, Math.min(MAX_FIRST_TOKEN_SEC, v)),
                        });
                      }
                    }}
                  />
                </div>
                <p className="text-xs text-muted-foreground">{t("modelGateway:firstToken.hint")}</p>
              </div>

              <div className="flex flex-col gap-1.5">
                <Label className="text-xs">{t("modelGateway:patience.label")}</Label>
                <div className="flex flex-wrap items-center gap-2">
                  <ToggleGroup
                    value={
                      PATIENCE_PRESETS.includes(
                        draft.patience_sec as (typeof PATIENCE_PRESETS)[number],
                      )
                        ? [String(draft.patience_sec)]
                        : []
                    }
                    onValueChange={(vals) => {
                      if (vals[0] !== undefined) {
                        patch({ patience_sec: Number(vals[0]) });
                      }
                    }}
                    variant="outline"
                    size="sm"
                    spacing={1}
                  >
                    <ToggleGroupItem value="0">{t("modelGateway:patience.off")}</ToggleGroupItem>
                    <ToggleGroupItem value="60">{t("modelGateway:patience.m1")}</ToggleGroupItem>
                    <ToggleGroupItem value="120">{t("modelGateway:patience.m2")}</ToggleGroupItem>
                    <ToggleGroupItem value="240">{t("modelGateway:patience.m4")}</ToggleGroupItem>
                  </ToggleGroup>
                  <Input
                    type="number"
                    min={0}
                    max={MAX_PATIENCE_SEC}
                    className="h-8 w-24 text-xs tabular-nums"
                    aria-label={t("modelGateway:patience.custom")}
                    value={String(draft.patience_sec)}
                    onChange={(e) => {
                      const v = Number.parseInt(e.target.value || "0", 10);
                      if (!Number.isNaN(v)) {
                        patch({ patience_sec: Math.max(0, Math.min(MAX_PATIENCE_SEC, v)) });
                      }
                    }}
                  />
                </div>
                <p className="text-xs text-muted-foreground">{t("modelGateway:patience.hint")}</p>
              </div>
            </div>

            {strategy === "manual" ? (
              <p className="rounded-md border border-amber-500/30 bg-amber-500/5 px-3 py-2 text-xs text-muted-foreground">
                {t("modelGateway:routeEditor.manualPausedNotice")}
              </p>
            ) : (
              <ContentRoutingEditor
                tenant={tenant}
                members={members}
                providerNames={providerNames}
                value={draft.content_routing}
                onChange={(cr) => patch({ content_routing: cr })}
              />
            )}
          </div>
        ) : null}
      </div>

      {adding ? (
        <MemberDialog
          tenant={tenant}
          existing={members}
          onAdd={(m) => edit([...members, m.id ? m : { ...m, id: nextDraftMemberId() }])}
          onClose={() => setAdding(false)}
        />
      ) : null}
    </div>
  );
}
