import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  BlocksIcon,
  BotIcon,
  CircleCheckIcon,
  CircleXIcon,
  FileTextIcon,
  PlugIcon,
  ServerCogIcon,
} from "~/components/icons";
import { type ReactNode, useState, useSyncExternalStore } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Card, CardAction, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { useCan } from "~/features/access/useCan";
import { useAuditActionLabel, useAuditResourceTypeLabel } from "~/features/audit/actionLabels";
import { dashboardAuditQuery } from "~/features/audit/api";
import {
  instructionsQuery,
  mcpQuery,
  pluginsQuery,
  skillsQuery,
  subagentsQuery,
} from "~/features/capabilities/api";
import { dashboardOperationsQuery } from "~/features/dashboard/api";
import { useMemberNames } from "~/features/projects/api";
import { ensureNamespaces, isLocale, type Namespace } from "~/i18n";
import { formatRelative } from "~/lib/format";

type FeedsProps = { tenant: string };
type FeedCardProps = {
  title: string;
  more?: ReactNode;
  loading: boolean;
  error: unknown;
  onRetry?: () => void;
  empty: boolean;
  children: ReactNode;
};

type I18nBundleSource = ReturnType<typeof useTranslation>["i18n"];

function subscribeI18nBundle(i18n: I18nBundleSource, onStoreChange: () => void) {
  i18n.on?.("loaded", onStoreChange);
  i18n.on?.("languageChanged", onStoreChange);
  i18n.store?.on?.("added", onStoreChange);
  i18n.store?.on?.("removed", onStoreChange);
  return () => {
    i18n.off?.("loaded", onStoreChange);
    i18n.off?.("languageChanged", onStoreChange);
    i18n.store?.off?.("added", onStoreChange);
    i18n.store?.off?.("removed", onStoreChange);
  };
}

function readBundleSnapshot(i18n: I18nBundleSource, ns: Namespace): string {
  const lang = i18n.resolvedLanguage ?? i18n.language;
  return `${lang}\0${i18n.hasResourceBundle(lang, ns) ? "1" : "0"}`;
}

async function reloadNamespace(
  i18n: { loadNamespaces: (ns: Namespace) => Promise<unknown> },
  ns: Namespace,
  targetLang: string,
) {
  await ensureNamespaces([ns], isLocale(targetLang) ? targetLang : undefined);
  await i18n.loadNamespaces(ns);
}

function useDeferredNamespace(ns: Namespace) {
  const { t, i18n, ready } = useTranslation(["dashboard", ns]);
  const bundleSnapshot = useSyncExternalStore(
    (onStoreChange) => subscribeI18nBundle(i18n, onStoreChange),
    () => readBundleSnapshot(i18n, ns),
    () => readBundleSnapshot(i18n, ns),
  );
  const sep = bundleSnapshot.lastIndexOf("\0");
  const lang = bundleSnapshot.slice(0, sep);
  const hasBundle = bundleSnapshot.slice(sep + 1) === "1";
  const [retryState, setRetryState] = useState<{
    lang: string;
    retrying: boolean;
    error: unknown;
  }>({ lang, retrying: false, error: null });

  const isCurrentLang = retryState.lang === lang;
  const retrying = isCurrentLang && retryState.retrying;
  const retryError = isCurrentLang ? retryState.error : null;

  const retry = () => {
    const targetLang = i18n.resolvedLanguage ?? i18n.language;
    setRetryState({ lang: targetLang, retrying: true, error: null });
    void reloadNamespace(i18n, ns, targetLang).then(
      () => {
        setRetryState((prev) =>
          prev.lang === targetLang ? { lang: targetLang, retrying: false, error: null } : prev,
        );
      },
      (err: unknown) => {
        setRetryState((prev) =>
          prev.lang === targetLang ? { lang: targetLang, retrying: false, error: err } : prev,
        );
      },
    );
  };

  const loading = !hasBundle && (!ready || retrying);
  const failed = !hasBundle && ready && !retrying;
  const error = failed ? (retryError ?? new Error(`Failed to load namespace ${ns}`)) : null;

  return { t, i18n, loading, error, retry };
}

const LIMIT = 6;

