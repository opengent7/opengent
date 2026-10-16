import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { BotIcon, MoreHorizontalIcon, PlusIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { PageHeader } from "~/components/PageHeader";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "~/components/ui/dropdown-menu";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { agentsQuery, agentVersionsQuery, catalogKeys } from "~/features/platform/api";
import { ReasonDialog } from "~/features/platform/components/ReasonDialog";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Agent = components["schemas"]["AgentDefinition"];
type Version = components["schemas"]["AgentVersion"];
type AgentCardProps = { agent: Agent };
type AddVersionDialogProps = { agent: Agent; onClose: () => void };
/** 与后端 domain.NextAgentVersionStatus 一致，只决定菜单中显示的操作，以服务端结果为准。 */
const CAN = {
  verify: ["discovered", "testing"],
  publish: ["verified", "deprecated", "published"],
  deprecate: ["published"],
} as const;

/** Agent 目录与版本（需求文档 §10.2.4，超级管理员）：登记版本、标记验证、发布到通道、弃用、拉黑。 */
export function AgentCatalogPage() {
  const { t } = useTranslation(["platform", "nav"]);
  const agents = useQuery(agentsQuery());
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.agentCatalog")}
        description={t("nav:descriptions.agentCatalog")}
      />
      {agents.isPending ? (
        <Skeleton className="h-48" />
      ) : agents.isError ? (
        <ErrorAlert error={agents.error} />
      ) : (
        (agents.data.items as Agent[]).map((a) => <AgentCard key={a.key} agent={a} />)
      )}
    </div>
  );
}

function AgentCard({ agent }: AgentCardProps) {
  const { formatDate } = useTimeZoneFormats();
  const { t } = useTranslation(["platform", "agents", "common"]);
  const versions = useQuery(agentVersionsQuery(agent.key));
  const [adding, setAdding] = useState(false);
  const [blocking, setBlocking] = useState<Version | null>(null);
  const invalidate = [catalogKeys.versions(agent.key)];
  const op = useApiMutation({
    mutationFn: (v: { version: Version; op: "verify" | "deprecate" | "stable" | "beta" }) => {
      const path = { agent: agent.key, version: v.version.version };
      if (v.op === "verify") return api.agents.verifyVersion({ path });
      if (v.op === "deprecate") return api.agents.deprecateVersion({ path });
      return api.agents.publishVersion({ path, body: { channel: v.op } });
    },
    invalidate,
    success: (_, v) => t(`platform:agents.done.${v.op}`, { version: v.version.version }),
  });
  const block = useApiMutation({
    mutationFn: (v: { version: Version; reason: string }) =>
      api.agents.blockVersion({
        path: { agent: agent.key, version: v.version.version },
        body: { reason: v.reason },
      }),
    invalidate,
    success: (_, v) => t("platform:agents.done.block", { version: v.version.version }),
  });
  const toggleDefault = useApiMutation({
    mutationFn: (enabled: boolean) =>
      api.agents.update({ path: { agent: agent.key }, body: { enabled_by_default: enabled } }),
    invalidate: [catalogKeys.agents()],
    success: t("platform:agents.updated"),
  });
  const columns: ColumnDef<Version>[] = [
    {
      id: "version",
      header: t("agents:fields.version"),
      cell: ({ row }) => <span className="font-mono font-medium">{row.original.version}</span>,
    },
    {
      id: "status",
      header: t("agents:fields.status"),
      cell: ({ row }) => (
        <div className="flex flex-col gap-0.5">
          <Badge
            variant={
              row.original.status === "blocked"
                ? "destructive"
                : row.original.status === "published"
                  ? "default"
                  : "secondary"
            }
          >
            {t(`agents:statuses.${row.original.status}`)}
          </Badge>
          {row.original.blocked_reason ? (
            <span className="text-muted-foreground">{row.original.blocked_reason}</span>
          ) : null}
        </div>
      ),
    },
    {
      id: "channel",
      header: t("agents:fields.channel"),
      cell: ({ row }) =>
        row.original.channel ? t(`agents:channels.${row.original.channel}`) : "—",
    },
    {
      id: "runtime",
      header: t("agents:fields.runtime"),
      cell: ({ row }) => (
        <span className="font-mono text-muted-foreground">
          {row.original.compatible_runtime || "—"}
        </span>
      ),
    },
    {
      id: "created",
      header: t("platform:agents.created"),
      cell: ({ row }) => (
        <span className="text-muted-foreground">{formatDate(row.original.created_at)}</span>
      ),
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      meta: { className: "w-10" },
      cell: ({ row }) => {
        const v = row.original;
        const s = v.status;
        return (
          <DropdownMenu>
            <DropdownMenuTrigger
              render={
                <Button
                  variant="ghost"
                  size="icon-sm"
                  aria-label={t("platform:actionsFor", { name: v.version })}
                />
              }
            >
              <MoreHorizontalIcon />
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end" className="w-44">
              <DropdownMenuGroup>
                {(CAN.verify as readonly string[]).includes(s) ? (
                  <DropdownMenuItem onClick={() => op.mutate({ version: v, op: "verify" })}>
                    {t("platform:agents.verify")}
                  </DropdownMenuItem>
                ) : null}
                {(CAN.publish as readonly string[]).includes(s) ? (
                  <>
                    <DropdownMenuItem onClick={() => op.mutate({ version: v, op: "stable" })}>
                      {t("platform:agents.publishStable")}
                    </DropdownMenuItem>
                    <DropdownMenuItem onClick={() => op.mutate({ version: v, op: "beta" })}>
                      {t("platform:agents.publishBeta")}
                    </DropdownMenuItem>
                  </>
                ) : null}
                {(CAN.deprecate as readonly string[]).includes(s) ? (
                  <DropdownMenuItem onClick={() => op.mutate({ version: v, op: "deprecate" })}>
                    {t("platform:agents.deprecate")}
                  </DropdownMenuItem>
                ) : null}
              </DropdownMenuGroup>
              {s !== "blocked" ? (
                <>
                  <DropdownMenuSeparator />
                  <DropdownMenuGroup>
                    <DropdownMenuItem variant="destructive" onClick={() => setBlocking(v)}>
                      {t("platform:agents.block")}
                    </DropdownMenuItem>
                  </DropdownMenuGroup>
                </>
              ) : null}
            </DropdownMenuContent>
          </DropdownMenu>
        );
      },
    },
  ];
  return (
    <Card>
      <CardHeader className="flex flex-row items-start justify-between gap-4">
        <div className="flex flex-col gap-1">
          <CardTitle className="flex items-center gap-2">
            {agent.display_name}
            <span className="font-mono text-xs font-normal text-muted-foreground">{agent.key}</span>
          </CardTitle>
          <CardDescription>
            {t("platform:agents.executable", { executable: agent.executable })}
          </CardDescription>
        </div>
        <Field orientation="horizontal" className="w-auto">
          <Switch
            id={`agent-default-${agent.key}`}
            checked={agent.enabled_by_default}
            onCheckedChange={(c) => toggleDefault.mutate(c)}
          />
          <FieldLabel htmlFor={`agent-default-${agent.key}`}>
            {t("platform:agents.enabledByDefault")}
          </FieldLabel>
        </Field>
      </CardHeader>
      <CardContent>
        <DataTable
          columns={columns}
          data={versions.data?.items as Version[] | undefined}
          isPending={versions.isPending}
          error={versions.error}
          onRetry={() => void versions.refetch()}
          getRowId={(v) => v.id}
          toolbar={
            <Button size="sm" onClick={() => setAdding(true)}>
              <PlusIcon data-icon="inline-start" />
              {t("platform:agents.addVersion")}
            </Button>
          }
          empty={{ icon: BotIcon, title: t("agents:noVersions") }}
        />
      </CardContent>
      {adding ? <AddVersionDialog agent={agent} onClose={() => setAdding(false)} /> : null}
      {blocking ? (
        <ReasonDialog
          title={t("platform:agents.blockTitle", { version: blocking.version })}
          description={t("platform:agents.blockDescription")}
          label={t("platform:reason")}
          confirmLabel={t("platform:agents.block")}
          onConfirm={(reason) => block.mutateAsync({ version: blocking, reason })}
          onClose={() => setBlocking(null)}
        />
      ) : null}
    </Card>
  );
}

