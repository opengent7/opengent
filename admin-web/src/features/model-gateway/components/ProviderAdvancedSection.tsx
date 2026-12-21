import { ChevronDownIcon, ChevronRightIcon } from "~/components/icons";
import { useTranslation } from "react-i18next";

import { Input } from "~/components/ui/input";
import { Label } from "~/components/ui/label";
import { Switch } from "~/components/ui/switch";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { AUTH_HEADERS, type Protocol, type ProviderAuthHeader } from "~/features/model-gateway/api";
import { EffortRoundingField } from "~/features/model-gateway/components/EffortRoundingField";
import type { ProviderAdvancedController } from "~/features/model-gateway/useProviderAdvancedSettings";
import { ProjectScopePicker } from "~/features/projects/components/ProjectScopePicker";

export type ProviderEndpointsProps = {
  showMoreEndpoints: boolean;
  onToggleMoreEndpoints: () => void;
  otherProtocols: Protocol[];
  chatBaseUrl: string;
  responsesBaseUrl: string;
  anthropicBaseUrl: string;
  geminiBaseUrl: string;
  onProtocolUrlChange: (proto: Protocol, val: string) => void;
  modelsUrl: string;
  onModelsUrlChange: (val: string) => void;
  onUrlBlur: () => void;
  defaultPlaceholderForProtocol: (proto: Protocol) => string;
};

type ProviderAdvancedSectionProps = {
  tenant: string;
  advanced: ProviderAdvancedController;
  endpoints: ProviderEndpointsProps;
  isSubscriptionProvider?: boolean;
};