function compareUpdatedDesc(a: { updated_at: string }, b: { updated_at: string }): number {
  if (a.updated_at === b.updated_at) return 0;
  return b.updated_at.localeCompare(a.updated_at);
}

export function selectTopRecent<T extends { updated_at: string }>(
  items: readonly T[],
  limit: number,
): T[] {
  if (limit <= 0 || items.length === 0) return [];
  const top: T[] = [];
  for (let i = 0; i < items.length; i += 1) {
    const item = items[i]!;
    if (top.length === limit && compareUpdatedDesc(item, top[limit - 1]!) >= 0) continue;
    let pos = top.length;
    if (pos === limit) {
      pos = limit - 1;
    } else {
      top.push(item);
    }
    while (pos > 0 && compareUpdatedDesc(item, top[pos - 1]!) < 0) {
      top[pos] = top[pos - 1]!;
      pos -= 1;
    }
    top[pos] = item;
  }
  return top;
}

type RawCapability = {
  id: string;
  name: string;
  description?: string;
  updated_at: string;
};

type CapabilityFeedItem = RawCapability & {
  kind: "skill" | "mcp" | "plugin" | "instruction" | "subagent";
  icon: typeof BlocksIcon;
};

function selectTopRecentCapabilities(
  buckets: readonly {
    items: readonly RawCapability[] | undefined;
    kind: CapabilityFeedItem["kind"];
    icon: typeof BlocksIcon;
  }[],
  limit: number,
): CapabilityFeedItem[] {
  if (limit <= 0) return [];
  const top: CapabilityFeedItem[] = [];
  for (let b = 0; b < buckets.length; b += 1) {
    const bucket = buckets[b]!;
    const list = bucket.items;
    if (!list || list.length === 0) continue;
    for (let i = 0; i < list.length; i += 1) {
      const raw = list[i]!;
      if (top.length === limit && compareUpdatedDesc(raw, top[limit - 1]!) >= 0) continue;
      const entry: CapabilityFeedItem = {
        id: raw.id,
        name: raw.name,
        description: raw.description,
        updated_at: raw.updated_at,
        kind: bucket.kind,
        icon: bucket.icon,
      };
      let pos = top.length;
      if (pos === limit) {
        pos = limit - 1;
      } else {
        top.push(entry);
      }
      while (pos > 0 && compareUpdatedDesc(entry, top[pos - 1]!) < 0) {
        top[pos] = top[pos - 1]!;
        pos -= 1;
      }
      top[pos] = entry;
    }
  }
  return top;
}

export function DashboardFeeds({ tenant }: FeedsProps) {
  const canInstances = useCan("instances.view");
  const canCaps = useCan("capabilities.view");
  const canAudit = useCan("audit.view");
  return (
    <div className="grid gap-6 @3xl:grid-cols-2 @5xl:grid-cols-3">
      {canInstances ? <RecentTasks tenant={tenant} /> : null}
      {canCaps ? <RecentCapabilities tenant={tenant} /> : null}
      {canAudit ? <RecentActivity tenant={tenant} /> : null}
    </div>
  );
}

function FeedCard({ title, more, loading, error, onRetry, empty, children }: FeedCardProps) {
  const { t } = useTranslation("dashboard");
  return (
    <Card className="gap-0 py-0">
      <CardHeader className="border-b py-4">
        <CardTitle>{title}</CardTitle>
        {more ? <CardAction>{more}</CardAction> : null}
      </CardHeader>
      <CardContent className="px-0">
        {loading ? (
          <div className="flex flex-col gap-3 p-5">
            {Array.from({ length: 4 }, (_, i) => (
              <Skeleton key={i} className="h-9" />
            ))}
          </div>
        ) : error ? (
          <div className="p-5">
            <ErrorAlert error={error} onRetry={onRetry} />
          </div>
        ) : empty ? (
          <p className="p-5 text-xs text-muted-foreground">{t("feeds.empty")}</p>
        ) : (
          <ul className="divide-y">{children}</ul>
        )}
      </CardContent>
    </Card>
  );
}

type MoreLinkProps = {
  to: "/t/$tenantSlug/operations" | "/t/$tenantSlug/capabilities" | "/t/$tenantSlug/audit";
  tenant: string;
  children: ReactNode;
};

