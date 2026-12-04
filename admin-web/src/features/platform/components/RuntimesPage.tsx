import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { MoreHorizontalIcon, PackageIcon, PlusIcon, TriangleAlertIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { DataTable } from "~/components/DataTable";
import { PageHeader } from "~/components/PageHeader";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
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
  FieldError,
  FieldGroup,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { platformKeys, runtimesQuery } from "~/features/platform/api";
import { RuntimeRolloutsSection } from "~/features/platform/components/RuntimeRolloutsSection";
import { ReasonDialog } from "~/features/platform/components/ReasonDialog";
import { RuntimeVerificationsDialog } from "~/features/platform/components/RuntimeVerificationsDialog";
import {
  missingTrustedIssuer,
  RUNTIME_FEATURES,
  runtimeFeatureKey,
  type RuntimeFeature,
} from "~/features/platform/runtimeFeatures";
import { isVerificationGateError } from "~/features/platform/verification";
import { StatusBadge } from "~/components/StatusBadge";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Runtime = components["schemas"]["RuntimeVersion"];
/** 与后端 domain.ValidateImageRef 一致：镜像必须固定 digest（需求文档 §9.6）。 */
const IMAGE = /^[^@\s]+@sha256:[0-9a-f]{64}$/;

/** Runtime 版本（需求文档 §10.2.5）：登记、发布、设为默认、弃用、拉黑；默认版本不能弃用或拉黑。 */
export function RuntimesPage() {
  const { formatDate } = useTimeZoneFormats();
  const { t } = useTranslation(["platform", "nav", "common"]);
  const query = useQuery(runtimesQuery());
  const [adding, setAdding] = useState(false);
  const [blocking, setBlocking] = useState<Runtime | null>(null);
  const [reports, setReports] = useState<Runtime | null>(null);
  const [forcing, setForcing] = useState<Runtime | null>(null);
  const invalidate = [platformKeys.runtimes()];
  const op = useApiMutation({
    mutationFn: (v: {
      rt: Runtime;
      op: "publish" | "setDefault" | "deprecate";
      force?: boolean;
      reason?: string;
    }) => {
      const path = { runtime_version: v.rt.version };
      if (v.op === "publish") return api.runtimes.publish({ path });
      if (v.op === "setDefault")
        return api.runtimes.setDefault({
          path,
          body: { force: v.force ?? false, reason: v.reason },
        });
      return api.runtimes.deprecate({ path });
    },
    invalidate,
    success: (_, v) => t(`platform:runtimes.done.${v.op}`, { version: v.rt.version }),
  });
  const verify = useApiMutation({
    mutationFn: (rt: Runtime) => api.runtimes.verify({ path: { runtime_version: rt.version } }),
    invalidate,
    success: t("platform:verification.started"),
    onSuccess: (_, rt) => setReports(rt),
  });
  const block = useApiMutation({
    mutationFn: (v: { rt: Runtime; reason: string }) =>
      api.runtimes.block({ path: { runtime_version: v.rt.version }, body: { reason: v.reason } }),
    invalidate,
    success: (_, v) => t("platform:runtimes.done.block", { version: v.rt.version }),
  });
  const columns: ColumnDef<Runtime>[] = [
    {
      id: "version",
      header: t("platform:runtimes.version"),
      cell: ({ row }) => (
        <span className="flex items-center gap-1.5 font-mono font-medium">
          {row.original.version}
          {row.original.is_default ? <Badge>{t("platform:runtimes.default")}</Badge> : null}
        </span>
      ),
    },
    {
      id: "status",
      header: t("platform:runtimes.status"),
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
            {t(`platform:runtimes.statuses.${row.original.status}`)}
          </Badge>
          {row.original.blocked_reason ? (
            <span className="text-muted-foreground">{row.original.blocked_reason}</span>
          ) : null}
        </div>
      ),
    },
    {
      id: "verification",
      header: t("platform:verification.latest"),
      cell: ({ row }) => (
        <StatusBadge
          kind="verification"
          status={row.original.latest_verification?.status ?? "none"}
        />
      ),
    },
    {
      id: "image",
      header: t("platform:runtimes.image"),
      cell: ({ row }) => (
        <span
          className="block max-w-80 truncate font-mono text-muted-foreground"
          title={row.original.image}
        >
          {row.original.image}
        </span>
      ),
    },
    {
      id: "t3",
      header: "T3",
      meta: { label: "T3" },
      cell: ({ row }) => <span className="font-mono">{row.original.t3_version}</span>,
    },
    {
      id: "features",
      header: t("platform:runtimes.features.label"),
      meta: { label: t("platform:runtimes.features.label") },
      cell: ({ row }) => <RuntimeFeatureBadges features={row.original.features} />,
    },
    {
      id: "agents",
      header: t("platform:runtimes.agentConstraints"),
      meta: { label: t("platform:runtimes.agentConstraints") },
      cell: ({ row }) => {
        const entries = Object.entries(row.original.agent_constraints ?? {});
        if (entries.length === 0) {
          return <span className="text-muted-foreground">{t("platform:runtimes.anyAgent")}</span>;
        }
        return (
          <div className="flex flex-wrap gap-1">
            {entries.map(([agent, range]) => (
              <Badge key={agent} variant="outline" className="font-mono">
                {agent} {range}
              </Badge>
            ))}
          </div>
        );
      },
    },
    {
      id: "client",
      header: t("platform:runtimes.minClient"),
      meta: { label: t("platform:runtimes.minClient") },
      cell: ({ row }) => (
        <span className="font-mono">{row.original.min_client_version || "—"}</span>
      ),
    },
    {
      id: "created",
      header: t("platform:agents.created"),
      meta: { label: t("platform:agents.created") },
      cell: ({ row }) => (
        <span className="text-muted-foreground">{formatDate(row.original.created_at)}</span>
      ),
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      meta: { className: "w-10" },
      cell: ({ row }) => {
        const rt = row.original;
        const s = rt.status;
        return (
          <DropdownMenu>
            <DropdownMenuTrigger
              render={
                <Button
                  variant="ghost"
                  size="icon-sm"
                  disabled={op.isPending || verify.isPending}
                  aria-label={t("platform:actionsFor", { name: rt.version })}
                />
              }
            >
              <MoreHorizontalIcon />
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end" className="w-44">
              <DropdownMenuGroup>
                <DropdownMenuItem
                  disabled={
                    s === "blocked" ||
                    rt.latest_verification?.status === "pending" ||
                    rt.latest_verification?.status === "running"
                  }
                  onClick={() => verify.mutate(rt)}
                >
                  {t("platform:verification.verify")}
                </DropdownMenuItem>
                <DropdownMenuItem onClick={() => setReports(rt)}>
                  {t("platform:verification.reports")}
                </DropdownMenuItem>
                {s === "testing" || s === "deprecated" ? (
                  <DropdownMenuItem onClick={() => op.mutate({ rt, op: "publish" })}>
                    {t("platform:runtimes.publish")}
                  </DropdownMenuItem>
                ) : null}
                {s === "published" && !rt.is_default ? (
                  <DropdownMenuItem
                    onClick={() => {
                      if (rt.latest_verification?.status !== "passed") {
                        setForcing(rt);
                        return;
                      }
                      op.mutate(
                        { rt, op: "setDefault" },
                        {
                          onError: (error) => {
                            if (isVerificationGateError(error)) setForcing(rt);
                          },
                        },
                      );
                    }}
                  >
                    {t("platform:runtimes.setDefault")}
                  </DropdownMenuItem>
                ) : null}
                {s === "published" && !rt.is_default ? (
                  <DropdownMenuItem onClick={() => op.mutate({ rt, op: "deprecate" })}>
                    {t("platform:runtimes.deprecate")}
                  </DropdownMenuItem>
                ) : null}
              </DropdownMenuGroup>
              {s !== "blocked" && !rt.is_default ? (
                <>
                  <DropdownMenuSeparator />
                  <DropdownMenuGroup>
                    <DropdownMenuItem variant="destructive" onClick={() => setBlocking(rt)}>
                      {t("platform:runtimes.block")}
                    </DropdownMenuItem>
                  </DropdownMenuGroup>
                </>
              ) : null}
              {rt.is_default ? (
                <DropdownMenuGroup>
                  <DropdownMenuItem disabled>
                    {t("platform:runtimes.defaultLocked")}
                  </DropdownMenuItem>
                </DropdownMenuGroup>
              ) : null}
            </DropdownMenuContent>
          </DropdownMenu>
        );
      },
    },
  ];
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.runtimes")}
        description={t("nav:descriptions.runtimes")}
        actions={
          <Button onClick={() => setAdding(true)}>
            <PlusIcon data-icon="inline-start" />
            {t("platform:runtimes.add")}
          </Button>
        }
      />
      <DataTable
        columns={columns}
        data={query.data?.items}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(r) => r.id}
        empty={{
          icon: PackageIcon,
          title: t("platform:runtimes.empty"),
          description: t("platform:runtimes.emptyDescription"),
        }}
      />
      <RuntimeRolloutsSection versions={query.data?.items ?? []} />
      {adding ? <AddRuntimeDialog onClose={() => setAdding(false)} /> : null}
      {reports ? (
        <RuntimeVerificationsDialog version={reports.version} onClose={() => setReports(null)} />
      ) : null}
      {forcing ? (
        <ReasonDialog
          title={t("platform:verification.force")}
          description={t("platform:verification.gateHelp")}
          label={t("platform:verification.reason")}
          confirmLabel={t("platform:verification.force")}
          maxLength={500}
          onConfirm={(reason) =>
            op.mutateAsync({ rt: forcing, op: "setDefault", force: true, reason })
          }
          onClose={() => setForcing(null)}
        />
      ) : null}
      {blocking ? (
        <ReasonDialog
          title={t("platform:runtimes.blockTitle", { version: blocking.version })}
          description={t("platform:runtimes.blockDescription")}
          label={t("platform:reason")}
          confirmLabel={t("platform:runtimes.block")}
          onConfirm={(reason) => block.mutateAsync({ rt: blocking, reason })}
          onClose={() => setBlocking(null)}
        />
      ) : null}
    </div>
  );
}

