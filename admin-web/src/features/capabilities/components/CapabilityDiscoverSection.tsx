import type { components } from "@opengent/sdk";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  CheckIcon,
  DownloadIcon,
  ExternalLinkIcon,
  FolderGit2Icon,
  InfoIcon,
  PlusIcon,
  SearchIcon,
  ShieldAlertIcon,
  TriangleAlertIcon,
} from "lucide-react";
import { useEffect, useId, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription } from "~/components/ui/alert";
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
import { Checkbox } from "~/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { toast } from "~/components/ui/toast";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import {
  batchImportSkills,
  capKeys,
  marketplaceQuery,
  type ProbeSkillCandidate,
  probeSkillSource,
} from "~/features/capabilities/api";
import { AgentPicker, type AgentKind } from "~/features/capabilities/components/AgentPicker";
import { CAPABILITY_NAME_RE } from "~/features/capabilities/limits";
import { filterMcpSecrets } from "~/features/capabilities/secretFilter";
import { secretsQuery } from "~/features/config/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useApiMutation } from "~/hooks/useApiMutation";
import { safeHttpsUrl } from "~/lib/safeUrl";
import { useDebouncedValue } from "~/hooks/useDebouncedValue";

export type MarketplaceItem = components["schemas"]["CapabilityMarketplaceItem"];
export type MarketplaceParam = components["schemas"]["CapabilityMarketplaceParam"];
export type CustomMcpPrefill = components["schemas"]["CapabilityMarketplaceCustomMcp"];
type BindingInput = components["schemas"]["CapabilityMarketplaceBindingInput"];
export type InstallMarketplaceResult = Awaited<
  ReturnType<typeof api.capabilities.installMarketplaceItem>
>;

const ALL_CATEGORIES = "__all__";
const NO_SECRET = "__none__";

type SkillRepoGroup = {
  kind: "repo";
  repo: string;
  items: MarketplaceItem[];
  totalInstalls: number;
};

type DiscoverEntry = { kind: "item"; item: MarketplaceItem } | SkillRepoGroup;

function groupSkillEntries(items: readonly MarketplaceItem[]): DiscoverEntry[] {
  const byRepo = new Map<string, SkillRepoGroup>();
  const out: DiscoverEntry[] = [];
  for (const item of items) {
    const repo = item.git?.repo?.trim();
    if (!repo) {
      out.push({ kind: "item", item });
      continue;
    }
    const key = repo.toLowerCase();
    let g = byRepo.get(key);
    if (!g) {
      g = { kind: "repo", repo, items: [], totalInstalls: 0 };
      byRepo.set(key, g);
      out.push(g);
    }
    g.items.push(item);
    g.totalInstalls += item.installs ?? 0;
  }
  return out.map((e) =>
    e.kind === "repo" && e.items.length === 1 ? { kind: "item", item: e.items[0]! } : e,
  );
}

type CapabilityDiscoverSectionProps = {
  tenant: string;
  projectId?: string;
  kind: "skill" | "mcp" | "plugin";
  initialQuery?: string;
  compact?: boolean;
  canInstall?: boolean;
  onInstalled?: () => void;
  onAddCustomMcp?: (custom: CustomMcpPrefill) => void;
};

