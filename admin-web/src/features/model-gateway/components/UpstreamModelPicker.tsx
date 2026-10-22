import { CloudDownloadIcon, InfoIcon, XIcon } from "lucide-react";
import { useState } from "react";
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
  provider: GatewayProvider;
  onPick: (model: UpstreamModel) => void;
};

/**
 * "从上游获取"（`…/upstream-models`）：经 Gateway 读取连接的上游模型目录，列出模型 ID 供选择填入后端模型。结果只有模型的
 * 公开元数据；读取失败也是正常响应，按分类显示原因（文案与连接测试相同）。每次点击都重新读取（写审计），不缓存。
 */
export function UpstreamModelPicker({ provider, onPick }: UpstreamModelPickerProps) {
  const { t } = useTranslation("modelGateway");
  const [result, setResult] = useState<UpstreamModelList | null>(null);
  const [filter, setFilter] = useState("");
  const fetchModels = useApiMutation({
    mutationFn: () =>
      api.modelGateway.listProviderUpstreamModels({ path: { provider: provider.id } }),
    error: (err) => gatewayErrorMessage(err, "upstreamModels"),
    onSuccess: (r) => {
      setResult(r);
      setFilter("");
    },
  });
  const q = filter.trim().toLowerCase();
  const items = (result?.items ?? []).filter(
    (m) => q === "" || m.id.toLowerCase().includes(q) || m.display_name?.toLowerCase().includes(q),
  );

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
          className="flex flex-col gap-2 rounded-lg border bg-muted/30 p-2"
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
                {items.map((m) => (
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
                          .join(" · ")}
                      </span>
                    </button>
                  </li>
                ))}
                {items.length === 0 ? (
                  <li className="px-2 py-1.5 text-xs text-muted-foreground">
                    {t("upstreamModels.noMatch")}
                  </li>
                ) : null}
              </ul>
            </>
          )}
        </div>
      ) : null}
    </div>
  );
}
