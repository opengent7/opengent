import { SearchIcon } from "~/components/icons";
import type { MouseEvent } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { LazyPanelBoundary } from "~/components/LazyPanelBoundary";
import { Button } from "~/components/ui/button";
import { Input } from "~/components/ui/input";
import { Label } from "~/components/ui/label";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import {
  type DetectProtocolsResponse,
  PROTOCOLS,
  type Protocol,
} from "~/features/model-gateway/api";
import { defaultPlaceholderForProtocol } from "~/features/model-gateway/components/providerEditorHelpers";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";

const loadProviderProbeResultsPanel = () =>
  import("~/features/model-gateway/components/ProviderProbeResultsPanel").then((m) => ({
    default: m.ProviderProbeResultsPanel,
  }));

export function ProviderBaseUrlSection({
  baseApi,
  onProtocolTabChange,
  activeBaseUrl,
  onBaseUrlChange,
  onUrlBlur,
  detectPending,
  probeModel,
  onProbeModelChange,
  onDetectClick,
  probeError,
  probeResult,
  probeStale,
  onUseDetected,
}: {
  baseApi: Protocol;
  onProtocolTabChange: (next: Protocol) => void;
  activeBaseUrl: string;
  onBaseUrlChange: (val: string) => void;
  onUrlBlur: () => void;
  detectPending: boolean;
  probeModel: string;
  onProbeModelChange: (val: string) => void;
  onDetectClick: (e: MouseEvent<HTMLButtonElement>) => void;
  probeError: unknown;
  probeResult: DetectProtocolsResponse | null;
  probeStale: boolean;
  onUseDetected: () => void;
}) {
  const { t } = useTranslation(["modelGateway"]);
  const showProtocolProbeResult =
    probeResult !== null && !(probeResult.model_matrix && probeResult.model_matrix.length > 0);

  return (
    <div className="grid grid-cols-1 gap-2 sm:grid-cols-[96px_1fr] sm:items-start sm:gap-4">
      <Label className="text-muted-foreground sm:pt-2">
        {t("modelGateway:providerEditor.baseUrl")}
      </Label>
      <div className="flex flex-col gap-2.5">
        <ToggleGroup
          value={[baseApi]}
          onValueChange={(vals) => {
            const next = vals[0] as Protocol | undefined;
            if (next) onProtocolTabChange(next);
          }}
          variant="outline"
          size="sm"
          spacing={1}
          className="flex-wrap"
        >
          {PROTOCOLS.map((proto) => (
            <ToggleGroupItem key={proto} value={proto}>
              {t(`modelGateway:providerEditor.protocolTabs.${proto}`)}
            </ToggleGroupItem>
          ))}
        </ToggleGroup>

        <Input
          aria-label={t("modelGateway:providerEditor.baseUrl")}
          className="font-mono"
          placeholder={defaultPlaceholderForProtocol(baseApi)}
          value={activeBaseUrl}
          onChange={(e) => onBaseUrlChange(e.target.value)}
          onBlur={onUrlBlur}
        />

        <div className="flex flex-wrap items-center gap-2">
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={detectPending}
            onClick={onDetectClick}
          >
            {detectPending ? (
              <Spinner data-icon="inline-start" />
            ) : (
              <SearchIcon data-icon="inline-start" />
            )}
            {detectPending
              ? t("modelGateway:providerEditor.detecting")
              : t("modelGateway:providerEditor.detectProtocols")}
          </Button>
          <Input
            className="h-8 min-w-44 flex-1 text-xs"
            value={probeModel}
            onChange={(e) => onProbeModelChange(e.target.value)}
            placeholder={t("modelGateway:providerEditor.probeModelPlaceholder")}
          />
        </div>

        {probeError ? (
          <ErrorAlert
            error={probeError}
            message={gatewayErrorMessage(probeError, "providerTest")}
          />
        ) : null}

        {showProtocolProbeResult ? (
          <LazyPanelBoundary
            load={loadProviderProbeResultsPanel}
            fallback={<Skeleton className="h-24 w-full" />}
            componentProps={{
              probeResult,
              probeStale,
              onUseDetected,
            }}
          />
        ) : null}
      </div>
    </div>
  );
}
