import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import {
  BotIcon,
  ChevronDownIcon,
  ChevronRightIcon,
  MoreHorizontalIcon,
  PlusIcon,
} from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { PageHeader } from "~/components/PageHeader";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Checkbox } from "~/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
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
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldGroup,
  FieldLabel,
} from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import {
  BINARY_PLATFORMS,
  type BinaryPlatform,
  type BinaryRow,
  buildPackages,
  describePackages,
  type PackagesForm,
} from "~/features/agents/packages";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  agentsQuery,
  agentVersionsQuery,
  catalogKeys,
  runtimesQuery,
} from "~/features/platform/api";
import { ArtifactList } from "~/features/platform/components/ArtifactList";
import { ReasonDialog } from "~/features/platform/components/ReasonDialog";
import { UploadArtifactDialog } from "~/features/platform/components/UploadArtifactDialog";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Agent = components["schemas"]["AgentDefinition"];
type Version = components["schemas"]["AgentVersion"];
type Runtime = components["schemas"]["RuntimeVersion"];
type AgentCardProps = {
  agent: Agent;
  defaultRuntime?: Runtime;
};
type AddVersionDialogProps = { agent: Agent; onClose: () => void };
const CAN = {
  verify: ["discovered", "testing"],
  publish: ["verified", "deprecated", "published"],
  deprecate: ["published"],
} as const;

export function AgentCatalogPage() {
  const { t } = useTranslation(["platform", "nav"]);
  const agents = useQuery(agentsQuery());
  const runtimes = useQuery(runtimesQuery());
  const defaultRuntime = (runtimes.data?.items ?? []).find((r) => r.is_default);
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("nav:items.agentCatalog")} />
      {agents.isPending ? (
        <Skeleton className="h-48" />
      ) : agents.isError ? (
        <ErrorAlert error={agents.error} onRetry={() => void agents.refetch()} />
      ) : (
        (agents.data.items as Agent[]).map((a) => (
          <AgentCard key={a.key} agent={a} defaultRuntime={defaultRuntime} />
        ))
      )}
    </div>
  );
}