function MoreLink({ to, tenant, children }: MoreLinkProps) {
  return (
    <Link
      to={to}
      params={{ tenantSlug: tenant }}
      className="flex items-center gap-1 text-xs font-medium text-primary hover:underline"
    >
      {children}
    </Link>
  );
}

function RecentTasks({ tenant }: FeedsProps) {
  const {
    t,
    i18n,
    loading: nsLoading,
    error: nsError,
    retry: retryNs,
  } = useDeferredNamespace("instances");
  const [scope, setScope] = useState<"user" | "all">("user");
  const q = useQuery(dashboardOperationsQuery(tenant, scope === "user" ? "user" : undefined));
  const items = (q.data?.items ?? []).slice(0, LIMIT);
  const members = useMemberNames(
    tenant,
    items
      .filter((op) => op.actor_type !== "system" && op.requested_by)
      .map((op) => op.requested_by!),
  );
  const opTypeLabel = (type: string) => {
    const key = `instances:operation.types.${type}`;
    return i18n.exists(key) ? t(key as never) : type;
  };
  return (
    <FeedCard
      title={t("dashboard:feeds.tasks")}
      loading={q.isPending || nsLoading}
      error={q.error ?? nsError}
      onRetry={
        q.error
          ? () => {
              void q.refetch();
              if (nsError) retryNs();
            }
          : nsError
            ? retryNs
            : undefined
      }
      empty={items.length === 0}
      more={
        <div className="flex items-center gap-2.5">
          <ToggleGroup
            variant="outline"
            size="sm"
            aria-label={t("dashboard:feeds.taskScope.label")}
            value={[scope]}
            onValueChange={(v) => {
              if (v[0] === "user" || v[0] === "all") setScope(v[0]);
            }}
          >
            <ToggleGroupItem value="user" className="h-6 px-2 text-xs">
              {t("dashboard:feeds.taskScope.user")}
            </ToggleGroupItem>
            <ToggleGroupItem value="all" className="h-6 px-2 text-xs">
              {t("dashboard:feeds.taskScope.all")}
            </ToggleGroupItem>
          </ToggleGroup>
          <MoreLink to="/t/$tenantSlug/operations" tenant={tenant}>
            {t("dashboard:feeds.viewAll")}
          </MoreLink>
        </div>
      }
    >
      {items.map((op) => {
        const actor =
          op.actor_type === "system"
            ? t("instances:activity.system")
            : op.requested_by
              ? members.name(op.requested_by)
              : "";
        return (
          <li key={op.id}>
            <Link
              to="/t/$tenantSlug/operations/$operationId"
              params={{ tenantSlug: tenant, operationId: op.id }}
              className="flex items-center gap-3 px-5 py-3 transition-colors hover:bg-muted/40"
            >
              <div className="flex min-w-0 flex-1 flex-col">
                <span className="truncate text-sm font-medium">
                  {opTypeLabel(op.type)} / {op.instance_name || op.instance_id}
                </span>
                {actor ? (
                  <span className="truncate text-xs text-muted-foreground">{actor}</span>
                ) : null}
              </div>
              <StatusBadge kind="operation" status={op.status} />
              <span className="w-20 shrink-0 text-right text-xs text-muted-foreground tabular-nums">
                {formatRelative(op.created_at)}
              </span>
            </Link>
          </li>
        );
      })}
    </FeedCard>
  );
}