type AddRuntimeDialogProps = { onClose: () => void };

function AddRuntimeDialog({ onClose }: AddRuntimeDialogProps) {
  const { t } = useTranslation(["platform", "common"]);
  const [v, setV] = useState({
    version: "",
    image: "",
    t3_version: "",
    runtime_agent_version: "",
    min_client_version: "",
  });
  const [features, setFeatures] = useState<RuntimeFeature[]>([]);
  const [publishNow, setPublishNow] = useState(false);
  const imageOk = IMAGE.test(v.image);
  const valid =
    /^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$/.test(v.version) && imageOk && v.t3_version.trim() !== "";
  const add = useApiMutation({
    mutationFn: async () => {
      const created = await api.runtimes.create({
        body: {
          version: v.version,
          image: v.image,
          t3_version: v.t3_version.trim(),
          runtime_agent_version: v.runtime_agent_version || undefined,
          min_client_version: v.min_client_version || undefined,
          // 按枚举顺序提交，与勾选顺序无关。
          features: RUNTIME_FEATURES.filter((f) => features.includes(f)),
        },
      });
      if (publishNow) {
        await api.runtimes.publish({ path: { runtime_version: created.version } });
      }
      return created;
    },
    invalidate: [platformKeys.runtimes()],
    success: publishNow
      ? t("platform:runtimes.addedAndPublished", { version: v.version })
      : t("platform:runtimes.added", { version: v.version }),
    onSuccess: onClose,
  });
  const field = (k: keyof typeof v, label: string, placeholder?: string) => (
    <Field>
      <FieldLabel htmlFor={`rt-${k}`}>{label}</FieldLabel>
      <Input
        id={`rt-${k}`}
        className="font-mono"
        placeholder={placeholder}
        value={v[k]}
        onChange={(e) => setV({ ...v, [k]: e.target.value.trim() })}
      />
    </Field>
  );
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{t("platform:runtimes.add")}</DialogTitle>
          <DialogDescription>{t("platform:runtimes.addDescription")}</DialogDescription>
        </DialogHeader>
        <FieldGroup>
          <div className="grid grid-cols-2 gap-3">
            {field("version", t("platform:runtimes.version"), "0.4.0")}
            {field("t3_version", t("platform:runtimes.t3"), "0.0.46")}
          </div>
          <Field data-invalid={v.image !== "" && !imageOk}>
            <FieldLabel htmlFor="rt-image">{t("platform:runtimes.image")}</FieldLabel>
            <Input
              id="rt-image"
              className="font-mono"
              placeholder="registry.example.com/opengent/runtime@sha256:…"
              value={v.image}
              onChange={(e) => setV({ ...v, image: e.target.value.trim() })}
            />
            <FieldDescription>{t("platform:runtimes.imageHelp")}</FieldDescription>
            {v.image !== "" && !imageOk ? (
              <FieldError>{t("platform:runtimes.imageInvalid")}</FieldError>
            ) : null}
          </Field>
          <div className="grid grid-cols-2 gap-3">
            {field("runtime_agent_version", t("platform:runtimes.agentVersion"))}
            {field("min_client_version", t("platform:runtimes.minClient"))}
          </div>
          <FieldSet>
            <FieldLegend variant="label">{t("platform:runtimes.features.label")}</FieldLegend>
            <FieldDescription>{t("platform:runtimes.features.help")}</FieldDescription>
            {RUNTIME_FEATURES.map((feature) => {
              const key = runtimeFeatureKey(feature);
              return (
                <Field key={feature} orientation="horizontal">
                  <Checkbox
                    id={`rt-feature-${key}`}
                    checked={features.includes(feature)}
                    onCheckedChange={(checked) =>
                      setFeatures(
                        checked ? [...features, feature] : features.filter((f) => f !== feature),
                      )
                    }
                  />
                  <FieldContent>
                    <FieldLabel htmlFor={`rt-feature-${key}`}>
                      {t(`platform:runtimes.features.items.${key}.label`)}
                      <span aria-hidden className="font-mono font-normal text-muted-foreground">
                        {feature}
                      </span>
                    </FieldLabel>
                    <FieldDescription>
                      {t(`platform:runtimes.features.items.${key}.help`)}
                    </FieldDescription>
                  </FieldContent>
                </Field>
              );
            })}
            {missingTrustedIssuer(features) ? (
              <Alert>
                <TriangleAlertIcon />
                <AlertDescription>
                  {t("platform:runtimes.features.mcpNeedsTrustedIssuer")}
                </AlertDescription>
              </Alert>
            ) : null}
          </FieldSet>
          <Field orientation="horizontal">
            <Checkbox
              id="rt-publish-now"
              checked={publishNow}
              onCheckedChange={(checked) => setPublishNow(checked === true)}
            />
            <FieldContent>
              <FieldLabel htmlFor="rt-publish-now">{t("platform:runtimes.publishNow")}</FieldLabel>
              <FieldDescription>{t("platform:runtimes.publishNowHelp")}</FieldDescription>
            </FieldContent>
          </Field>
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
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

type RuntimeFeatureBadgesProps = { features: RuntimeFeature[] };

/** 只读展示已声明的能力；features 登记后没有修改接口。 */
function RuntimeFeatureBadges({ features }: RuntimeFeatureBadgesProps) {
  const { t } = useTranslation("platform");
  if (features.length === 0)
    return <span className="text-muted-foreground">{t("runtimes.features.none")}</span>;
  return (
    <span className="flex flex-wrap gap-1">
      {features.map((feature) => (
        <Badge key={feature} variant="outline" title={feature}>
          {t(`runtimes.features.items.${runtimeFeatureKey(feature)}.label`)}
        </Badge>
      ))}
    </span>
  );
}