export function ProviderAdvancedSection({
  tenant,
  advanced,
  endpoints,
  isSubscriptionProvider = false,
}: ProviderAdvancedSectionProps) {
  const {
    showAdvanced,
    onToggleAdvanced,
    authHeader,
    onAuthHeaderChange,
    allowedProjectIds,
    onAllowedProjectIdsChange,
    onScopeValidChange,
    effortRounding,
    onEffortRoundingChange,
    priceRateInput,
    onPriceRateInputChange,
    countFree,
    onCountFreeChange,
    useFirst,
    onUseFirstChange,
    noStandIn,
    onNoStandInChange,
    modelSync,
    onModelSyncChange,
    autoDisableMissing,
    onAutoDisableMissingChange,
    disableOnEmptyList,
    onDisableOnEmptyListChange,
    notifyEmail,
    onNotifyEmailChange,
  } = advanced;
  const {
    showMoreEndpoints,
    onToggleMoreEndpoints,
    otherProtocols,
    chatBaseUrl,
    responsesBaseUrl,
    anthropicBaseUrl,
    geminiBaseUrl,
    onProtocolUrlChange,
    modelsUrl,
    onModelsUrlChange,
    onUrlBlur,
    defaultPlaceholderForProtocol,
  } = endpoints;
  const { t } = useTranslation("modelGateway");
  return (
    <>
      <div className="border-t pt-2">
        <button
          type="button"
          className="flex items-center gap-1.5 py-1 text-xs font-medium text-muted-foreground transition-colors hover:text-foreground"
          onClick={onToggleAdvanced}
        >
          <span>{t("providerEditor.advanced")}</span>
          {showAdvanced ? (
            <ChevronDownIcon className="size-3.5" />
          ) : (
            <ChevronRightIcon className="size-3.5" />
          )}
        </button>
        {showAdvanced ? (
          <div className="mt-3 flex flex-col gap-4 rounded-lg border bg-muted/15 p-3.5">
            {!isSubscriptionProvider ? (
              <div className="flex flex-col gap-1.5">
                <Label className="text-xs">{t("authHeader.label")}</Label>
                <ToggleGroup
                  value={[authHeader]}
                  onValueChange={(vals) => {
                    if (vals[0] !== undefined && vals[0] !== authHeader) {
                      onAuthHeaderChange(vals[0] as ProviderAuthHeader);
                    }
                  }}
                  variant="outline"
                  size="sm"
                  spacing={1}
                  className="flex-wrap"
                >
                  {AUTH_HEADERS.map((ah) => (
                    <ToggleGroupItem key={ah || "default"} value={ah}>
                      {t(`authHeader.${ah || "default"}` as never)}
                    </ToggleGroupItem>
                  ))}
                </ToggleGroup>
                <p className="text-xs text-muted-foreground">{t("authHeader.hint")}</p>
              </div>
            ) : null}

            <div className="flex flex-col gap-1.5">
              <Label className="text-xs">{t("providers.fields.projects")}</Label>
              <ProjectScopePicker
                tenant={tenant}
                idPrefix="mgw-editor-project"
                label={t("providers.fields.projects")}
                value={allowedProjectIds}
                onChange={onAllowedProjectIdsChange}
                onValidChange={onScopeValidChange}
              />
            </div>

            <EffortRoundingField value={effortRounding} onChange={onEffortRoundingChange} />

            <div className="flex flex-col gap-3 border-t pt-3">
              <div className="flex flex-col gap-1.5">
                <Label htmlFor="mgw-ed-price-rate" className="text-xs">
                  {t("providerEditor.priceRateLabel")}
                </Label>
                <Input
                  id="mgw-ed-price-rate"
                  type="number"
                  step="0.05"
                  min={0}
                  max={100}
                  className="h-8 w-36 tabular-nums"
                  value={priceRateInput}
                  disabled={countFree}
                  onChange={(e) => onPriceRateInputChange(e.target.value)}
                />
                <p className="text-xs text-muted-foreground">{t("providerEditor.priceRateHint")}</p>
              </div>
              <div className="flex flex-col gap-1">
                <div className="flex items-center gap-2">
                  <Switch
                    id="mgw-ed-count-free"
                    checked={countFree}
                    onCheckedChange={onCountFreeChange}
                  />
                  <Label htmlFor="mgw-ed-count-free" className="text-xs font-normal">
                    {t("providerEditor.countFreeLabel")}
                  </Label>
                </div>
                <p className="pl-10 text-xs text-muted-foreground">
                  {t("providerEditor.countFreeHint")}
                </p>
              </div>
              <div className="flex flex-col gap-1">
                <div className="flex items-center gap-2">
                  <Switch
                    id="mgw-ed-use-first"
                    checked={useFirst}
                    onCheckedChange={onUseFirstChange}
                  />
                  <Label htmlFor="mgw-ed-use-first" className="text-xs font-normal">
                    {t("providerEditor.useFirstLabel")}
                  </Label>
                </div>
                <p className="pl-10 text-xs text-muted-foreground">
                  {t("providerEditor.useFirstHint")}
                </p>
              </div>
              <div className="flex flex-col gap-1">
                <div className="flex items-center gap-2">
                  <Switch
                    id="mgw-ed-no-stand-in"
                    checked={noStandIn}
                    onCheckedChange={onNoStandInChange}
                  />
                  <Label htmlFor="mgw-ed-no-stand-in" className="text-xs font-normal">
                    {t("providerEditor.noStandInLabel")}
                  </Label>
                </div>
                <p className="pl-10 text-xs text-muted-foreground">
                  {t("providerEditor.noStandInHint")}
                </p>
              </div>
            </div>

            <div className="flex flex-col gap-2.5 border-t pt-3">
              <div className="flex items-center gap-2">
                <Switch id="mgw-ed-sync" checked={modelSync} onCheckedChange={onModelSyncChange} />
                <Label htmlFor="mgw-ed-sync" className="text-xs font-normal">
                  {t("modelSync.periodic")}
                </Label>
              </div>
              <div className="flex items-center gap-2">
                <Switch
                  id="mgw-ed-autodisable"
                  checked={autoDisableMissing}
                  onCheckedChange={onAutoDisableMissingChange}
                />
                <Label htmlFor="mgw-ed-autodisable" className="text-xs font-normal">
                  {t("modelSync.autoDisable")}
                </Label>
              </div>
              {autoDisableMissing ? (
                <div className="flex flex-col gap-2 pl-6">
                  <div className="flex items-center gap-2">
                    <Switch
                      id="mgw-ed-empty"
                      checked={disableOnEmptyList}
                      onCheckedChange={onDisableOnEmptyListChange}
                    />
                    <Label htmlFor="mgw-ed-empty" className="text-xs font-normal">
                      {t("modelSync.disableOnEmpty")}
                    </Label>
                  </div>
                  <div className="flex items-center gap-2">
                    <Switch
                      id="mgw-ed-mail"
                      checked={notifyEmail}
                      onCheckedChange={onNotifyEmailChange}
                    />
                    <Label htmlFor="mgw-ed-mail" className="text-xs font-normal">
                      {t("modelSync.notifyEmail")}
                    </Label>
                  </div>
                </div>
              ) : null}
            </div>
          </div>
        ) : null}
      </div>

      {!isSubscriptionProvider ? (
        <div className="border-t pt-2">
          <button
            type="button"
            className="flex items-center gap-1.5 py-1 text-xs font-medium text-muted-foreground transition-colors hover:text-foreground"
            onClick={onToggleMoreEndpoints}
          >
            <span>{t("providerEditor.moreEndpoints")}</span>
            {showMoreEndpoints ? (
              <ChevronDownIcon className="size-3.5" />
            ) : (
              <ChevronRightIcon className="size-3.5" />
            )}
          </button>
          {showMoreEndpoints ? (
            <div className="mt-2.5 flex flex-col gap-2.5">
              {otherProtocols.map((proto) => {
                const labelKey =
                  proto === "chat"
                    ? "chatUrlLabel"
                    : proto === "responses"
                      ? "responsesUrlLabel"
                      : proto === "gemini"
                        ? "geminiUrlLabel"
                        : "anthropicUrlLabel";
                const val =
                  proto === "chat"
                    ? chatBaseUrl
                    : proto === "responses"
                      ? responsesBaseUrl
                      : proto === "gemini"
                        ? geminiBaseUrl
                        : anthropicBaseUrl;
                const inputId = `mgw-ed-url-${proto}`;
                return (
                  <div
                    key={proto}
                    className="grid grid-cols-1 gap-1.5 sm:grid-cols-[120px_1fr] sm:items-center sm:gap-3"
                  >
                    <Label htmlFor={inputId} className="text-xs text-muted-foreground">
                      {t(`providerEditor.${labelKey}`)}
                    </Label>
                    <Input
                      id={inputId}
                      className="h-8 font-mono text-xs"
                      placeholder={defaultPlaceholderForProtocol(proto)}
                      value={val}
                      onChange={(e) => onProtocolUrlChange(proto, e.target.value)}
                      onBlur={onUrlBlur}
                    />
                  </div>
                );
              })}
              <div className="grid grid-cols-1 gap-1.5 sm:grid-cols-[120px_1fr] sm:items-center sm:gap-3">
                <Label htmlFor="mgw-ed-url-models" className="text-xs text-muted-foreground">
                  {t("providerEditor.modelsUrlLabel")}
                </Label>
                <Input
                  id="mgw-ed-url-models"
                  className="h-8 font-mono text-xs"
                  placeholder="https://.../v1/models"
                  value={modelsUrl}
                  onChange={(e) => onModelsUrlChange(e.target.value)}
                  onBlur={onUrlBlur}
                />
              </div>
            </div>
          ) : null}
        </div>
      ) : null}
    </>
  );
}
