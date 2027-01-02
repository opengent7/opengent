import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { TriangleAlertIcon } from "~/components/icons";
import { memo, type ReactNode, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { FormDialogFooter } from "~/components/FormDialogFooter";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Checkbox } from "~/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldLabel } from "~/components/ui/field";
import { capKeys, mcpQuery } from "~/features/capabilities/api";
import { gatewayMcpSecretIds } from "~/features/capabilities/secretFilter";
import { configKeys, secretsQuery } from "~/features/config/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";
import { useRowWindow } from "~/hooks/useRowWindow";

type Plugin = components["schemas"]["AgentPlugin"];
type Version = components["schemas"]["AgentPluginVersion"];
type SelectOption = { value: string; label: string };

const NONE = "__none__";
const DOMAIN_ROW_HEIGHT = 32;
const DOMAIN_VIEWPORT_HEIGHT = 240;
const DOMAIN_VIRTUAL_THRESHOLD = 50;

function sameStringRecord(a: Record<string, string>, b: Record<string, string>): boolean {
  const keysA = Object.keys(a);
  const keysB = Object.keys(b);
  if (keysA.length !== keysB.length) return false;
  for (let i = 0; i < keysA.length; i++) {
    const k = keysA[i]!;
    if (!Object.prototype.hasOwnProperty.call(b, k) || a[k] !== b[k]) return false;
  }
  return true;
}

function sameStringSet(a: ReadonlySet<string>, b: ReadonlySet<string>): boolean {
  if (a.size !== b.size) return false;
  for (const x of a) {
    if (!b.has(x)) return false;
  }
  return true;
}

const PluginEnvRow = memo(function PluginEnvRow({
  envName,
  value,
  options,
  onChange,
}: {
  envName: string;
  value: string;
  options: SelectOption[];
  onChange: (envName: string, secretId: string) => void;
}) {
  const { t } = useTranslation("capabilities");
  return (
    <div className="flex items-center gap-2">
      <span className="w-48 font-mono text-xs">{envName}</span>
      <OptionSelect
        className="w-56"
        label={t("review.secretFor", { env: envName })}
        value={value}
        options={options}
        onChange={(v) => onChange(envName, v)}
      />
    </div>
  );
});

const PluginDomainRow = memo(function PluginDomainRow({
  domain,
  uncovered,
  checked,
  onToggle,
}: {
  domain: string;
  uncovered: boolean;
  checked: boolean;
  onToggle: (domain: string, checked: boolean) => void;
}) {
  const { t } = useTranslation("capabilities");
  if (uncovered) {
    return (
      <div className="flex h-8 shrink-0 items-center">
        <Field orientation="horizontal" className="min-w-0 flex-1">
          <Checkbox
            id={`review-domain-${domain}`}
            checked={checked}
            onCheckedChange={(c) => onToggle(domain, Boolean(c))}
          />
          <FieldLabel
            htmlFor={`review-domain-${domain}`}
            className="min-w-0 flex-1 font-mono font-normal"
            title={domain}
          >
            <span className="truncate">{domain}</span>
          </FieldLabel>
        </Field>
      </div>
    );
  }
  return (
    <div className="flex h-8 shrink-0 items-center gap-2">
      <span className="min-w-0 flex-1 truncate font-mono text-xs" title={domain}>
        {domain}
      </span>
      <Badge className="shrink-0" variant="secondary">
        {t("egress.statuses.allowed")}
      </Badge>
    </div>
  );
});