export function CapabilityDiscoverSection({
  tenant,
  projectId,
  kind,
  initialQuery = "",
  compact = false,
  canInstall = true,
  onInstalled,
  onAddCustomMcp,
}: CapabilityDiscoverSectionProps) {
  const { t } = useTranslation(["capabilities", "common"]);
  const [q, setQ] = useState(initialQuery);
  const [prevInitialQuery, setPrevInitialQuery] = useState(initialQuery);
  const [category, setCategory] = useState("");
  const [cursorStack, setCursorStack] = useState<string[]>([]);
  const [installing, setInstalling] = useState<MarketplaceItem | null>(null);
  const [repoGroup, setRepoGroup] = useState<SkillRepoGroup | null>(null);

  if (initialQuery !== prevInitialQuery) {
    setPrevInitialQuery(initialQuery);
    if (initialQuery) {
      setQ(initialQuery);
      setCursorStack([]);
    }
  }

  const pageToken = cursorStack[cursorStack.length - 1];
  const trimmedQ = q.trim();
  const debouncedQ = useDebouncedValue(trimmedQ, 250);
  const effectiveQ = trimmedQ === "" ? "" : debouncedQ;
  const query = useQuery(
    marketplaceQuery(tenant, {
      kind,
      category,
      q: effectiveQ,
      projectId,
      pageToken,
      pageSize: compact ? 12 : 24,
    }),
  );

  const items = query.data?.items ?? [];
  const categories = query.data?.categories ?? [];
  const entries: DiscoverEntry[] =
    kind === "skill" ? groupSkillEntries(items) : items.map((item) => ({ kind: "item", item }));
  const custom = kind === "mcp" ? query.data?.custom : undefined;

  const resetPaging = () => setCursorStack([]);

  return (
    <section className="flex flex-col gap-4">
      {!compact ? (
        <div className="flex flex-wrap items-baseline justify-between gap-2 border-t pt-5">
          <div>
            <h2 className="text-base font-semibold">{t(`capabilities:discover.title.${kind}`)}</h2>
            <p className="text-xs text-muted-foreground">
              {t(`capabilities:discover.description.${kind}`)}
            </p>
          </div>
          {query.data ? (
            <div className="flex items-center gap-2 text-xs text-muted-foreground tabular-nums">
              {query.data.source && query.data.source !== "offline" ? (
                <Badge variant="outline" className="text-[11px]">
                  {t(`capabilities:marketplace.sources.${query.data.source}`)}
                </Badge>
              ) : null}
              <span>{t("capabilities:marketplace.totalCount", { total: query.data.total })}</span>
            </div>
          ) : null}
        </div>
      ) : null}

      <div className="flex flex-wrap items-center gap-2">
        <div className="relative min-w-56 flex-1">
          <SearchIcon className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
          <Input
            aria-label={t(`capabilities:discover.searchPlaceholder.${kind}`)}
            className="pl-8"
            placeholder={t(`capabilities:discover.searchPlaceholder.${kind}`)}
            value={q}
            onChange={(e) => {
              setQ(e.target.value);
              resetPaging();
            }}
          />
        </div>
        {categories.length > 1 ? (
          <OptionSelect
            className="w-40"
            label={t("capabilities:marketplace.allCategories")}
            value={category || ALL_CATEGORIES}
            options={[
              { value: ALL_CATEGORIES, label: t("capabilities:marketplace.allCategories") },
              ...categories.map((c) => ({ value: c, label: c })),
            ]}
            onChange={(v) => {
              setCategory(v === ALL_CATEGORIES ? "" : v);
              resetPaging();
            }}
          />
        ) : null}
      </div>

      {query.data?.degraded ? (
        <Alert>
          <TriangleAlertIcon />
          <AlertDescription>{t("capabilities:marketplace.degradedNotice")}</AlertDescription>
        </Alert>
      ) : null}

      {custom && effectiveQ && effectiveQ === trimmedQ ? (
        <div className="flex flex-wrap items-center justify-between gap-3 rounded-lg border bg-muted/30 px-4 py-3 text-sm">
          <span>
            {items.length > 0
              ? t("capabilities:discover.customAtOthers", { q: effectiveQ })
              : t("capabilities:discover.customAtNone", { q: effectiveQ })}
          </span>
          {canInstall && onAddCustomMcp ? (
            <Button
              type="button"
              size="sm"
              variant="outline"
              onClick={() => onAddCustomMcp(custom)}
            >
              <PlusIcon data-icon="inline-start" />
              {t("capabilities:discover.addYourself", { name: custom.name })}
            </Button>
          ) : null}
        </div>
      ) : null}

      {query.isError ? (
        <ErrorAlert error={query.error} />
      ) : query.isPending ? (
        <div className="flex justify-center py-8">
          <Spinner />
        </div>
      ) : entries.length === 0 ? (
        <Card>
          <CardContent className="flex flex-col items-center gap-1 py-8 text-center">
            <p className="text-sm font-medium">{t("capabilities:marketplace.emptyTitle")}</p>
            <p className="text-xs text-muted-foreground">
              {t("capabilities:marketplace.emptyDescription")}
            </p>
          </CardContent>
        </Card>
      ) : (
        <>
          <div
            className={
              compact
                ? "grid max-h-[42vh] gap-3 overflow-y-auto pr-1 sm:grid-cols-2"
                : "grid gap-3 md:grid-cols-2 xl:grid-cols-3"
            }
          >
            {entries.map((entry) =>
              entry.kind === "repo" ? (
                <Card key={`repo:${entry.repo}`} className="flex flex-col justify-between">
                  <CardHeader className="pb-2">
                    <div className="flex items-start justify-between gap-2">
                      <div className="min-w-0">
                        <CardTitle className="flex items-center gap-1.5 truncate text-sm">
                          <FolderGit2Icon className="size-3.5 shrink-0 text-muted-foreground" />
                          <span className="truncate">{entry.repo}</span>
                        </CardTitle>
                        <p className="text-[11px] text-muted-foreground">
                          {t("capabilities:discover.repoSkillCount", { count: entry.items.length })}
                        </p>
                      </div>
                      {entry.items.every((it) => it.installed) ? (
                        <Badge variant="secondary" className="shrink-0 gap-1">
                          <CheckIcon className="size-3" />
                          {t("capabilities:marketplace.installed")}
                        </Badge>
                      ) : null}
                    </div>
                    <CardDescription className="line-clamp-2 text-xs">
                      {entry.items.map((x) => x.title).join(", ")}
                    </CardDescription>
                  </CardHeader>
                  <CardContent className="pb-2">
                    <div className="flex flex-wrap items-center gap-1.5">
                      <Badge variant="outline" className="text-[11px]">
                        {t("capabilities:discover.repoBadge")}
                      </Badge>
                      {entry.totalInstalls > 0 ? (
                        <span className="text-[11px] text-muted-foreground tabular-nums">
                          {t("capabilities:marketplace.installs", { count: entry.totalInstalls })}
                        </span>
                      ) : null}
                    </div>
                  </CardContent>
                  <CardFooter className="justify-between gap-2 border-t pt-3">
                    {(() => {
                      const repoHref = safeHttpsUrl(`https://github.com/${entry.repo}`);
                      return repoHref ? (
                        <a
                          href={repoHref}
                          target="_blank"
                          rel="noopener noreferrer"
                          className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
                        >
                          <ExternalLinkIcon className="size-3" />
                          {t("capabilities:marketplace.repoLink")}
                        </a>
                      ) : (
                        <span />
                      );
                    })()}
                    {canInstall ? (
                      <Button
                        type="button"
                        size="sm"
                        variant={entry.items.every((it) => it.installed) ? "outline" : "default"}
                        onClick={() => setRepoGroup(entry)}
                      >
                        <DownloadIcon data-icon="inline-start" />
                        {t("capabilities:discover.chooseSkills")}
                      </Button>
                    ) : null}
                  </CardFooter>
                </Card>
              ) : (
                <Card key={entry.item.id} className="flex flex-col justify-between">
                  <CardHeader className="pb-2">
                    <div className="flex items-start justify-between gap-2">
                      <div className="min-w-0">
                        <CardTitle className="truncate text-sm">{entry.item.title}</CardTitle>
                        <p className="truncate font-mono text-[11px] text-muted-foreground">
                          {entry.item.suggested_name}
                        </p>
                      </div>
                      {entry.item.installed ? (
                        <Badge variant="secondary" className="shrink-0 gap-1">
                          <CheckIcon className="size-3" />
                          {t("capabilities:marketplace.installed")}
                        </Badge>
                      ) : null}
                    </div>
                    <CardDescription className="line-clamp-2 text-xs">
                      {entry.item.description}
                    </CardDescription>
                  </CardHeader>
                  <CardContent className="pb-2">
                    <div className="flex flex-wrap items-center gap-1.5">
                      {entry.item.match ? (
                        <Badge variant="secondary" className="text-[11px]">
                          {t("capabilities:discover.exactMatch")}
                        </Badge>
                      ) : null}
                      {entry.item.origin === "online" ? (
                        <Badge variant="outline" className="text-[11px]">
                          {t("capabilities:marketplace.originOnline")}
                        </Badge>
                      ) : null}
                      {entry.item.category ? (
                        <Badge variant="outline" className="text-[11px]">
                          {entry.item.category}
                        </Badge>
                      ) : null}
                      {entry.item.mcp_remote ? (
                        <Badge variant="outline" className="text-[11px]">
                          {t("capabilities:marketplace.transportRemote")}
                        </Badge>
                      ) : null}
                      {entry.item.mcp_stdio ? (
                        <Badge variant="outline" className="text-[11px]">
                          {t("capabilities:marketplace.transportStdio")}
                        </Badge>
                      ) : null}
                      {entry.item.stars ? (
                        <span className="text-[11px] text-muted-foreground tabular-nums">
                          {t("capabilities:marketplace.stars", { count: entry.item.stars })}
                        </span>
                      ) : null}
                      {entry.item.installs ? (
                        <span className="text-[11px] text-muted-foreground tabular-nums">
                          {t("capabilities:marketplace.installs", { count: entry.item.installs })}
                        </span>
                      ) : null}
                    </div>
                  </CardContent>
                  <CardFooter className="justify-between gap-2 border-t pt-3">
                    {(() => {
                      const repoHref = safeHttpsUrl(
                        entry.item.repository_url || entry.item.homepage_url,
                      );
                      return repoHref ? (
                        <a
                          href={repoHref}
                          target="_blank"
                          rel="noopener noreferrer"
                          className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
                        >
                          <ExternalLinkIcon className="size-3" />
                          {t("capabilities:marketplace.repoLink")}
                        </a>
                      ) : (
                        <span />
                      );
                    })()}
                    {canInstall ? (
                      <Button
                        type="button"
                        size="sm"
                        variant={entry.item.installed ? "outline" : "default"}
                        onClick={() => setInstalling(entry.item)}
                      >
                        <DownloadIcon data-icon="inline-start" />
                        {entry.item.installed
                          ? t("capabilities:marketplace.reinstall")
                          : t("capabilities:marketplace.install")}
                      </Button>
                    ) : null}
                  </CardFooter>
                </Card>
              ),
            )}
          </div>

          <div className="flex items-center justify-end gap-2">
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={cursorStack.length === 0}
              onClick={() => setCursorStack((prev) => prev.slice(0, -1))}
            >
              {t("capabilities:marketplace.prevPage")}
            </Button>
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={!query.data?.next_page_token}
              onClick={() => {
                const next = query.data?.next_page_token;
                if (next) setCursorStack((prev) => [...prev, next]);
              }}
            >
              {t("capabilities:marketplace.nextPage")}
            </Button>
          </div>
        </>
      )}

      {installing ? (
        <MarketplaceInstallDialog
          key={installing.id}
          tenant={tenant}
          projectId={projectId}
          item={installing}
          onClose={() => setInstalling(null)}
          onInstalled={() => onInstalled?.()}
        />
      ) : null}

      {repoGroup ? (
        <RepoSkillsInstallDialog
          key={repoGroup.repo}
          tenant={tenant}
          projectId={projectId}
          group={repoGroup}
          onClose={() => setRepoGroup(null)}
          onInstalled={() => onInstalled?.()}
        />
      ) : null}
    </section>
  );
}

