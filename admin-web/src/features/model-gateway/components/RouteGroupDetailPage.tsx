import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import {
  ArrowDownIcon,
  ArrowUpIcon,
  ChevronLeftIcon,
  PlusIcon,
  RouteIcon,
  XIcon,
} from "lucide-react";
import { useState } from "react";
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
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  modelGatewayKeys,
  ROUTE_STRATEGIES,
  type RouteGroup,
  routeGroupQuery,
  type RouteMemberInput,
  type RouteStrategy,
  routeRevisionQuery,
  sameMembers,
  toMemberInput,
  validWeight,
} from "~/features/model-gateway/api";
import { gatewayErrorMessage, isVersionConflict } from "~/features/model-gateway/errors";
import { MemberDialog } from "~/features/model-gateway/components/MemberDialog";
import { ModelGatewayGate } from "~/features/model-gateway/components/ModelGatewayGate";
import { RevisionsTable } from "~/features/model-gateway/components/RevisionsTable";
import { RouteGroupDialog } from "~/features/model-gateway/components/RouteGroupDialog";
import { RouteGroupProjectsCard } from "~/features/model-gateway/components/RouteGroupProjectsCard";
import { RouteMemberTable } from "~/features/model-gateway/components/RouteMemberTable";
import { useApiMutation } from "~/hooks/useApiMutation";
import { ROUTE_GROUP_TABS, type RouteGroupTab } from "~/features/model-gateway/search";

/** 与服务端 domain.MaxRouteMembers 一致。 */
const MAX_MEMBERS = 20;

type RouteGroupDetailPageProps = {
  tenant: string;
  routeGroupId: string;
  tab: RouteGroupTab;
  onTabChange: (tab: RouteGroupTab) => void;
};

/** 路由组详情：草稿成员（排序即优先级）、可用项目、发布与发布版本。 */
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

type DraftContent = { members: RouteMemberInput[]; strategy: RouteStrategy };
type Draft = DraftContent & { version: number };
type RouteGroupViewProps = GroupProps & Pick<RouteGroupDetailPageProps, "tab" | "onTabChange">;

function RouteGroupView({ tenant, group: g, tab, onTabChange }: RouteGroupViewProps) {
  const { t } = useTranslation("modelGateway");
  // 本地草稿记录它所基于的 draft_version；服务端版本变化后（保存成功或并发修改）自动丢弃，显示服务端的最新成员。
  const [draft, setDraft] = useState<Draft | null>(null);
  const current = draft && draft.version === g.draft_version ? draft : null;
  const members = current ? current.members : g.members.map(toMemberInput);
  const strategy = current ? current.strategy : g.strategy;
  const dirty = !sameMembers(members, g.members) || strategy !== g.strategy;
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
            members={members}
            strategy={strategy}
            dirty={dirty}
            onChange={(next) => setDraft(next && { ...next, version: g.draft_version })}
          />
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
    enabled: Boolean(g.published_revision_id),
  });
  const unpublished =
    !g.published_revision_id ||
    (published.data !== undefined &&
      (!sameMembers(g.members, published.data.members) || g.strategy !== published.data.strategy));
  const disabled = g.status === "disabled";
  const detailKeys = [
    modelGatewayKeys.routeGroup(tenant, g.id),
    modelGatewayKeys.routeGroups(tenant),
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
        <RouteGroupDialog tenant={tenant} initial={g} onClose={() => setEditing(false)} />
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
  members: RouteMemberInput[];
  strategy: RouteStrategy;
  dirty: boolean;
  /** 修改本地草稿（成员与策略）；null 表示放弃修改。 */
  onChange: (draft: DraftContent | null) => void;
};

/**
 * 草稿编辑：策略、权重、添加、移除与上下移动只改本地草稿，"保存草稿"时整体提交（带 expected_version；策略只在修改时
 * 提交）。
 */
function MembersEditor({
  tenant,
  group: g,
  members,
  strategy,
  dirty,
  onChange,
}: MembersEditorProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const queryClient = useQueryClient();
  const [adding, setAdding] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const edit = (next: RouteMemberInput[]) => onChange({ members: next, strategy });
  const weighted = strategy === "weighted";
  const weightsValid = !weighted || members.every((m) => validWeight(m.weight));
  const move = (from: number, to: number) => {
    const next = [...members];
    const [m] = next.splice(from, 1);
    if (m) next.splice(to, 0, m);
    edit(next);
  };
  const save = useApiMutation({
    mutationFn: () =>
      api.modelRouteGroups.update({
        path: { route_group: g.id },
        body: {
          members,
          expected_version: g.draft_version,
          ...(strategy !== g.strategy ? { strategy } : {}),
        },
      }),
    invalidate: [modelGatewayKeys.routeGroup(tenant, g.id), modelGatewayKeys.routeGroups(tenant)],
    success: t("modelGateway:members.saved"),
    error: (err) => gatewayErrorMessage(err, "routeGroupDraft"),
  });

  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <OptionSelect
            label={t("modelGateway:routeGroups.fields.strategy")}
            value={strategy}
            className="w-36"
            options={ROUTE_STRATEGIES.map((s) => ({
              value: s,
              label: t(`modelGateway:strategies.${s}`),
            }))}
            onChange={(s) => onChange({ members, strategy: s as RouteStrategy })}
          />
          <HelpTip
            content={
              weighted ? t("modelGateway:members.helpWeighted") : t("modelGateway:members.help")
            }
          />
        </div>
        <div className="flex gap-2">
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
            size="sm"
            disabled={!dirty || !weightsValid || save.isPending}
            onClick={() => {
              setError(null);
              save.mutate(undefined, {
                onError: (err) => {
                  setError(err);
                  if (isVersionConflict(err)) {
                    void queryClient.invalidateQueries({
                      queryKey: modelGatewayKeys.routeGroup(tenant, g.id),
                    });
                  }
                },
              });
            }}
          >
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("modelGateway:members.save")}
          </Button>
        </div>
      </div>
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
      {adding ? (
        <MemberDialog
          tenant={tenant}
          existing={members}
          onAdd={(m) => edit([...members, m])}
          onClose={() => setAdding(false)}
        />
      ) : null}
    </div>
  );
}