function AgentCard({ agent, defaultRuntime }: AgentCardProps) {
  const { formatDate } = useTimeZoneFormats();
  const { t } = useTranslation(["platform", "agents", "common"]);
  const versions = useQuery(agentVersionsQuery(agent.key));
  const [adding, setAdding] = useState(false);
  const [blocking, setBlocking] = useState<Version | null>(null);
  const [uploading, setUploading] = useState<Version | null>(null);
  const [confirming, setConfirming] = useState<{
    version: Version;
    op: "stable" | "beta" | "deprecate";
  } | null>(null);
  const [showLegacy, setShowLegacy] = useState(false);
  const invalidate = [catalogKeys.versions(agent.key)];
  const fetchArtifacts = useApiMutation({
    mutationFn: (v: { version: Version; force: boolean }) =>
      api.agents.fetchArtifacts({
        path: { agent: agent.key, version: v.version.version },
        body: { force: v.force },
      }),
    invalidate,
    success: (_, v) => t("platform:agents.artifacts.fetched", { version: v.version.version }),
  });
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
  const acp = agent.kind === "acp";
  const preinstalledVersion = defaultRuntime?.installed_clis?.[agent.key];
  const versionItems = versions.data?.items as Version[] | undefined;
  const hasLegacyVersions = (versionItems?.length ?? 0) > 0;
  const showTable = acp || hasLegacyVersions || showLegacy || versions.isError;

  const columns: ColumnDef<Version>[] = [
    {
      id: "version",
      header: t("agents:fields.version"),
      cell: ({ row }) => <span className="font-mono font-medium">{row.original.version}</span>,
    },
    ...(acp
      ? [
          {
            id: "packages",
            header: t("agents:fields.packages"),
            cell: ({ row }) => (
              <span className="font-mono text-muted-foreground">
                {describePackages(row.original.packages) ?? "—"}
              </span>
            ),
          } satisfies ColumnDef<Version>,
        ]
      : []),
    ...(acp
      ? []
      : [
          {
            id: "artifacts",
            header: t("platform:agents.artifacts.title"),
            cell: ({ row }) => <ArtifactList artifacts={row.original.artifacts} />,
          } satisfies ColumnDef<Version>,
        ]),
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
                  disabled={op.isPending || fetchArtifacts.isPending}
                  aria-label={t("platform:actionsFor", { name: v.version })}
                />
              }
            >
              <MoreHorizontalIcon />
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end" className="w-48">
              <DropdownMenuGroup>
                {(CAN.verify as readonly string[]).includes(s) ? (
                  <DropdownMenuItem
                    disabled={op.isPending}
                    onClick={() => op.mutate({ version: v, op: "verify" })}
                  >
                    {t("platform:agents.verify")}
                  </DropdownMenuItem>
                ) : null}
                {(CAN.publish as readonly string[]).includes(s) ? (
                  <>
                    <DropdownMenuItem
                      disabled={op.isPending}
                      onClick={() => setConfirming({ version: v, op: "stable" })}
                    >
                      {t("platform:agents.publishStable")}
                    </DropdownMenuItem>
                    <DropdownMenuItem
                      disabled={op.isPending}
                      onClick={() => setConfirming({ version: v, op: "beta" })}
                    >
                      {t("platform:agents.publishBeta")}
                    </DropdownMenuItem>
                  </>
                ) : null}
                {(CAN.deprecate as readonly string[]).includes(s) ? (
                  <DropdownMenuItem
                    disabled={op.isPending}
                    onClick={() => setConfirming({ version: v, op: "deprecate" })}
                  >
                    {t("platform:agents.deprecate")}
                  </DropdownMenuItem>
                ) : null}
              </DropdownMenuGroup>
              {!acp && s !== "blocked" ? (
                <>
                  <DropdownMenuSeparator />
                  <DropdownMenuGroup>
                    <DropdownMenuItem
                      onClick={() => fetchArtifacts.mutate({ version: v, force: false })}
                    >
                      {t("platform:agents.artifacts.fetch")}
                    </DropdownMenuItem>
                    {(v.artifacts ?? []).some((a) => a.status === "ready") ? (
                      <DropdownMenuItem
                        onClick={() => fetchArtifacts.mutate({ version: v, force: true })}
                      >
                        {t("platform:agents.artifacts.refetch")}
                      </DropdownMenuItem>
                    ) : null}
                    <DropdownMenuItem onClick={() => setUploading(v)}>
                      {t("platform:agents.artifacts.upload")}
                    </DropdownMenuItem>
                  </DropdownMenuGroup>
                </>
              ) : null}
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
            {acp ? (
              <Badge variant="outline">{t("agents:kinds.acp")}</Badge>
            ) : (
              <Badge variant="secondary">{t("platform:agents.preinstalledBadge")}</Badge>
            )}
          </CardTitle>
          <CardDescription>
            {agent.acp
              ? t("platform:agents.acpInfo", {
                  registry: agent.acp.registry_id,
                  provider: agent.acp.model_provider_type,
                  auth: agent.acp.auth_method_id,
                })
              : t("platform:agents.executable", { executable: agent.executable })}
          </CardDescription>
        </div>
        {acp ? (
          <span className="text-xs text-muted-foreground">
            {t("platform:agents.acpTenantEnable")}
          </span>
        ) : preinstalledVersion ? (
          <Badge variant="outline" className="font-mono">
            {preinstalledVersion}
          </Badge>
        ) : null}
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        {!acp ? (
          <p className="text-xs text-muted-foreground">
            {defaultRuntime
              ? preinstalledVersion
                ? t("platform:agents.preinstalledFromDefault", {
                    runtime: defaultRuntime.version,
                    version: preinstalledVersion,
                  })
                : t("platform:agents.preinstalledUnknownFromDefault", {
                    runtime: defaultRuntime.version,
                  })
              : t("platform:agents.preinstalledNoDefault")}
          </p>
        ) : null}
        {showTable ? (
          <>
            {!acp && !hasLegacyVersions ? (
              <div>
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  className="-ml-2 h-8 text-xs text-muted-foreground"
                  aria-expanded={true}
                  onClick={() => setShowLegacy(false)}
                >
                  <ChevronDownIcon data-icon="inline-start" />
                  {t("platform:agents.legacyVersionsToggle")}
                </Button>
              </div>
            ) : null}
            <DataTable
              columns={columns}
              data={versionItems}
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
          </>
        ) : (
          <div className="flex flex-col gap-2">
            <p className="text-xs text-muted-foreground">
              {t("platform:agents.legacyVersionsHelp")}
            </p>
            <div>
              <Button
                type="button"
                variant="ghost"
                size="sm"
                className="-ml-2 h-8 text-xs text-muted-foreground"
                aria-expanded={false}
                onClick={() => setShowLegacy(true)}
              >
                <ChevronRightIcon data-icon="inline-start" />
                {t("platform:agents.legacyVersionsToggle")}
              </Button>
            </div>
          </div>
        )}
      </CardContent>
      {confirming ? (
        <ConfirmDialog
          open
          onOpenChange={(open) => !open && setConfirming(null)}
          title={t(`platform:agents.confirm.${confirming.op}Title`, {
            name: agent.display_name,
            version: confirming.version.version,
          })}
          description={t(`platform:agents.confirm.${confirming.op}Description`)}
          confirmLabel={
            confirming.op === "stable"
              ? t("platform:agents.publishStable")
              : confirming.op === "beta"
                ? t("platform:agents.publishBeta")
                : t("platform:agents.deprecate")
          }
          destructive={confirming.op === "deprecate"}
          onConfirm={() => op.mutateAsync(confirming)}
        />
      ) : null}
      {adding ? <AddVersionDialog agent={agent} onClose={() => setAdding(false)} /> : null}
      {uploading ? (
        <UploadArtifactDialog
          agentKey={agent.key}
          agentName={agent.display_name}
          version={uploading.version}
          onClose={() => setUploading(null)}
        />
      ) : null}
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

const EMPTY_ROW: BinaryRow = { url: "", sha256: "", command: "" };

function AddVersionDialog({ agent, onClose }: AddVersionDialogProps) {
  const { t } = useTranslation(["platform", "agents", "common"]);
  const acp = agent.kind === "acp";
  const npmPackage = agent.acp?.npm_package;
  const [version, setVersion] = useState("");
  const [runtime, setRuntime] = useState("");
  const [publishStable, setPublishStable] = useState(false);
  const [dist, setDist] = useState<PackagesForm["kind"]>(npmPackage ? "npm" : "binary");
  const [npm, setNpm] = useState("");
  const [integrity, setIntegrity] = useState("");
  const [binary, setBinary] = useState<Record<BinaryPlatform, BinaryRow>>({
    "linux-x64": EMPTY_ROW,
    "linux-arm64": EMPTY_ROW,
  });
  const validVersion = /^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$/.test(version);
  const npmSpec = npm || (npmPackage && version ? `${npmPackage}@${version}` : "");
  const packages = acp
    ? buildPackages(
        dist === "npm" ? { kind: "npm", npm: npmSpec, integrity } : { kind: "binary", binary },
        version,
        npmPackage,
      )
    : undefined;
  const valid = validVersion && (packages === undefined || packages.ok);
  const setRow = (platform: BinaryPlatform, field: keyof BinaryRow, value: string) =>
    setBinary((b) => ({ ...b, [platform]: { ...b[platform], [field]: value.trim() } }));
  const add = useApiMutation({
    mutationFn: async () => {
      const created = await api.agents.createVersion({
        path: { agent: agent.key },
        body: {
          version,
          compatible_runtime: runtime || undefined,
          packages: packages?.ok ? packages.value : undefined,
        },
      });
      if (!acp && publishStable) {
        await api.agents.verifyVersion({ path: { agent: agent.key, version } });
        await api.agents.publishVersion({
          path: { agent: agent.key, version },
          body: { channel: "stable" },
        });
      }
      return created;
    },
    invalidate: [catalogKeys.versions(agent.key)],
    success:
      !acp && publishStable
        ? t("platform:agents.addedAndPublished", { version })
        : t("platform:agents.added", { version }),
    onSuccess: onClose,
  });
  const dirty =
    version !== "" ||
    runtime !== "" ||
    npm !== "" ||
    integrity !== "" ||
    BINARY_PLATFORMS.some(
      (p) => binary[p].url !== "" || binary[p].sha256 !== "" || binary[p].command !== "",
    );
  const guard = useDirtyGuard({ dirty, blocked: add.isPending, onClose });
  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent
        className={
          acp
            ? "max-h-[85vh] overflow-y-auto sm:max-w-xl"
            : "max-h-[85vh] overflow-y-auto sm:max-w-md"
        }
      >
        <DialogHeader>
          <DialogTitle>
            {t("platform:agents.addVersionTitle", { name: agent.display_name })}
          </DialogTitle>
        </DialogHeader>
        <FieldGroup>
          {add.error ? <ErrorAlert error={add.error} /> : null}
          <Field data-invalid={version !== "" && !validVersion}>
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
          {acp ? null : (
            <Field orientation="horizontal">
              <Checkbox
                id="agent-publish-stable"
                checked={publishStable}
                onCheckedChange={(checked) => setPublishStable(checked === true)}
              />
              <FieldContent>
                <FieldLabel htmlFor="agent-publish-stable">
                  {t("platform:agents.publishStableNow")}
                </FieldLabel>
                <FieldDescription>{t("platform:agents.publishStableNowHelp")}</FieldDescription>
              </FieldContent>
            </Field>
          )}
          {acp ? (
            <>
              <Field>
                <FieldLabel>{t("platform:agents.packages.distribution")}</FieldLabel>
                <OptionSelect
                  label={t("platform:agents.packages.distribution")}
                  value={dist}
                  options={[
                    { value: "npm", label: t("platform:agents.packages.npm") },
                    { value: "binary", label: t("platform:agents.packages.binary") },
                  ]}
                  onChange={(v) => setDist(v === "npm" ? "npm" : "binary")}
                />
              </Field>
              {dist === "npm" ? (
                <>
                  <Field>
                    <FieldLabel htmlFor="agent-npm">
                      {t("platform:agents.packages.npmSpec")}
                    </FieldLabel>
                    <Input
                      id="agent-npm"
                      className="font-mono"
                      placeholder={`${npmPackage ?? "package"}@${version || "x.y.z"}`}
                      value={npmSpec}
                      onChange={(e) => setNpm(e.target.value.trim())}
                    />
                  </Field>
                  <Field>
                    <FieldLabel htmlFor="agent-integrity">
                      {t("platform:agents.packages.integrity")}
                    </FieldLabel>
                    <Input
                      id="agent-integrity"
                      className="font-mono"
                      placeholder="sha512-…"
                      value={integrity}
                      onChange={(e) => setIntegrity(e.target.value.trim())}
                    />
                    <FieldDescription>
                      {t("platform:agents.packages.integrityHelp")}
                    </FieldDescription>
                  </Field>
                </>
              ) : (
                BINARY_PLATFORMS.map((platform) => (
                  <Field key={platform}>
                    <FieldLabel htmlFor={`agent-bin-${platform}`}>{platform}</FieldLabel>
                    <Input
                      id={`agent-bin-${platform}`}
                      className="font-mono"
                      placeholder="https://…"
                      aria-label={t("platform:agents.packages.url", { platform })}
                      value={binary[platform].url}
                      onChange={(e) => setRow(platform, "url", e.target.value)}
                    />
                    <Input
                      className="font-mono"
                      placeholder="sha256"
                      aria-label={t("platform:agents.packages.sha256", { platform })}
                      value={binary[platform].sha256}
                      onChange={(e) => setRow(platform, "sha256", e.target.value)}
                    />
                    <Input
                      className="font-mono"
                      placeholder="bin/agent"
                      aria-label={t("platform:agents.packages.command", { platform })}
                      value={binary[platform].command}
                      onChange={(e) => setRow(platform, "command", e.target.value)}
                    />
                  </Field>
                ))
              )}
              {packages && !packages.ok && validVersion ? (
                <p className="text-xs text-muted-foreground">
                  {t(`platform:agents.packages.errors.${packages.error}`)}
                </p>
              ) : null}
            </>
          ) : null}
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline" disabled={add.isPending} onClick={guard.requestClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button disabled={!valid || add.isPending} onClick={() => add.mutate()}>
            {add.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.add")}
          </Button>
        </DialogFooter>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