function AddVersionDialog({ agent, onClose }: AddVersionDialogProps) {
  const { t } = useTranslation(["platform", "agents", "common"]);
  const [version, setVersion] = useState("");
  const [runtime, setRuntime] = useState("");
  const valid = /^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$/.test(version);
  const add = useApiMutation({
    mutationFn: () =>
      api.agents.createVersion({
        path: { agent: agent.key },
        body: { version, compatible_runtime: runtime || undefined },
      }),
    invalidate: [catalogKeys.versions(agent.key)],
    success: t("platform:agents.added", { version }),
    onSuccess: onClose,
  });
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>
            {t("platform:agents.addVersionTitle", { name: agent.display_name })}
          </DialogTitle>
          <DialogDescription>{t("platform:agents.addVersionDescription")}</DialogDescription>
        </DialogHeader>
        <FieldGroup>
          <Field data-invalid={version !== "" && !valid}>
            <FieldLabel htmlFor="agent-version">{t("agents:fields.version")}</FieldLabel>
            <Input
              id="agent-version"
              className="font-mono"
              placeholder="2.1.40"
              value={version}
              onChange={(e) => setVersion(e.target.value.trim())}
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="agent-runtime">{t("agents:fields.runtime")}</FieldLabel>
            <Input
              id="agent-runtime"
              className="font-mono"
              placeholder=">=0.3.0"
              value={runtime}
              onChange={(e) => setRuntime(e.target.value)}
            />
            <FieldDescription>{t("platform:agents.runtimeHelp")}</FieldDescription>
          </Field>
        </FieldGroup>
        <DialogFooter>
          <Button variant="ghost" onClick={onClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button disabled={!valid || add.isPending} onClick={() => add.mutate()}>
            {add.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.add")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