export function MarketplaceInstallDialog({
  tenant,
  projectId,
  item,
  onClose,
  onInstalled,
}: {
  tenant: string;
  projectId?: string;
  item: MarketplaceItem;
  onClose: () => void;
  onInstalled?: (res: InstallMarketplaceResult) => void;
}) {
  const { t } = useTranslation(["capabilities", "common"]);
  const id = useId();
  const secrets = useQuery(
    secretsQuery(tenant, projectId ? { project_id: projectId } : { scope: "tenant" }),
  );
  const selectableSecrets = filterMcpSecrets(secrets.data?.items, {
    scope: projectId && item.kind !== "plugin" ? "project" : "tenant",
    projectId: item.kind !== "plugin" ? projectId : undefined,
  });

  const [name, setName] = useState(item.suggested_name);
  const [mode, setMode] = useState<"default" | "optional">(
    item.kind === "plugin" ? "optional" : "default",
  );
  const [agents, setAgents] = useState<AgentKind[]>([]);
  const [mcpTransport, setMcpTransport] = useState<"remote" | "stdio">(
    item.mcp_remote ? "remote" : "stdio",
  );
  const [deliveryMode, setDeliveryMode] = useState<"direct" | "gateway">("gateway");
  const [secretChoices, setSecretChoices] = useState<Record<string, string>>({});
  const [literalValues, setLiteralValues] = useState<Record<string, string>>(() => {
    const init: Record<string, string> = {};
    for (const p of [...(item.mcp_remote?.headers ?? []), ...(item.mcp_stdio?.env ?? [])]) {
      if (!p.secret && p.default_value) init[p.name] = p.default_value;
    }
    return init;
  });

  const activeParams: MarketplaceParam[] =
    item.kind === "mcp"
      ? mcpTransport === "remote"
        ? (item.mcp_remote?.headers ?? [])
        : (item.mcp_stdio?.env ?? [])
      : [];

  const paramsValid = activeParams.every((p) => {
    if (!p.required) return true;
    if (p.secret) return Boolean(secretChoices[p.name]);
    return Boolean((literalValues[p.name] ?? "").trim());
  });

  const valid = CAPABILITY_NAME_RE.test(name.trim()) && paramsValid;

  const install = useApiMutation({
    mutationFn: () => {
      const bindings: BindingInput[] = [];
      for (const p of activeParams) {
        if (p.secret) {
          const sid = secretChoices[p.name];
          if (sid) bindings.push({ name: p.name, secret_id: sid });
        } else {
          const val = (literalValues[p.name] ?? "").trim();
          if (val) bindings.push({ name: p.name, value: val });
        }
      }
      return api.capabilities.installMarketplaceItem({
        body: {
          id: item.id,
          scope: projectId && item.kind !== "plugin" ? "project" : "tenant",
          ...(projectId && item.kind !== "plugin" ? { project_id: projectId } : {}),
          name: name.trim(),
          mode,
          ...(item.kind !== "plugin" && agents.length > 0 ? { applicable_agents: agents } : {}),
          ...(item.kind === "mcp" ? { mcp_transport: mcpTransport } : {}),
          ...(item.kind === "mcp" && mcpTransport === "remote"
            ? { delivery_mode: deliveryMode }
            : {}),
          ...(bindings.length > 0 ? { bindings } : {}),
        },
      });
    },
    invalidate: [capKeys.all(tenant)],
    success: (res) =>
      res.status === "pending_review"
        ? t("capabilities:marketplace.dialog.pluginPendingToast", { name: res.name })
        : t("capabilities:marketplace.dialog.installedToast", { name: res.name }),
    onSuccess: (res) => {
      onClose();
      onInstalled?.(res);
    },
  });

  return (
    <Dialog open onOpenChange={(o) => !o && !install.isPending && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>
            {t("capabilities:marketplace.dialog.title", { name: item.title })}
          </DialogTitle>
        </DialogHeader>
        <div className="max-h-[68vh] overflow-y-auto pr-1">
          <FieldGroup>
            {install.isError ? <ErrorAlert error={install.error} /> : null}

            {item.kind === "plugin" ? (
              <Alert>
                <ShieldAlertIcon />
                <AlertDescription>
                  {t("capabilities:marketplace.dialog.pluginReviewNotice")}
                </AlertDescription>
              </Alert>
            ) : null}

            {item.kind === "skill" ? (
              <Alert>
                <InfoIcon />
                <AlertDescription>
                  {t("capabilities:marketplace.dialog.skillGitNotice")}
                </AlertDescription>
              </Alert>
            ) : null}

            <Field>
              <FieldLabel htmlFor={`${id}-name`}>
                {t("capabilities:marketplace.dialog.nameLabel")}
              </FieldLabel>
              <Input
                id={`${id}-name`}
                className="font-mono"
                value={name}
                disabled={install.isPending}
                onChange={(e) => setName(e.target.value)}
              />
              <FieldDescription>{t("capabilities:marketplace.dialog.nameHelp")}</FieldDescription>
            </Field>

            {item.kind !== "plugin" ? (
              <AgentPicker
                tenant={tenant}
                capability={item.kind}
                idPrefix={`${id}-agent`}
                value={agents}
                onChange={setAgents}
              />
            ) : null}

            <Field>
              <FieldLabel>{t("capabilities:fields.mode")}</FieldLabel>
              <OptionSelect
                label={t("capabilities:fields.mode")}
                value={mode}
                disabled={install.isPending}
                options={[
                  { value: "default", label: t("capabilities:modes.default") },
                  { value: "optional", label: t("capabilities:modes.optional") },
                ]}
                onChange={(v) => setMode(v as "default" | "optional")}
              />
            </Field>

            {item.kind === "mcp" && item.mcp_remote && item.mcp_stdio ? (
              <Field>
                <FieldLabel>{t("capabilities:marketplace.dialog.transportLabel")}</FieldLabel>
                <ToggleGroup
                  value={[mcpTransport]}
                  onValueChange={(vals) => {
                    const next = vals[0] as "remote" | "stdio" | undefined;
                    if (next) setMcpTransport(next);
                  }}
                  variant="outline"
                  size="sm"
                  spacing={1}
                >
                  <ToggleGroupItem value="remote">
                    {t("capabilities:marketplace.transportRemote")}
                  </ToggleGroupItem>
                  <ToggleGroupItem value="stdio">
                    {t("capabilities:marketplace.transportStdio")}
                  </ToggleGroupItem>
                </ToggleGroup>
              </Field>
            ) : null}

            {item.kind === "mcp" && mcpTransport === "remote" ? (
              <Field>
                <FieldLabel>{t("capabilities:marketplace.dialog.deliveryModeLabel")}</FieldLabel>
                <OptionSelect
                  label={t("capabilities:marketplace.dialog.deliveryModeLabel")}
                  value={deliveryMode}
                  disabled={install.isPending}
                  options={[
                    {
                      value: "gateway",
                      label: t("capabilities:marketplace.dialog.deliveryGateway"),
                    },
                    {
                      value: "direct",
                      label: t("capabilities:marketplace.dialog.deliveryDirect"),
                    },
                  ]}
                  onChange={(v) => setDeliveryMode(v as "direct" | "gateway")}
                />
              </Field>
            ) : null}

            {activeParams.length > 0 ? (
              <div className="flex flex-col gap-3 rounded-lg border bg-muted/20 p-3">
                <p className="text-xs font-medium">
                  {t("capabilities:marketplace.dialog.paramsLabel")}
                </p>
                {activeParams.map((p) => (
                  <Field key={p.name}>
                    <FieldLabel className="flex items-center gap-1.5 font-mono text-xs">
                      <span>{p.name}</span>
                      {p.required ? (
                        <Badge variant="destructive" className="h-4 px-1 text-[10px]">
                          {t("capabilities:marketplace.dialog.requiredTag")}
                        </Badge>
                      ) : null}
                      {p.secret ? (
                        <Badge variant="secondary" className="h-4 px-1 text-[10px]">
                          {t("capabilities:marketplace.dialog.secretTag")}
                        </Badge>
                      ) : null}
                    </FieldLabel>
                    {p.secret ? (
                      <>
                        <OptionSelect
                          label={p.name}
                          value={secretChoices[p.name] ?? NO_SECRET}
                          disabled={install.isPending}
                          options={[
                            {
                              value: NO_SECRET,
                              label: p.required
                                ? t("capabilities:marketplace.dialog.pickSecret")
                                : t("capabilities:marketplace.dialog.pickSecretOptional"),
                            },
                            ...selectableSecrets.map((s) => ({
                              value: s.id,
                              label: s.name,
                            })),
                          ]}
                          onChange={(v) =>
                            setSecretChoices((prev) => ({
                              ...prev,
                              [p.name]: v === NO_SECRET ? "" : v,
                            }))
                          }
                        />
                        {selectableSecrets.length === 0 ? (
                          <FieldDescription>
                            {t("capabilities:marketplace.dialog.noSecretsHint")}
                          </FieldDescription>
                        ) : null}
                      </>
                    ) : (
                      <Input
                        className="font-mono text-xs"
                        value={literalValues[p.name] ?? ""}
                        disabled={install.isPending}
                        onChange={(e) =>
                          setLiteralValues((prev) => ({ ...prev, [p.name]: e.target.value }))
                        }
                      />
                    )}
                    {p.description ? <FieldDescription>{p.description}</FieldDescription> : null}
                  </Field>
                ))}
              </div>
            ) : null}
          </FieldGroup>
        </div>
        <DialogFooter>
          <Button type="button" variant="outline" disabled={install.isPending} onClick={onClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button
            type="button"
            disabled={!valid || install.isPending}
            onClick={() => install.mutate()}
          >
            {install.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("capabilities:marketplace.dialog.submit")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

/**
 * RepoSkillsInstallDialog mirrors Magpie's `repoSheet`: probes the full GitHub repository
 * via `probeSkillSource` to list every SKILL.md candidate, falling back to the catalog's listed skills
 * if probing fails, and installs picked skills in one batch.
 */
function RepoSkillsInstallDialog({
  tenant,
  projectId,
  group,
  onClose,
  onInstalled,
}: {
  tenant: string;
  projectId?: string;
  group: SkillRepoGroup;
  onClose: () => void;
  onInstalled?: () => void;
}) {
  const { t } = useTranslation(["capabilities", "common"]);
  const qc = useQueryClient();
  const id = useId();
  const [agents, setAgents] = useState<AgentKind[]>([]);
  const [mode, setMode] = useState<"default" | "optional">("default");
  const [filter, setFilter] = useState("");
  const [probed, setProbed] = useState<{
    url: string;
    ref?: string;
    commit: string;
    candidates: ProbeSkillCandidate[];
  } | null>(null);
  const [probeError, setProbeError] = useState<string>("");
  const [probing, setProbing] = useState(true);
  const [selected, setSelected] = useState<ReadonlySet<string>>(
    () => new Set(group.items.filter((x) => !x.installed).map((x) => `m:${x.id}`)),
  );
  const [customNames, setCustomNames] = useState<Record<string, string>>({});
  const [failedItems, setFailedItems] = useState<{ name: string; error?: string }[]>([]);

  useEffect(() => {
    let active = true;
    void probeSkillSource({
      kind: "git",
      scope: projectId ? "project" : "tenant",
      projectId,
      source: group.repo,
    })
      .then((res) => {
        if (!active) return;
        if (res.source.url && res.source.commit && res.candidates.length > 0) {
          setProbed({
            url: res.source.url,
            ref: res.source.ref,
            commit: res.source.commit,
            candidates: res.candidates,
          });
          // Carry over pre-selected marketplace items onto probed paths.
          const wantedIds = new Set(
            group.items
              .filter((x) => !x.installed)
              .map((x) => (x.skill_id ?? x.suggested_name).toLowerCase()),
          );
          const nextPick = new Set<string>();
          for (const c of res.candidates) {
            if (c.conflict) continue;
            if (
              wantedIds.has(c.name.toLowerCase()) ||
              wantedIds.has(c.suggested_name.toLowerCase()) ||
              wantedIds.has((c.path.split("/").pop() ?? "").toLowerCase())
            ) {
              nextPick.add(c.path);
            }
          }
          if (nextPick.size === 0 && res.candidates.length <= 3) {
            for (const c of res.candidates) {
              if (!c.conflict) nextPick.add(c.path);
            }
          }
          setSelected(nextPick);
        } else {
          setProbeError(t("capabilities:skill.import.noCandidates"));
        }
      })
      .catch((err) => {
        if (!active) return;
        setProbeError(err instanceof Error ? err.message : String(err));
      })
      .finally(() => {
        if (active) setProbing(false);
      });
    return () => {
      active = false;
    };
  }, [group.items, group.repo, projectId, t]);

  const rows = probed
    ? probed.candidates.map((c) => ({
        key: c.path,
        path: c.path,
        title: c.name,
        suggestedName: c.suggested_name,
        description: c.description,
        installed: Boolean(c.conflict),
        frontmatterError: c.frontmatter_error,
      }))
    : group.items.map((x) => ({
        key: `m:${x.id}`,
        path: x.skill_id ?? x.suggested_name,
        title: x.title,
        suggestedName: x.suggested_name,
        description: x.description,
        installed: x.installed,
        frontmatterError: undefined as string | undefined,
      }));

  const filterTerm = filter.trim().toLowerCase();
  const filteredRows = filterTerm
    ? rows.filter((r) =>
        `${r.title} ${r.suggestedName} ${r.description}`.toLowerCase().includes(filterTerm),
      )
    : rows;

  const freshRows = rows.filter((r) => !r.installed);
  const allFreshSelected = freshRows.length > 0 && freshRows.every((r) => selected.has(r.key));

  const installMut = useMutation({
    mutationFn: async () => {
      const picked = rows.filter((r) => selected.has(r.key));
      if (probed) {
        const res = await batchImportSkills({
          kind: "git",
          body: {
            scope: projectId ? "project" : "tenant",
            project_id: projectId,
            mode,
            applicable_agents: agents,
            source: {
              url: probed.url,
              ref: probed.ref,
              commit: probed.commit,
            },
            items: picked.map((r) => ({
              path: r.path,
              name: (customNames[r.key] ?? r.suggestedName).trim(),
              description: r.description || undefined,
            })),
          },
        });
        return res.items.map((it) => ({
          key: it.path,
          name: it.name,
          status: it.status,
          error: it.error,
        }));
      }
      // Fallback: install listed marketplace items sequentially.
      const out: {
        key: string;
        name: string;
        status: "created" | "exists" | "failed";
        error?: string;
      }[] = [];
      for (const r of picked) {
        const itemId = r.key.slice(2);
        const targetName = (customNames[r.key] ?? r.suggestedName).trim();
        try {
          await api.capabilities.installMarketplaceItem({
            body: {
              id: itemId,
              scope: projectId ? "project" : "tenant",
              project_id: projectId,
              name: targetName,
              mode,
              applicable_agents: agents,
            },
          });
          out.push({ key: r.key, name: targetName, status: "created" });
        } catch (e) {
          out.push({
            key: r.key,
            name: targetName,
            status: "failed",
            error: e instanceof Error ? e.message : String(e),
          });
        }
      }
      return out;
    },
    onSuccess: (items) => {
      void qc.invalidateQueries({ queryKey: capKeys.all(tenant) });
      const created = items.filter((i) => i.status === "created");
      const failed = items.filter((i) => i.status !== "created");
      setFailedItems(failed.map((f) => ({ name: f.name, error: f.error })));
      if (created.length > 0) {
        const createdKeys = new Set(created.map((c) => c.key));
        setSelected((prev) => {
          const next = new Set(prev);
          for (const k of createdKeys) next.delete(k);
          return next;
        });
        toast.add({
          type: failed.length > 0 ? "info" : "success",
          title: t("capabilities:skill.import.doneSummary", {
            created: created.length,
            total: items.length,
          }),
        });
      }
      if (failed.length === 0) {
        onClose();
        onInstalled?.();
      }
    },
  });

  const pickedValid =
    selected.size > 0 &&
    rows
      .filter((r) => selected.has(r.key))
      .every((r) => CAPABILITY_NAME_RE.test((customNames[r.key] ?? r.suggestedName).trim()));

  return (
    <Dialog open onOpenChange={(o) => !o && !installMut.isPending && onClose()}>
      <DialogContent className="sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <FolderGit2Icon className="size-4 text-muted-foreground" />
            <span>{group.repo}</span>
          </DialogTitle>
        </DialogHeader>
        <div className="flex max-h-[68vh] flex-col gap-4 overflow-y-auto pr-1">
          {installMut.isError ? <ErrorAlert error={installMut.error} /> : null}
          {failedItems.length > 0 ? (
            <Alert variant="destructive">
              <TriangleAlertIcon />
              <AlertDescription>
                {failedItems
                  .map(
                    (f) => `${f.name}: ${f.error || t("capabilities:skill.import.statusFailed")}`,
                  )
                  .join("; ")}
              </AlertDescription>
            </Alert>
          ) : null}
          {probing ? (
            <div className="flex items-center gap-2 text-xs text-muted-foreground">
              <Spinner />
              <span>{t("capabilities:discover.probingRepo")}</span>
            </div>
          ) : probeError ? (
            <Alert>
              <InfoIcon />
              <AlertDescription>
                {t("capabilities:discover.repoFallbackNotice", { error: probeError })}
              </AlertDescription>
            </Alert>
          ) : null}

          <div className="flex items-center justify-between gap-2">
            <span className="text-xs text-muted-foreground">
              {t("capabilities:discover.repoSkillCount", { count: rows.length })}
            </span>
            {freshRows.length > 1 ? (
              <Button
                type="button"
                size="sm"
                variant="outline"
                onClick={() =>
                  setSelected(allFreshSelected ? new Set() : new Set(freshRows.map((r) => r.key)))
                }
              >
                {allFreshSelected
                  ? t("capabilities:skill.import.selectNone")
                  : t("capabilities:skill.import.selectAll")}
              </Button>
            ) : null}
          </div>

          {rows.length > 8 ? (
            <Input
              placeholder={t("capabilities:skill.import.filterPlaceholder")}
              value={filter}
              onChange={(e) => setFilter(e.target.value)}
            />
          ) : null}

          <div className="flex max-h-64 flex-col divide-y overflow-y-auto rounded-lg border">
            {filteredRows.map((r) => {
              const checked = selected.has(r.key);
              const targetName = customNames[r.key] ?? r.suggestedName;
              const nameInvalid = checked && !CAPABILITY_NAME_RE.test(targetName.trim());
              return (
                <div key={r.key} className="flex items-start gap-3 p-3">
                  <Checkbox
                    id={`${id}-${r.key}`}
                    checked={checked}
                    disabled={r.installed || installMut.isPending}
                    onCheckedChange={(on) =>
                      setSelected((prev) => {
                        const next = new Set(prev);
                        if (on) next.add(r.key);
                        else next.delete(r.key);
                        return next;
                      })
                    }
                  />
                  <div className="flex min-w-0 flex-1 flex-col gap-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <label
                        htmlFor={`${id}-${r.key}`}
                        className="cursor-pointer text-sm font-medium"
                      >
                        {r.title}
                      </label>
                      {r.installed ? (
                        <Badge variant="secondary" className="text-[10px]">
                          {t("capabilities:marketplace.installed")}
                        </Badge>
                      ) : null}
                      {r.frontmatterError ? (
                        <Badge variant="outline" className="text-[10px]">
                          {t("capabilities:skill.import.frontmatterWarning")}
                        </Badge>
                      ) : null}
                    </div>
                    {r.description ? (
                      <p className="line-clamp-2 text-xs text-muted-foreground">{r.description}</p>
                    ) : null}
                    {checked ? (
                      <Input
                        aria-label={t("capabilities:fields.name")}
                        className="mt-1 h-7 max-w-64 font-mono text-xs"
                        aria-invalid={nameInvalid}
                        value={targetName}
                        onChange={(e) =>
                          setCustomNames((prev) => ({ ...prev, [r.key]: e.target.value }))
                        }
                      />
                    ) : null}
                  </div>
                </div>
              );
            })}
          </div>

          <AgentPicker
            tenant={tenant}
            capability="skill"
            idPrefix={`${id}-agent`}
            value={agents}
            onChange={setAgents}
          />
          <Field>
            <FieldLabel>{t("capabilities:fields.mode")}</FieldLabel>
            <OptionSelect
              label={t("capabilities:fields.mode")}
              value={mode}
              disabled={installMut.isPending}
              options={[
                { value: "default", label: t("capabilities:modes.default") },
                { value: "optional", label: t("capabilities:modes.optional") },
              ]}
              onChange={(v) => setMode(v as "default" | "optional")}
            />
          </Field>
        </div>
        <DialogFooter>
          <Button type="button" variant="outline" disabled={installMut.isPending} onClick={onClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button
            type="button"
            disabled={probing || !pickedValid || installMut.isPending}
            onClick={() => installMut.mutate()}
          >
            {installMut.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("capabilities:skill.import.installCount", { count: selected.size })}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
