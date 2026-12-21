import { CheckIcon, XCircleIcon } from "~/components/icons";
import { useTranslation } from "react-i18next";

import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { type DetectProtocolsResponse, PROTOCOLS } from "~/features/model-gateway/api";

type ProviderProbeResultsPanelProps = {
  probeResult: DetectProtocolsResponse;
  probeStale: boolean;
  onUseDetected: () => void;
};

export function ProviderProbeResultsPanel({
  probeResult,
  probeStale,
  onUseDetected,
}: ProviderProbeResultsPanelProps) {
  const { t } = useTranslation("modelGateway");
  const matrixProtocols = PROTOCOLS.filter(
    (p) =>
      p !== "gemini" ||
      probeResult.results.some((r) => r.protocol === "gemini") ||
      probeResult.model_matrix?.some((row) => row.results.some((r) => r.protocol === "gemini")),
  );
  return (
    <div
      data-testid="protocol-probe-results"
      className="flex flex-col gap-2 rounded-lg border bg-muted/25 p-3"
    >
      <div className="flex flex-col gap-1.5">
        {probeResult.results.map((r) => (
          <div
            key={r.protocol}
            className="flex flex-wrap items-center justify-between gap-2 text-xs"
          >
            <div className="flex min-w-0 flex-1 flex-wrap items-center gap-x-3 gap-y-0.5">
              <span className="w-20 shrink-0 font-medium text-muted-foreground">
                {r.protocol === "chat"
                  ? "OpenAI"
                  : r.protocol === "responses"
                    ? "Responses"
                    : r.protocol === "gemini"
                      ? "Gemini"
                      : "Anthropic"}
              </span>
              <span className="truncate font-mono text-foreground">
                {r.suggested_base_url || r.base_url || "—"}
              </span>
              {r.model ? (
                <span className="truncate font-mono text-muted-foreground" title={r.model}>
                  {r.model}
                </span>
              ) : null}
            </div>
            {r.ok ? (
              <Badge
                variant="outline"
                className="border-success/30 bg-success/10 text-success-foreground"
              >
                <CheckIcon className="mr-1 size-3" />
                {t("providerEditor.latencyMs", {
                  ms: r.latency_ms ?? 0,
                })}
              </Badge>
            ) : (
              <Badge
                variant="outline"
                className="border-destructive/40 bg-destructive/10 text-destructive"
              >
                <XCircleIcon className="mr-1 size-3" />
                {[
                  r.status_code ? String(r.status_code) : null,
                  r.error_class
                    ? t(`connectionTest.classes.${r.error_class}` as never, {
                        defaultValue: r.error_class,
                      })
                    : null,
                ]
                  .filter(Boolean)
                  .join(", ")}
              </Badge>
            )}
          </div>
        ))}
      </div>

      {probeResult.model_matrix && probeResult.model_matrix.length > 0 ? (
        <div className="mt-1 border-t pt-2">
          <p className="mb-1.5 text-xs font-medium text-muted-foreground">
            {t("providerEditor.probeMatrixTitle")}
          </p>
          <div className="overflow-x-auto">
            <table className="w-full text-xs">
              <thead>
                <tr className="text-left text-muted-foreground">
                  <th className="py-1 pr-2 font-normal">{t("providerEditor.modelsTitle")}</th>
                  {matrixProtocols.map((proto) => (
                    <th key={proto} className="px-2 py-1 text-center font-normal">
                      {t(`providerEditor.protocolTabs.${proto}`)}
                    </th>
                  ))}
                </tr>
              </thead>
              <tbody className="divide-y">
                {probeResult.model_matrix.map((row) => (
                  <tr key={row.model}>
                    <td className="py-1 pr-2 font-mono">{row.model}</td>
                    {matrixProtocols.map((proto) => {
                      const cell = row.results.find((x) => x.protocol === proto);
                      return (
                        <td key={proto} className="px-2 py-1 text-center">
                          {cell?.ok ? (
                            <span className="text-success">✓ {cell.latency_ms ?? 0}ms</span>
                          ) : (
                            <span className="text-destructive/80">× {cell?.status_code ?? ""}</span>
                          )}
                        </td>
                      );
                    })}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      ) : null}

      {probeResult.results.some((r) => r.ok) ? (
        <div className="flex flex-wrap items-center gap-2 pt-1">
          <Button
            type="button"
            size="sm"
            variant="secondary"
            disabled={probeStale}
            onClick={onUseDetected}
          >
            {t("providerEditor.useDetected")}
          </Button>
          {probeStale ? (
            <span className="text-xs text-muted-foreground">
              {t("providerEditor.probeStaleNotice")}
            </span>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}
