import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { ChevronLeftIcon, PlusIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { Textarea } from "~/components/ui/textarea";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { machineKeys, nodesQuery, targetQuery, tenantHeaders } from "~/features/machines/api";
import { BuilderCard } from "~/features/machines/components/BuilderCard";
import { ClusterCard } from "~/features/machines/components/ClusterCard";
import { ConnectTargetWizard } from "~/features/machines/components/ConnectTargetWizard";
import { K8sCredentialCard } from "~/features/machines/components/K8sCredentialCard";
import { SandboxTargetCard } from "~/features/machines/components/SandboxTargetCard";
import { EgressReapplyCard } from "~/features/machines/components/EgressReapplyCard";
import { NodesTable } from "~/features/machines/components/NodesTable";
import { PoolBadge } from "~/features/machines/components/PoolBadge";
import { TrustedHostBadge } from "~/features/machines/components/TrustedHostBadge";
import { VisibilityEditor, type Visibility } from "~/features/machines/components/VisibilityEditor";
import { formatLabels, parseLabels } from "~/features/machines/labels";
import {
  isPoolTenant,
  isReadOnlyPool,
  POOL_SANDBOX_LEVELS,
  poolSandboxLevel,
} from "~/features/machines/pool";
import { useCurrentAccess } from "~/features/shell/context";
import { useApiMutation } from "~/hooks/useApiMutation";

type Target = components["schemas"]["Target"];
export const TARGET_TABS = ["nodes", "access", "settings"] as const;
export type TargetTab = (typeof TARGET_TABS)[number];

/** 资源池租户下没有可见范围（由分配取代），只有节点与设置两个标签页。 */
const POOL_TARGET_TABS: readonly TargetTab[] = ["nodes", "settings"];

type TargetDetailPageProps = {
  tenant: string;
  targetId: string;
  tab: TargetTab;
  /** 切换标签页：由所在路由写入 search params（租户区与平台资源池两个路由共用本页）。 */
  onTabChange: (tab: TargetTab) => void;
};
type AccessCardProps = { tenant: string; target: Target };
type SettingsCardProps = {
  tenant: string;
  target: Target;
  hasNodes: boolean;
  /** 资源池机器（平台区管理）：可修改最低沙箱等级（至少 gVisor）。 */
  pool: boolean;
  readOnly?: boolean;
  onDeleted: () => void;
};

/**
 * 机器详情（需求文档 §10.2.2）：节点、可见范围、设置与删除。tenant 为 POOL_TENANT 时是平台区的资源池机器管理
 * （没有可见范围，删除后回到资源池页）；其他租户看到的资源池机器只读（需求文档 §6.8.7）。
 */
export function TargetDetailPage({ tenant, targetId, tab, onTabChange }: TargetDetailPageProps) {
  const { t } = useTranslation(["machines", "nav"]);
  const navigate = useNavigate();
  const managePool = isPoolTenant(tenant);
  const query = useQuery(targetQuery(tenant, targetId));
  // 资源池机器在其他租户中只读：不读取节点（租户看不到节点地址），也不提供节点、可见范围与设置管理。
  const readOnly = query.data ? isReadOnlyPool(query.data, tenant) : false;
  const memberOwned = query.data ? Boolean(query.data.owner_id) : false;
  const nodes = useQuery({
    ...nodesQuery(tenant, targetId),
    enabled: query.data !== undefined && !readOnly,
  });
  const [addNode, setAddNode] = useState(false);
  const tabs = managePool ? POOL_TARGET_TABS : TARGET_TABS;
  const current = tabs.includes(tab) ? tab : "nodes";
  const backToList = () =>
    managePool
      ? navigate({ to: "/platform/pool" })
      : navigate({ to: "/t/$tenantSlug/targets", params: { tenantSlug: tenant } });

  return (
    <div className="flex flex-col gap-6">
      <div className="flex flex-col gap-2">
        <Button
          variant="link"
          className="w-fit px-0 text-muted-foreground"
          render={
            managePool ? (
              <Link to="/platform/pool" />
            ) : (
              <Link to="/t/$tenantSlug/targets" params={{ tenantSlug: tenant }} />
            )
          }
        >
          <ChevronLeftIcon data-icon="inline-start" />
          {managePool ? t("nav:items.pool") : t("nav:items.targets")}
        </Button>
        {query.isPending ? (
          <Skeleton className="h-7 w-48" />
        ) : query.isError ? (
          <ErrorAlert error={query.error} />
        ) : (
          <div className="flex flex-wrap items-center gap-3">
            <h1 className="text-xl font-semibold tracking-tight">{query.data.name}</h1>
            <StatusBadge kind="target" status={query.data.status} />
            <span className="text-xs text-muted-foreground">
              {t(`machines:types.${query.data.type}`)}
            </span>
            {query.data.type === "ssh" ? <TrustedHostBadge /> : null}
            {query.data.role === "builder" ? (
              <Badge variant="outline">{t("machines:builder.roles.builder")}</Badge>
            ) : null}
            {readOnly ? <PoolBadge /> : null}
          </div>
        )}
      </div>
      {query.data && readOnly ? <PoolTargetCard target={query.data} /> : null}
      {query.data && !readOnly ? (
        <Tabs value={current} onValueChange={(v) => onTabChange(v as TargetTab)}>
          <TabsList>
            {tabs.map((x) => (
              <TabsTrigger key={x} value={x}>
                {t(`machines:tabs.${x}`)}
              </TabsTrigger>
            ))}
          </TabsList>
          <TabsContent value="nodes" className="flex flex-col gap-3 pt-4">
            {/* K8s / K3s 机器以整个集群为一个节点（Operator）：接入后不再添加节点，只在尚未接入时生成安装命令。 */}
            {query.data.access_mode === "api" ? (
              <K8sCredentialCard tenant={tenant} targetId={targetId} />
            ) : null}
            {/* 沙箱平台没有节点：只显示平台配置与凭据。 */}
            {query.data.type === "sandbox" ? (
              <SandboxTargetCard tenant={tenant} target={query.data} />
            ) : null}
            {/* 对已有沙箱重新下发 tunnel 方式的出站规则（确认事项 106）；platform 方式由同步任务调和。 */}
            {query.data.type === "sandbox" && query.data.sandbox?.egress_mode !== "platform" ? (
              <EgressReapplyCard tenant={tenant} targetId={targetId} />
            ) : null}
            {!memberOwned &&
            query.data.access_mode !== "api" &&
            query.data.type !== "sandbox" &&
            (query.data.type !== "kubernetes" || (nodes.data && nodes.data.items.length === 0)) ? (
              <div>
                <Button size="sm" onClick={() => setAddNode(true)}>
                  <PlusIcon data-icon="inline-start" />
                  {query.data.type === "kubernetes"
                    ? t("machines:wizard.issue")
                    : t("machines:addNode")}
                </Button>
              </div>
            ) : null}
            {query.data.type === "sandbox" ? null : (
              <NodesTable
                tenant={tenant}
                targetId={targetId}
                nodes={nodes.data?.items}
                isPending={nodes.isPending}
                error={nodes.error}
                onRetry={() => void nodes.refetch()}
                readOnly={memberOwned}
                empty={{
                  title: t("machines:emptyNodes.title"),
                  description:
                    query.data.type === "kubernetes"
                      ? t("machines:emptyNodes.kubernetesDescription")
                      : t("machines:emptyNodes.description"),
                }}
              />
            )}
            {nodes.data?.items[0]?.cluster ? (
              <ClusterCard cluster={nodes.data.items[0].cluster} />
            ) : null}
          </TabsContent>
          {managePool || memberOwned ? null : (
            <TabsContent value="access" className="pt-4">
              <AccessCard tenant={tenant} target={query.data} />
            </TabsContent>
          )}
          <TabsContent value="settings" className="pt-4">
            <SettingsCard
              tenant={tenant}
              target={query.data}
              hasNodes={(nodes.data?.items.length ?? 0) > 0}
              pool={managePool}
              readOnly={memberOwned}
              onDeleted={() => void backToList()}
            />
          </TabsContent>
        </Tabs>
      ) : null}
      {query.data && !readOnly && !memberOwned ? (
        <ConnectTargetWizard
          tenant={tenant}
          pool={managePool}
          open={addNode}
          onOpenChange={setAddNode}
          existing={query.data}
        />
      ) : null}
    </div>
  );
}

type PoolTargetCardProps = { target: Target };

/** 资源池机器的只读概况：只有名称、类型、状态与沙箱等级，不显示节点、标签与凭据。 */
function PoolTargetCard({ target }: PoolTargetCardProps) {
  const { t } = useTranslation("machines");
  const rows = [
    { label: t("fields.type"), value: t(`types.${target.type}`) },
    { label: t("fields.status"), value: <StatusBadge kind="target" status={target.status} /> },
    {
      label: t("fields.nodes"),
      value: (
        <span className="tabular-nums">
          {t("nodesReady", { ready: target.nodes_ready, total: target.nodes_total })}
        </span>
      ),
    },
    {
      label: t("pool.effectiveSandbox"),
      value: <span className="font-mono">{poolSandboxLevel(target.min_sandbox_level)}</span>,
    },
  ];
  return (
    <Card className="max-w-2xl">
      <CardHeader>
        <CardTitle>{t("pool.detailTitle")}</CardTitle>
        <CardDescription>{t("pool.detailDescription")}</CardDescription>
      </CardHeader>
      <CardContent className="pt-4">
        <dl className="grid grid-cols-[auto_1fr] gap-x-6 gap-y-3 text-sm">
          {rows.map((r) => (
            <div key={r.label} className="contents">
              <dt className="text-muted-foreground">{r.label}</dt>
              <dd>{r.value}</dd>
            </div>
          ))}
        </dl>
      </CardContent>
    </Card>
  );
}

function AccessCard({ tenant, target }: AccessCardProps) {
  const { t } = useTranslation(["machines", "common"]);
  const [value, setValue] = useState<Visibility>({
    // Owner targets are rendered read-only above and never reach this card.
    mode: target.visibility === "owner" ? "tenant" : target.visibility,
    project_ids: target.project_ids,
  });
  const save = useApiMutation({
    mutationFn: () =>
      api.targets.setVisibility({
        path: { target: target.id },
        headers: tenantHeaders(tenant),
        body: value,
      }),
    invalidate: [machineKeys.targets(tenant)],
    success: t("machines:visibility.saved"),
  });
  return (
    <Card className="max-w-2xl">
      <CardHeader>
        <CardTitle>{t("machines:visibility.label")}</CardTitle>
        <CardDescription>{t("machines:visibility.description")}</CardDescription>
      </CardHeader>
      <CardContent className="pt-4">
        <VisibilityEditor tenant={tenant} value={value} onChange={setValue} />
      </CardContent>
      <CardFooter className="justify-end pt-4">
        <Button
          disabled={save.isPending || (value.mode === "projects" && value.project_ids.length === 0)}
          onClick={() => save.mutate()}
        >
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </Card>
  );
}

function SettingsCard({
  tenant,
  target,
  hasNodes,
  pool,
  readOnly = false,
  onDeleted,
}: SettingsCardProps) {
  const { t } = useTranslation(["machines", "common"]);
  // 构建机设置只限超级管理员与 Docker 机器（plan-custom-images.md 4.2）；其他角色不显示。平台区（资源池）只有超级管理员
  // 能进入，租户区按访问上下文判断。
  const access = useCurrentAccess();
  const superAdmin = pool || access?.isSuperAdmin === true;
  const [name, setName] = useState(target.name);
  const [level, setLevel] = useState(target.min_sandbox_level);
  const [labelsText, setLabelsText] = useState(formatLabels(target.labels));
  const [deleting, setDeleting] = useState(false);
  const labels = parseLabels(labelsText);
  const update = useApiMutation({
    mutationFn: () =>
      api.targets.update({
        path: { target: target.id },
        headers: tenantHeaders(tenant),
        body: {
          name: name.trim(),
          labels: labels.labels,
          ...(pool ? { min_sandbox_level: level } : {}),
        },
      }),
    invalidate: [machineKeys.targets(tenant)],
    success: t("machines:saved"),
  });
  const remove = useApiMutation({
    mutationFn: () =>
      api.targets.delete({ path: { target: target.id }, headers: tenantHeaders(tenant) }),
    invalidate: [machineKeys.targets(tenant)],
    success: t("machines:deleted"),
    onSuccess: onDeleted,
  });
  if (readOnly) {
    const owner = target.owner_name ?? target.owner_id;
    return (
      <Card className="max-w-2xl">
        <CardHeader>
          <CardTitle>{t("machines:readOnly.title")}</CardTitle>
          <CardDescription>{t("machines:readOnly.description")}</CardDescription>
        </CardHeader>
        <CardContent className="pt-4">
          <dl className="grid grid-cols-[auto_1fr] gap-x-6 gap-y-3 text-sm">
            <dt className="text-muted-foreground">{t("machines:owner")}</dt>
            <dd>{owner ?? "—"}</dd>
            <dt className="text-muted-foreground">{t("machines:fields.type")}</dt>
            <dd>{t(`machines:types.${target.type}`)}</dd>
            <dt className="text-muted-foreground">{t("machines:fields.minSandbox")}</dt>
            <dd className="font-mono">{target.min_sandbox_level}</dd>
          </dl>
        </CardContent>
      </Card>
    );
  }
  return (
    <div className="flex max-w-2xl flex-col gap-6">
      <Card>
        <CardHeader>
          <CardTitle>{t("machines:tabs.settings")}</CardTitle>
          <CardDescription>
            {t("machines:settingsDescription", { level: target.min_sandbox_level })}
          </CardDescription>
        </CardHeader>
        <CardContent className="pt-4">
          <FieldGroup>
            <Field data-invalid={name.trim() === ""}>
              <FieldLabel htmlFor="target-edit-name">{t("machines:fields.name")}</FieldLabel>
              <Input
                id="target-edit-name"
                maxLength={100}
                value={name}
                onChange={(e) => setName(e.target.value)}
              />
            </Field>
            {pool ? (
              <Field>
                <FieldLabel>{t("machines:fields.minSandbox")}</FieldLabel>
                <OptionSelect
                  label={t("machines:fields.minSandbox")}
                  value={level}
                  options={POOL_SANDBOX_LEVELS.map((x) => ({ value: x, label: x }))}
                  onChange={(v) => {
                    if (v === "gvisor" || v === "kata") setLevel(v);
                  }}
                />
                <FieldDescription>{t("machines:pool.sandboxHelp")}</FieldDescription>
              </Field>
            ) : null}
            <Field data-invalid={labels.invalid.length > 0}>
              <FieldLabel htmlFor="target-edit-labels">{t("machines:fields.labels")}</FieldLabel>
              <Textarea
                id="target-edit-labels"
                rows={2}
                value={labelsText}
                onChange={(e) => setLabelsText(e.target.value)}
              />
              <FieldDescription>{t("machines:labelsHelp")}</FieldDescription>
              {labels.invalid.length > 0 ? (
                <FieldError>
                  {t("machines:validation.labels", { items: labels.invalid.join(", ") })}
                </FieldError>
              ) : null}
            </Field>
          </FieldGroup>
        </CardContent>
        <CardFooter className="justify-end pt-4">
          <Button
            disabled={name.trim() === "" || labels.invalid.length > 0 || update.isPending}
            onClick={() => update.mutate()}
          >
            {update.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </CardFooter>
      </Card>
      {superAdmin && (target.type === "docker" || target.type === "kubernetes") ? (
        <BuilderCard tenant={tenant} target={target} pool={pool} />
      ) : null}
      <Card className="border-destructive/30">
        <CardHeader>
          <CardTitle>{t("machines:delete.title")}</CardTitle>
          <CardDescription>
            {hasNodes ? t("machines:delete.hasNodes") : t("machines:delete.description")}
          </CardDescription>
        </CardHeader>
        <CardFooter className="pt-4">
          <Button variant="destructive" disabled={hasNodes} onClick={() => setDeleting(true)}>
            {t("machines:delete.action")}
          </Button>
        </CardFooter>
      </Card>
      <ConfirmDialog
        open={deleting}
        onOpenChange={setDeleting}
        title={t("machines:delete.confirmTitle")}
        description={t("machines:delete.confirmDescription", { name: target.name })}
        confirmLabel={t("machines:delete.action")}
        destructive
        typeToConfirm={target.name}
        onConfirm={() => remove.mutateAsync()}
      />
    </div>
  );
}
