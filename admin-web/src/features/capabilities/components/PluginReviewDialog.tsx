import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { TriangleAlertIcon } from "lucide-react";
import { type ReactNode, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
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
import { Field, FieldLabel } from "~/components/ui/field";
import { Spinner } from "~/components/ui/spinner";
import { capKeys, mcpQuery } from "~/features/capabilities/api";
import { gatewayMcpSecretIds } from "~/features/capabilities/secretFilter";
import { configKeys, secretsQuery } from "~/features/config/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type Plugin = components["schemas"]["AgentPlugin"];
type Version = components["schemas"]["AgentPluginVersion"];
const NONE = "__none__";
type PluginReviewDialogProps = {
  tenant: string;
  plugin: Plugin;
  version: Version;
  onClose: () => void;
};

export function PluginReviewDialog({ tenant, plugin, version, onClose }: PluginReviewDialogProps) {
  const { t } = useTranslation(["capabilities", "common"]);
  const secrets = useQuery(secretsQuery(tenant, { scope: "tenant" }));
  const mcps = useQuery({ ...mcpQuery(tenant), retry: false });
  const m = version.manifest;
  const manifestEnvSet = new Set(m.env);
  const initialBoundIds = new Set(plugin.secret_refs.map((r) => r.secret_id));
  const gwSecretIds = gatewayMcpSecretIds(mcps.data?.items);
  const selectableSecrets = (secrets.data?.items ?? []).filter((s) => {
    if (initialBoundIds.has(s.id)) return true;
    const secScope = s.scope ?? "tenant";
    return (
      secScope === "tenant" &&
      s.type !== "api_key" &&
      (!s.allowed_project_ids || s.allowed_project_ids.length === 0) &&
      !gwSecretIds.has(s.id)
    );
  });
  const [refs, setRefs] = useState<Record<string, string>>(
    Object.fromEntries(plugin.secret_refs.map((r) => [r.env_name, r.secret_id])),
  );
  const [domains, setDomains] = useState<string[]>(version.uncovered_domains ?? []);
  const [error, setError] = useState<unknown>(null);
  const missingSecrets = m.env.filter((e) => !refs[e]);
  const approve = useApiMutation({
    mutationFn: async () => {
      // 首次批准时只保留当前版本清单声明的环境变量引用，丢弃历史遗留的无效引用；
      // 已有已批准版本时保留旧引用，避免审批前 update 因当前已生效版本缺少 env 报错。
      const nextSecretRefs = Object.entries(refs)
        .filter(([envName]) => plugin.current_version > 0 || manifestEnvSet.has(envName))
        .map(([env_name, secret_id]) => ({ env_name, secret_id }));
      await api.agentPlugins.update({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { plugin: plugin.id },
        body: { secret_refs: nextSecretRefs },
      });
      return api.agentPlugins.approveVersion({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { plugin: plugin.id, version: version.id },
        body: { allow_domains: domains },
      });
    },
    invalidate: [capKeys.all(tenant), configKeys.egress(tenant)],
    success: t("capabilities:review.approved", { name: plugin.name, version: version.version }),
    onSuccess: onClose,
    toastError: false,
  });
  const section = (label: string, items: ReactNode[]) => (
    <div className="flex flex-col gap-1">
      <span className="text-xs font-medium">{label}</span>
      {items.length === 0 ? (
        <span className="text-xs text-muted-foreground">{t("capabilities:review.none")}</span>
      ) : (
        <ul className="flex flex-col gap-0.5 text-xs">{items}</ul>
      )}
    </div>
  );
  const initialRefs = Object.fromEntries(plugin.secret_refs.map((r) => [r.env_name, r.secret_id]));
  const initialDomains = version.uncovered_domains ?? [];
  const dirty =
    JSON.stringify(refs) !== JSON.stringify(initialRefs) ||
    JSON.stringify(domains) !== JSON.stringify(initialDomains);
  const guard = useDirtyGuard({ dirty, blocked: approve.isPending, onClose });
  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>
            {t("capabilities:review.title", { name: plugin.name, version: version.version })}
          </DialogTitle>
          <DialogDescription>
            {t("capabilities:review.description", {
              manifest: `${m.name} ${m.version}`,
              sha: version.sha256.slice(0, 12),
            })}
          </DialogDescription>
        </DialogHeader>
        <div className="flex max-h-[60vh] flex-col gap-4 overflow-y-auto">
          {error ? <ErrorAlert error={error} /> : null}
          {m.hooks.length > 0 ? (
            <Alert>
              <TriangleAlertIcon />
              <AlertDescription>{t("capabilities:review.hooksWarning")}</AlertDescription>
            </Alert>
          ) : null}
          <div className="grid gap-4 sm:grid-cols-2">
            {section(
              t("capabilities:review.commands"),
              m.commands.map((c) => (
                <li key={c} className="font-mono">
                  /{c}
                </li>
              )),
            )}
            {section(
              t("capabilities:review.agents"),
              m.agents.map((c) => (
                <li key={c} className="font-mono">
                  {c}
                </li>
              )),
            )}
            {section(
              t("capabilities:review.skills"),
              m.skills.map((c) => (
                <li key={c} className="font-mono">
                  {c}
                </li>
              )),
            )}
            {section(
              t("capabilities:review.mcp"),
              m.mcp_servers.map((s) => (
                <li key={s.name} className="font-mono">
                  {s.name} <span className="text-muted-foreground">{s.url || s.command}</span>
                </li>
              )),
            )}
          </div>
          {section(
            t("capabilities:review.hooks"),
            m.hooks.map((h, i) => (
              // oxlint-disable-next-line react/no-array-index-key -- 清单中的钩子没有 ID。
              <li key={i} className="font-mono">
                <Badge variant="outline">{h.event}</Badge> {h.matcher ? `${h.matcher} → ` : ""}
                {h.command}
              </li>
            )),
          )}
          {m.env.length > 0 ? (
            <div className="flex flex-col gap-2">
              <span className="text-xs font-medium">{t("capabilities:review.env")}</span>
              {m.env.map((e) => (
                <div key={e} className="flex items-center gap-2">
                  <span className="w-48 font-mono text-xs">{e}</span>
                  <OptionSelect
                    className="w-56"
                    label={t("capabilities:review.secretFor", { env: e })}
                    value={refs[e] ?? NONE}
                    options={[
                      { value: NONE, label: t("capabilities:review.pickSecret") },
                      ...selectableSecrets.map((s) => ({ value: s.id, label: s.name })),
                    ]}
                    onChange={(v) => {
                      const next = { ...refs };
                      if (v === NONE) delete next[e];
                      else next[e] = v;
                      setRefs(next);
                    }}
                  />
                </div>
              ))}
            </div>
          ) : null}
          {m.domains.length > 0 ? (
            <div className="flex flex-col gap-2">
              <span className="text-xs font-medium">{t("capabilities:review.domains")}</span>
              {m.domains.map((d) => {
                const uncovered = (version.uncovered_domains ?? []).includes(d);
                return uncovered ? (
                  <Field key={d} orientation="horizontal">
                    <Checkbox
                      id={`review-domain-${d}`}
                      checked={domains.includes(d)}
                      onCheckedChange={(c) =>
                        setDomains(c ? [...domains, d] : domains.filter((x) => x !== d))
                      }
                    />
                    <FieldLabel htmlFor={`review-domain-${d}`} className="font-mono font-normal">
                      {d}
                    </FieldLabel>
                  </Field>
                ) : (
                  <span key={d} className="flex items-center gap-2 font-mono text-xs">
                    {d}{" "}
                    <Badge variant="secondary">{t("capabilities:egress.statuses.allowed")}</Badge>
                  </span>
                );
              })}
            </div>
          ) : null}
        </div>
        <DialogFooter>
          <Button variant="outline" disabled={approve.isPending} onClick={guard.requestClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button
            disabled={missingSecrets.length > 0 || approve.isPending}
            onClick={() => {
              setError(null);
              approve.mutate(undefined, { onError: setError });
            }}
          >
            {approve.isPending ? <Spinner data-icon="inline-start" /> : null}
            {missingSecrets.length > 0
              ? t("capabilities:review.needSecrets", { count: missingSecrets.length })
              : t("capabilities:review.approve")}
          </Button>
        </DialogFooter>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