function PluginDomainsList({
  domains,
  uncoveredSet,
  selectedDomains,
  onToggle,
}: {
  domains: readonly string[];
  uncoveredSet: ReadonlySet<string>;
  selectedDomains: ReadonlySet<string>;
  onToggle: (domain: string, checked: boolean) => void;
}) {
  const { t } = useTranslation("capabilities");
  const {
    range: domainRange,
    ref: domainsScrollerRef,
    enabled: domainsWindowed,
  } = useRowWindow<HTMLDivElement>(
    domains.length,
    DOMAIN_ROW_HEIGHT,
    DOMAIN_VIEWPORT_HEIGHT,
    DOMAIN_VIRTUAL_THRESHOLD,
  );
  const visibleDomains = domainsWindowed
    ? domains.slice(domainRange.startIndex, domainRange.endIndex)
    : domains;
  if (!domainsWindowed) {
    return (
      <div className="flex flex-col" aria-label={t("review.domains")}>
        {domains.map((d) => {
          const uncovered = uncoveredSet.has(d);
          return (
            <PluginDomainRow
              key={d}
              domain={d}
              uncovered={uncovered}
              checked={uncovered && selectedDomains.has(d)}
              onToggle={onToggle}
            />
          );
        })}
      </div>
    );
  }
  return (
    <div
      ref={domainsScrollerRef}
      aria-label={t("review.domains")}
      className="max-h-60 overflow-y-auto pr-1"
    >
      {domainRange.topSpacer > 0 ? (
        <div aria-hidden="true" style={{ height: domainRange.topSpacer, flexShrink: 0 }} />
      ) : null}
      <div className="flex flex-col">
        {visibleDomains.map((d) => {
          const uncovered = uncoveredSet.has(d);
          return (
            <PluginDomainRow
              key={d}
              domain={d}
              uncovered={uncovered}
              checked={uncovered && selectedDomains.has(d)}
              onToggle={onToggle}
            />
          );
        })}
      </div>
      {domainRange.bottomSpacer > 0 ? (
        <div aria-hidden="true" style={{ height: domainRange.bottomSpacer, flexShrink: 0 }} />
      ) : null}
    </div>
  );
}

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
  const secretOptions: SelectOption[] = [
    { value: NONE, label: t("capabilities:review.pickSecret") },
    ...selectableSecrets.map((s) => ({ value: s.id, label: s.name })),
  ];
  const uncoveredSet = new Set(version.uncovered_domains ?? []);
  const initialRefs = Object.fromEntries(plugin.secret_refs.map((r) => [r.env_name, r.secret_id]));
  const [refs, setRefs] = useState<Record<string, string>>(initialRefs);
  const [selectedDomains, setSelectedDomains] = useState<ReadonlySet<string>>(
    () => new Set(version.uncovered_domains ?? []),
  );
  const [error, setError] = useState<unknown>(null);

  const [handleSecretChange] = useState(
    () => (envName: string, secretId: string) =>
      setRefs((prev) => {
        if (secretId === NONE) {
          if (!(envName in prev)) return prev;
          const next = { ...prev };
          delete next[envName];
          return next;
        }
        if (prev[envName] === secretId) return prev;
        return { ...prev, [envName]: secretId };
      }),
  );
  const [handleDomainToggle] = useState(
    () => (domain: string, checked: boolean) =>
      setSelectedDomains((prev) => {
        if (checked === prev.has(domain)) return prev;
        const next = new Set(prev);
        if (checked) next.add(domain);
        else next.delete(domain);
        return next;
      }),
  );

  const missingSecrets = m.env.filter((e) => !refs[e]);
  const approve = useApiMutation({
    mutationFn: async () => {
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
        body: { allow_domains: [...selectedDomains] },
      });
    },
    invalidate: [
      capKeys.kind(tenant, "plugin"),
      capKeys.assignmentLists(tenant),
      configKeys.egress(tenant),
    ],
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
  const dirty =
    !sameStringRecord(refs, initialRefs) || !sameStringSet(selectedDomains, uncoveredSet);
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
                <Badge variant="outline">{h.event}</Badge> {h.matcher ? `${h.matcher}: ` : ""}
                {h.command}
              </li>
            )),
          )}
          {m.env.length > 0 ? (
            <div className="flex flex-col gap-2">
              <span className="text-xs font-medium">{t("capabilities:review.env")}</span>
              {m.env.map((e) => (
                <PluginEnvRow
                  key={e}
                  envName={e}
                  value={refs[e] ?? NONE}
                  options={secretOptions}
                  onChange={handleSecretChange}
                />
              ))}
            </div>
          ) : null}
          {m.domains.length > 0 ? (
            <div className="flex flex-col gap-2">
              <span className="text-xs font-medium">{t("capabilities:review.domains")}</span>
              <PluginDomainsList
                domains={m.domains}
                uncoveredSet={uncoveredSet}
                selectedDomains={selectedDomains}
                onToggle={handleDomainToggle}
              />
            </div>
          ) : null}
        </div>
        <FormDialogFooter
          cancelLabel={t("common:actions.cancel")}
          submitLabel={
            missingSecrets.length > 0
              ? t("capabilities:review.needSecrets", { count: missingSecrets.length })
              : t("capabilities:review.approve")
          }
          onCancel={guard.requestClose}
          onSubmit={() => {
            setError(null);
            approve.mutate(undefined, { onError: setError });
          }}
          disabled={missingSecrets.length > 0}
          saving={approve.isPending}
        />
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
