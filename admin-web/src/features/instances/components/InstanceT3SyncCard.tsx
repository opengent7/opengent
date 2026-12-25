import type { components } from "@opengent/sdk";
import { ShieldCheckIcon } from "~/components/icons";
import { useTranslation } from "react-i18next";

import { CopyButton } from "~/components/CopyButton";
import { Badge } from "~/components/ui/badge";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Instance = components["schemas"]["Instance"];

type InstanceT3SyncCardProps = {
  instance: Instance;
};

function shortDigest(digest: string): string {
  return digest.length > 16 ? `${digest.slice(0, 16)}…` : digest;
}

export function resolveEnvironmentStatus(
  instance: Pick<Instance, "environment_id" | "environment_id_status" | "environment_id_pending">,
): "applied" | "confirming" | "outdated" | null {
  if (instance.environment_id_status) return instance.environment_id_status;
  if (instance.environment_id || instance.environment_id_pending) return "confirming";
  return null;
}

export function InstanceT3SyncCard({ instance }: InstanceT3SyncCardProps) {
  const { t } = useTranslation("instances");
  const { formatDateTime } = useTimeZoneFormats();

  const envStatus = resolveEnvironmentStatus(instance);
  const envPending =
    instance.environment_id_pending ?? (envStatus !== null && envStatus !== "applied");
  const desiredDigest = instance.desired_managed_policy_digest;
  const appliedDigest = instance.applied_managed_policy_digest;
  const policyOutOfSync =
    Boolean(instance.policy_restart_required_at) ||
    Boolean(desiredDigest && appliedDigest && desiredDigest !== appliedDigest) ||
    Boolean(desiredDigest && !appliedDigest);
  const receipt = instance.policy_application;
  const failed = receipt?.state === "failed" || Boolean(receipt?.failures?.length);
  const limited = Boolean(receipt?.mcp_limitations?.length);
  const policyInSync =
    receipt?.state === "loaded" && !policyOutOfSync && Boolean(desiredDigest && appliedDigest);
  const policyBadge = failed ? (
    <Badge variant="destructive">{t("t3.policyFailed")}</Badge>
  ) : policyOutOfSync ? (
    <Badge variant="outline">{t("t3.policyOutOfSync")}</Badge>
  ) : limited && receipt?.state === "loaded" ? (
    <Badge variant="outline">{t("t3.policyLimited")}</Badge>
  ) : policyInSync ? (
    <Badge variant="secondary">{t("t3.policyInSync")}</Badge>
  ) : null;

  const pendingRestarts = [
    instance.capability_restart_required_at
      ? { key: "capability" as const, at: instance.capability_restart_required_at }
      : null,
    instance.model_restart_required_at
      ? { key: "model" as const, at: instance.model_restart_required_at }
      : null,
    instance.policy_restart_required_at
      ? { key: "policy" as const, at: instance.policy_restart_required_at }
      : null,
  ].filter((x): x is { key: "capability" | "model" | "policy"; at: string } => x !== null);

  return (
    <Card>
      <CardHeader className="border-b">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-2">
            <ShieldCheckIcon className="size-4 text-muted-foreground" />
            <CardTitle>{t("t3.title")}</CardTitle>
            {envStatus ? (
              <Badge variant={envStatus === "applied" ? "secondary" : "outline"}>
                {t(`t3.statuses.${envStatus}`)}
              </Badge>
            ) : null}
            {policyBadge}
          </div>
          {instance.capability_sync_revision !== undefined &&
          instance.capability_sync_revision > 0 ? (
            <Badge variant="outline" className="font-mono text-xs tabular-nums">
              {t("capabilities.syncRevision", { rev: instance.capability_sync_revision })}
            </Badge>
          ) : null}
        </div>
        <CardDescription>{t("t3.adminMetadataNote")}</CardDescription>
      </CardHeader>
      <CardContent>
        <dl className="grid grid-cols-[9rem_1fr] gap-x-4 gap-y-2 text-xs">
          <dt className="text-muted-foreground">{t("t3.environmentId")}</dt>
          <dd className="min-w-0">
            {instance.environment_id ? (
              <span className="inline-flex max-w-full items-center gap-1 font-mono">
                <span className="truncate">{instance.environment_id}</span>
                <CopyButton value={instance.environment_id} label={instance.environment_id} />
              </span>
            ) : (
              "—"
            )}
          </dd>
          <dt className="text-muted-foreground">{t("t3.environmentUrl")}</dt>
          <dd className="min-w-0">
            {instance.environment_url ? (
              <span className="inline-flex max-w-full items-center gap-1 font-mono">
                <span className="truncate">{instance.environment_url}</span>
                <CopyButton value={instance.environment_url} label={instance.environment_url} />
              </span>
            ) : (
              "—"
            )}
          </dd>
          {envStatus ? (
            <>
              <dt className="text-muted-foreground">{t("t3.environmentStatus")}</dt>
              <dd className="flex flex-wrap items-center gap-2">
                <Badge variant={envStatus === "applied" ? "secondary" : "outline"}>
                  {t(`t3.statuses.${envStatus}`)}
                </Badge>
                {envPending ? (
                  <span className="text-muted-foreground">{t("t3.environmentPendingHint")}</span>
                ) : null}
              </dd>
            </>
          ) : null}
          <dt className="text-muted-foreground">{t("t3.policySync")}</dt>
          <dd className="flex flex-wrap items-center gap-2">
            {policyBadge ?? (
              <span className="text-muted-foreground">{t("t3.policyUnreported")}</span>
            )}
          </dd>
          {desiredDigest ? (
            <>
              <dt className="text-muted-foreground">{t("t3.desiredPolicyDigest")}</dt>
              <dd className="min-w-0">
                <span className="inline-flex items-center gap-1 font-mono" title={desiredDigest}>
                  {shortDigest(desiredDigest)}
                  <CopyButton value={desiredDigest} label={t("t3.desiredPolicyDigest")} />
                </span>
              </dd>
            </>
          ) : null}
          {appliedDigest ? (
            <>
              <dt className="text-muted-foreground">{t("t3.appliedPolicyDigest")}</dt>
              <dd className="min-w-0">
                <span className="inline-flex items-center gap-1 font-mono" title={appliedDigest}>
                  {shortDigest(appliedDigest)}
                  <CopyButton value={appliedDigest} label={t("t3.appliedPolicyDigest")} />
                </span>
              </dd>
            </>
          ) : null}
          <dt className="text-muted-foreground">{t("t3.restartMarkers")}</dt>
          <dd className="flex flex-wrap items-center gap-1.5">
            {pendingRestarts.length === 0 ? (
              <span className="text-muted-foreground">{t("t3.noRestartPending")}</span>
            ) : (
              pendingRestarts.map((item) => (
                <Badge
                  key={item.key}
                  variant="outline"
                  title={t("t3.restartRequiredSince", { when: formatDateTime(item.at) })}
                >
                  {t(`t3.restartBadge.${item.key}`)}
                </Badge>
              ))
            )}
          </dd>
          {(instance.mcp_gateway_unsupported_servers?.length ?? 0) > 0 ? (
            <>
              <dt className="text-muted-foreground">{t("fields.capabilitySyncRevision")}</dt>
              <dd className="text-muted-foreground">
                {t("t3.mcpUnsupportedCount", {
                  count: instance.mcp_gateway_unsupported_servers!.length,
                })}
              </dd>
            </>
          ) : null}
        </dl>
      </CardContent>
    </Card>
  );
}
