import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import {
  BlocksIcon,
  CheckIcon,
  DownloadIcon,
  ExternalLinkIcon,
  PlugIcon,
  SearchIcon,
  ServerCogIcon,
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
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { type CapabilityKind, marketplaceQuery } from "~/features/capabilities/api";
import { MarketplaceInstallDialog } from "~/features/capabilities/components/CapabilityDiscoverSection";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useDebouncedValue } from "~/hooks/useDebouncedValue";

type MarketplaceItem = components["schemas"]["CapabilityMarketplaceItem"];

const ALL_CATEGORIES = "__all__";

const KIND_TO_TAB: Record<CapabilityKind, "skills" | "mcp" | "plugins"> = {
  skill: "skills",
  mcp: "mcp",
  plugin: "plugins",
};

export function CapabilityMarketplaceTab({
  tenant,
  onOpenTab,
}: {
  tenant: string;
  onOpenTab?: (tab: "skills" | "mcp" | "plugins") => void;
}) {
  const { t } = useTranslation(["capabilities", "common"]);
  const [kind, setKind] = useState<CapabilityKind>("mcp");
  const [category, setCategory] = useState("");
  const [q, setQ] = useState("");
  const [cursorStack, setCursorStack] = useState<string[]>([]);
  const [installing, setInstalling] = useState<MarketplaceItem | null>(null);

  const pageToken = cursorStack[cursorStack.length - 1];
  const trimmedQ = q.trim();
  const debouncedQ = useDebouncedValue(trimmedQ, 250);
  const effectiveQ = trimmedQ === "" ? "" : debouncedQ;
  const query = useQuery(marketplaceQuery(tenant, { kind, category, q: effectiveQ, pageToken }));

  const counts = query.data?.counts ?? { mcp: 0, skill: 0, plugin: 0 };
  const categories = query.data?.categories ?? [];
  const items = query.data?.items ?? [];

  const resetPaging = () => setCursorStack([]);

  return (
    <div className="flex flex-col gap-5">
      <p className="text-sm text-muted-foreground">{t("capabilities:marketplace.description")}</p>

      <div className="flex flex-wrap items-center justify-between gap-3">
        <ToggleGroup
          value={[kind]}
          onValueChange={(vals) => {
            const next = vals[0] as CapabilityKind | undefined;
            if (next && next !== kind) {
              setKind(next);
              setCategory("");
              resetPaging();
            }
          }}
          variant="outline"
          size="sm"
          spacing={1}
        >
          <ToggleGroupItem value="mcp">
            <ServerCogIcon className="mr-1.5 size-3.5" />
            {t("capabilities:marketplace.kindCounts.mcp", { count: counts.mcp })}
          </ToggleGroupItem>
          <ToggleGroupItem value="skill">
            <BlocksIcon className="mr-1.5 size-3.5" />
            {t("capabilities:marketplace.kindCounts.skill", { count: counts.skill })}
          </ToggleGroupItem>
          <ToggleGroupItem value="plugin">
            <PlugIcon className="mr-1.5 size-3.5" />
            {t("capabilities:marketplace.kindCounts.plugin", { count: counts.plugin })}
          </ToggleGroupItem>
        </ToggleGroup>

        <div className="flex flex-wrap items-center gap-2">
          <div className="relative w-64">
            <SearchIcon className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
            <Input
              aria-label={t("capabilities:marketplace.searchPlaceholder")}
              className="pl-8"
              placeholder={t("capabilities:marketplace.searchPlaceholder")}
              value={q}
              onChange={(e) => {
                setQ(e.target.value);
                resetPaging();
              }}
            />
          </div>
          {categories.length > 0 ? (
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
      </div>

      {query.data?.degraded ? (
        <Alert>
          <TriangleAlertIcon />
          <AlertDescription>{t("capabilities:marketplace.degradedNotice")}</AlertDescription>
        </Alert>
      ) : null}

      {query.isError ? (
        <ErrorAlert error={query.error} />
      ) : query.isPending ? (
        <div className="flex justify-center py-12">
          <Spinner />
        </div>
      ) : items.length === 0 ? (
        <Card>
          <CardContent className="flex flex-col items-center gap-1 py-10 text-center">
            <p className="text-sm font-medium">{t("capabilities:marketplace.emptyTitle")}</p>
            <p className="text-xs text-muted-foreground">
              {t("capabilities:marketplace.emptyDescription")}
            </p>
          </CardContent>
        </Card>
      ) : (
        <>
          <div className="grid gap-3 md:grid-cols-2 xl:grid-cols-3">
            {items.map((item) => (
              <Card key={item.id} className="flex flex-col justify-between">
                <CardHeader className="pb-2">
                  <div className="flex items-start justify-between gap-2">
                    <div className="min-w-0">
                      <CardTitle className="truncate text-sm">{item.title}</CardTitle>
                      <p className="truncate font-mono text-[11px] text-muted-foreground">
                        {item.suggested_name}
                      </p>
                    </div>
                    {item.installed ? (
                      onOpenTab ? (
                        <button
                          type="button"
                          className="shrink-0"
                          onClick={() => onOpenTab(KIND_TO_TAB[item.kind])}
                        >
                          <Badge variant="secondary" className="gap-1 hover:bg-secondary/80">
                            <CheckIcon className="size-3" />
                            {t("capabilities:marketplace.installed")}
                          </Badge>
                        </button>
                      ) : (
                        <Badge variant="secondary" className="shrink-0 gap-1">
                          <CheckIcon className="size-3" />
                          {t("capabilities:marketplace.installed")}
                        </Badge>
                      )
                    ) : null}
                  </div>
                  <CardDescription className="line-clamp-2 text-xs">
                    {item.description}
                  </CardDescription>
                </CardHeader>
                <CardContent className="pb-2">
                  <div className="flex flex-wrap items-center gap-1.5">
                    {item.origin === "online" ? (
                      <Badge variant="outline" className="text-[11px]">
                        {t("capabilities:marketplace.originOnline")}
                      </Badge>
                    ) : null}
                    {item.category ? (
                      <Badge variant="outline" className="text-[11px]">
                        {item.category}
                      </Badge>
                    ) : null}
                    {item.mcp_remote ? (
                      <Badge variant="outline" className="text-[11px]">
                        {t("capabilities:marketplace.transportRemote")}
                      </Badge>
                    ) : null}
                    {item.mcp_stdio ? (
                      <Badge variant="outline" className="text-[11px]">
                        {t("capabilities:marketplace.transportStdio")}
                      </Badge>
                    ) : null}
                    {item.stars ? (
                      <span className="text-[11px] text-muted-foreground tabular-nums">
                        {t("capabilities:marketplace.stars", { count: item.stars })}
                      </span>
                    ) : null}
                    {item.installs ? (
                      <span className="text-[11px] text-muted-foreground tabular-nums">
                        {t("capabilities:marketplace.installs", { count: item.installs })}
                      </span>
                    ) : null}
                  </div>
                </CardContent>
                <CardFooter className="justify-between gap-2 border-t pt-3">
                  {item.repository_url || item.homepage_url ? (
                    <a
                      href={item.repository_url || item.homepage_url}
                      target="_blank"
                      rel="noreferrer"
                      className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
                    >
                      <ExternalLinkIcon className="size-3" />
                      {t("capabilities:marketplace.repoLink")}
                    </a>
                  ) : (
                    <span />
                  )}
                  <Button
                    type="button"
                    size="sm"
                    variant={item.installed ? "outline" : "default"}
                    onClick={() => setInstalling(item)}
                  >
                    <DownloadIcon data-icon="inline-start" />
                    {item.installed
                      ? t("capabilities:marketplace.reinstall")
                      : t("capabilities:marketplace.install")}
                  </Button>
                </CardFooter>
              </Card>
            ))}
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
          item={installing}
          onClose={() => setInstalling(null)}
          onInstalled={(res) => {
            if (res.status === "pending_review") onOpenTab?.("plugins");
          }}
        />
      ) : null}
    </div>
  );
}