function RecentCapabilities({ tenant }: FeedsProps) {
  const { t } = useTranslation(["dashboard", "nav"]);
  const skills = useQuery(skillsQuery(tenant));
  const mcp = useQuery(mcpQuery(tenant));
  const plugins = useQuery(pluginsQuery(tenant));
  const instructions = useQuery(instructionsQuery(tenant));
  const subagents = useQuery(subagentsQuery(tenant));
  const items = selectTopRecentCapabilities(
    [
      { items: skills.data?.items, kind: "skill", icon: BlocksIcon },
      { items: mcp.data?.items, kind: "mcp", icon: ServerCogIcon },
      { items: plugins.data?.items, kind: "plugin", icon: PlugIcon },
      { items: instructions.data?.items, kind: "instruction", icon: FileTextIcon },
      { items: subagents.data?.items, kind: "subagent", icon: BotIcon },
    ],
    LIMIT,
  );
  return (
    <FeedCard
      title={t("dashboard:feeds.capabilities")}
      loading={
        skills.isPending ||
        mcp.isPending ||
        plugins.isPending ||
        instructions.isPending ||
        subagents.isPending
      }
      error={skills.error ?? mcp.error ?? plugins.error ?? instructions.error ?? subagents.error}
      empty={items.length === 0}
      more={
        <MoreLink to="/t/$tenantSlug/capabilities" tenant={tenant}>
          {t("dashboard:feeds.viewAll")}
        </MoreLink>
      }
    >
      {items.map((c) => {
        const capTab =
          c.kind === "skill"
            ? "skills"
            : c.kind === "mcp"
              ? "mcp"
              : c.kind === "plugin"
                ? "plugins"
                : c.kind === "instruction"
                  ? "instructions"
                  : "subagents";
        return (
          <li key={c.id}>
            <Link
              to="/t/$tenantSlug/capabilities"
              params={{ tenantSlug: tenant }}
              search={{ tab: capTab }}
              className="flex items-center gap-3 px-5 py-3 transition-colors hover:bg-muted/40"
            >
              <span className="flex size-8 shrink-0 items-center justify-center rounded-md bg-muted text-muted-foreground">
                <c.icon className="size-4" />
              </span>
              <div className="flex min-w-0 flex-1 flex-col">
                <span className="truncate text-sm font-medium">{c.name}</span>
                <span className="truncate text-xs text-muted-foreground">
                  {c.description || t(`dashboard:feeds.kind.${c.kind}`)}
                </span>
              </div>
              <span className="shrink-0 text-xs text-muted-foreground tabular-nums">
                {formatRelative(c.updated_at)}
              </span>
            </Link>
          </li>
        );
      })}
    </FeedCard>
  );
}

function RecentActivity({ tenant }: FeedsProps) {
  const { t, loading: nsLoading, error: nsError, retry: retryNs } = useDeferredNamespace("audit");
  const actionLabel = useAuditActionLabel();
  const resourceTypeLabel = useAuditResourceTypeLabel();
  const q = useQuery(dashboardAuditQuery(tenant, LIMIT));
  const items = (q.data?.items ?? []).slice(0, LIMIT);
  const members = useMemberNames(
    tenant,
    items.filter((e) => e.actor_type !== "system").map((e) => e.actor_id),
  );
  return (
    <FeedCard
      title={t("dashboard:feeds.activity")}
      loading={q.isPending || nsLoading}
      error={q.error ?? nsError}
      onRetry={
        q.error
          ? () => {
              void q.refetch();
              if (nsError) retryNs();
            }
          : nsError
            ? retryNs
            : undefined
      }
      empty={items.length === 0}
      more={
        <MoreLink to="/t/$tenantSlug/audit" tenant={tenant}>
          {t("dashboard:feeds.viewAll")}
        </MoreLink>
      }
    >
      {items.map((log) => {
        const actor = log.actor_type === "system" ? t("audit:system") : members.name(log.actor_id);
        const ok = log.result === "success";
        return (
          <li key={log.id}>
            <Link
              to="/t/$tenantSlug/audit"
              params={{ tenantSlug: tenant }}
              search={{
                action: log.action,
                resource_type: log.resource_type || undefined,
              }}
              className="flex items-start gap-3 px-5 py-3 transition-colors hover:bg-muted/40"
            >
              {ok ? (
                <CircleCheckIcon
                  aria-hidden="true"
                  className="mt-0.5 size-4 shrink-0 text-muted-foreground"
                />
              ) : (
                <CircleXIcon
                  aria-hidden="true"
                  className="mt-0.5 size-4 shrink-0 text-error-foreground"
                />
              )}
              <span className="sr-only">{t(`audit:results.${log.result}`)}</span>
              <div className="flex min-w-0 flex-1 flex-col">
                <span className="truncate text-sm font-medium">{actionLabel(log.action)}</span>
                <span className="truncate text-xs text-muted-foreground">
                  {resourceTypeLabel(log.resource_type)} / {actor}
                </span>
              </div>
              <span className="shrink-0 text-xs text-muted-foreground tabular-nums">
                {formatRelative(log.created_at)}
              </span>
            </Link>
          </li>
        );
      })}
    </FeedCard>
  );
}
