import { CloudDownloadIcon, InfoIcon, XIcon } from "~/components/icons";
import { useDeferredValue, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { Button } from "~/components/ui/button";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import type {
  GatewayProvider,
  UpstreamModel,
  UpstreamModelList,
} from "~/features/model-gateway/api";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { useApiMutation } from "~/hooks/useApiMutation";
import { formatNumber } from "~/lib/format";

type UpstreamModelPickerProps = {
  tenant: string;
  provider: GatewayProvider;
  onPick: (model: UpstreamModel) => void;
};

const MAX_VISIBLE = 60;

export function UpstreamModelPicker({ tenant, provider, onPick }: UpstreamModelPickerProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const [result, setResult] = useState<UpstreamModelList | null>(null);
  const [filter, setFilter] = useState("");
  const deferredFilter = useDeferredValue(filter);
  const [expanded, setExpanded] = useState({ query: "", batches: 1 });
  const batches = expanded.query === deferredFilter ? expanded.batches : 1;
  const visibleLimit = MAX_VISIBLE * batches;
  const fetchModels = useApiMutation({
    mutationFn: () =>
      api.modelGateway.listProviderUpstreamModels({
        path: { provider: provider.id },
        headers: { "X-OpenGent-Tenant": tenant },
      }),
    error: (err) => gatewayErrorMessage(err, "upstreamModels"),
    onSuccess: (r) => {
      setResult(r);
      setFilter("");
      setExpanded({ query: "", batches: 1 });
    },
  });
  const q = deferredFilter.trim().toLowerCase();
  const allItems = result?.items ?? [];
  const visibleItems: UpstreamModel[] = [];
  let totalMatches = 0;
  if (q === "") {
    totalMatches = allItems.length;
    const limit = Math.min(allItems.length, visibleLimit);
    for (let i = 0; i < limit; i++) {
      visibleItems.push(allItems[i]!);
    }
  } else {
    for (const m of allItems) {
      if (m.id.toLowerCase().includes(q) || (m.display_name?.toLowerCase().includes(q) ?? false)) {
        totalMatches++;
        if (visibleItems.length < visibleLimit) {
          visibleItems.push(m);
        }
      }
    }
  }
  const hasMoreVisible = totalMatches > visibleItems.length;

  return (
    <div className="flex flex-col gap-2">
      <div>
        <Button
          type="button"
          variant="outline"
          size="sm"
          disabled={fetchModels.isPending}
          onClick={() => fetchModels.mutate()}
        >
          {fetchModels.isPending ? (
            <Spinner data-icon="inline-start" />
          ) : (
            <CloudDownloadIcon data-icon="inline-start" />
          )}
          {t("upstreamModels.button")}
        </Button>
      </div>
      {result ? (
        <div
          className="flex flex-col gap-2 rounded-lg bg-muted/50 p-2"
          data-testid="upstream-models"
        >
          <div className="flex items-center justify-between gap-2">
            <span className="text-xs font-medium">
              {result.error_class
                ? t("upstreamModels.failedTitle")
                : t("upstreamModels.count", { count: result.items.length })}
            </span>
            <Button
              type="button"
              variant="ghost"
              size="icon-xs"
              aria-label={t("upstreamModels.close")}
              onClick={() => setResult(null)}
            >
              <XIcon />
            </Button>
          </div>
          {result.error_class ? (
            <p className="text-xs text-destructive" role="status">
              {t(`connectionTest.classes.${result.error_class}`)}
            </p>
          ) : result.items.length === 0 ? (
            <p className="text-xs text-muted-foreground" role="status">
              {t("upstreamModels.empty")}
            </p>
          ) : (
            <>
              <Input
                aria-label={t("upstreamModels.filter")}
                placeholder={t("upstreamModels.filter")}
                value={filter}
                onChange={(e) => setFilter(e.target.value)}
              />
              {result.truncated ? (
                <p className="flex items-center gap-1 text-xs text-muted-foreground">
                  <InfoIcon className="size-3.5" aria-hidden />
                  {t("upstreamModels.truncated", { count: result.items.length })}
                </p>
              ) : null}
              <ul
                className="flex max-h-48 flex-col overflow-y-auto"
                aria-label={t("upstreamModels.listLabel")}
              >
                {visibleItems.map((m) => (
                  <li key={m.id}>
                    <button
                      type="button"
                      className="flex w-full items-center justify-between gap-3 rounded-md px-2 py-1.5 text-left text-xs outline-hidden hover:bg-muted focus-visible:bg-muted focus-visible:ring-2 focus-visible:ring-ring"
                      onClick={() => {
                        onPick(m);
                        setResult(null);
                      }}
                    >
                      <span className="min-w-0 truncate font-mono">{m.id}</span>
                      <span className="shrink-0 text-muted-foreground">
                        {[
                          m.display_name,
                          m.context_tokens
                            ? t("upstreamModels.context", {
                                tokens: formatNumber(m.context_tokens),
                              })
                            : undefined,
                        ]
                          .filter(Boolean)
                          .join(", ")}
                      </span>
                    </button>
                  </li>
                ))}
                {visibleItems.length === 0 ? (
                  <li className="px-2 py-1.5 text-xs text-muted-foreground">
                    {t("upstreamModels.noMatch")}
                  </li>
                ) : null}
              </ul>
              {hasMoreVisible ? (
                <div className="flex flex-wrap items-center justify-between gap-2 px-1">
                  <p className="text-xs text-muted-foreground">
                    {t("common:search.refineCount", {
                      count: visibleItems.length,
                      total: totalMatches,
                    })}
                  </p>
                  <Button
                    type="button"
                    variant="ghost"
                    size="xs"
                    onClick={() =>
                      setExpanded({
                        query: deferredFilter,
                        batches: batches + 1,
                      })
                    }
                  >
                    {t("common:actions.showMore")}
                  </Button>
                </div>
              ) : null}
            </>
          )}
        </div>
      ) : null}
    </div>
  );
}
