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
import { machineKeys, nodesQuery, targetQuery } from "~/features/machines/api";
import { ClusterCard } from "~/features/machines/components/ClusterCard";
import { ConnectTargetWizard } from "~/features/machines/components/ConnectTargetWizard";
import { K8sCredentialCard } from "~/features/machines/components/K8sCredentialCard";
import { SandboxTargetCard } from "~/features/machines/components/SandboxTargetCard";
import { NodesTable } from "~/features/machines/components/NodesTable";
import { TrustedHostBadge } from "~/features/machines/components/TrustedHostBadge";
import { VisibilityEditor, type Visibility } from "~/features/machines/components/VisibilityEditor";
import { formatLabels, parseLabels } from "~/features/machines/labels";
import { useApiMutation } from "~/hooks/useApiMutation";

type Target = components["schemas"]["Target"];
export const TARGET_TABS = ["nodes", "access", "settings"] as const;
export type TargetTab = (typeof TARGET_TABS)[number];

type TargetDetailPageProps = { tenant: string; targetId: string; tab: TargetTab };
type AccessCardProps = { tenant: string; target: Target };
type SettingsCardProps = { tenant: string; target: Target; hasNodes: boolean };

/** 机器详情（需求文档 §10.2.2）：节点、可见范围、设置与删除。 */
export function TargetDetailPage({ tenant, targetId, tab }: TargetDetailPageProps) {
  const { t } = useTranslation(["machines", "nav"]);
  const navigate = useNavigate({ from: "/t/$tenantSlug/targets/$targetId" });
  const query = useQuery(targetQuery(tenant, targetId));
  const nodes = useQuery(nodesQuery(tenant, targetId));
  const [addNode, setAddNode] = useState(false);

  return (
    <div className="flex flex-col gap-6">
      <div className="flex flex-col gap-2">
        <Button
          variant="link"
          className="w-fit px-0 text-muted-foreground"
          render={<Link to="/t/$tenantSlug/targets" params={{ tenantSlug: tenant }} />}
        >
          <ChevronLeftIcon data-icon="inline-start" />
          {t("nav:items.targets")}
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
          </div>
        )}
      </div>
      {query.data ? (
        <Tabs
          value={tab}
          onValueChange={(v) => void navigate({ search: { tab: v as TargetTab }, replace: true })}
        >
          <TabsList>
            {TARGET_TABS.map((x) => (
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
            {query.data.access_mode !== "api" &&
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
          <TabsContent value="access" className="pt-4">
            <AccessCard tenant={tenant} target={query.data} />
          </TabsContent>
          <TabsContent value="settings" className="pt-4">
            <SettingsCard
              tenant={tenant}
              target={query.data}
              hasNodes={(nodes.data?.items.length ?? 0) > 0}
            />
          </TabsContent>
        </Tabs>
      ) : null}
      {query.data ? (
        <ConnectTargetWizard
          tenant={tenant}
          open={addNode}
          onOpenChange={setAddNode}
          existing={query.data}
        />
      ) : null}
    </div>
  );
}

function AccessCard({ tenant, target }: AccessCardProps) {
  const { t } = useTranslation(["machines", "common"]);
  const [value, setValue] = useState<Visibility>({
    mode: target.visibility,
    project_ids: target.project_ids,
  });
  const save = useApiMutation({
    mutationFn: () => api.targets.setVisibility({ path: { target: target.id }, body: value }),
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

function SettingsCard({ tenant, target, hasNodes }: SettingsCardProps) {
  const { t } = useTranslation(["machines", "common"]);
  const navigate = useNavigate();
  const [name, setName] = useState(target.name);
  const [labelsText, setLabelsText] = useState(formatLabels(target.labels));
  const [deleting, setDeleting] = useState(false);
  const labels = parseLabels(labelsText);
  const update = useApiMutation({
    mutationFn: () =>
      api.targets.update({
        path: { target: target.id },
        body: { name: name.trim(), labels: labels.labels },
      }),
    invalidate: [machineKeys.targets(tenant)],
    success: t("machines:saved"),
  });
  const remove = useApiMutation({
    mutationFn: () => api.targets.delete({ path: { target: target.id } }),
    invalidate: [machineKeys.targets(tenant)],
    success: t("machines:deleted"),
    onSuccess: () => navigate({ to: "/t/$tenantSlug/targets", params: { tenantSlug: tenant } }),
  });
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
              <Input id="target-edit-name" value={name} onChange={(e) => setName(e.target.value)} />
            </Field>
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
