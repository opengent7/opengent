import { useQuery } from "@tanstack/react-query";
import {
  CheckIcon,
  DownloadIcon,
  ExternalLinkIcon,
  FolderGit2Icon,
  PlusIcon,
  SearchIcon,
  TriangleAlertIcon,
} from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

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
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { marketplaceQuery } from "~/features/capabilities/api";
import {
  type CustomMcpPrefill,
  type InstallMarketplaceResult,
  MarketplaceInstallDialog,
  type MarketplaceItem,
  type MarketplaceParam,
} from "~/features/capabilities/components/MarketplaceInstallDialog";
import {
  RepoSkillsInstallDialog,
  type SkillRepoGroup,
} from "~/features/capabilities/components/RepoSkillsInstallDialog";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useDebouncedValue } from "~/hooks/useDebouncedValue";
import { safeHttpsUrl } from "~/lib/safeUrl";

export {
  MarketplaceInstallDialog,
  type CustomMcpPrefill,
  type InstallMarketplaceResult,
  type MarketplaceItem,
  type MarketplaceParam,
};

const ALL_CATEGORIES = "__all__";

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
