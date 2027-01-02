import { useTranslation } from "react-i18next";

import { Field, FieldError, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Label } from "~/components/ui/label";
import { Switch } from "~/components/ui/switch";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { AUTH_HEADERS, type ProviderAuthHeader } from "~/features/model-gateway/api";
import { EffortRoundingField } from "~/features/model-gateway/components/EffortRoundingField";
import type { ProviderAdvancedController } from "~/features/model-gateway/useProviderAdvancedSettings";
import { ProjectScopePicker } from "~/features/projects/components/ProjectScopePicker";

type ProviderAdvancedSectionProps = {
  tenant: string;
  advanced: ProviderAdvancedController;
  isSubscriptionProvider?: boolean;
};

const DEFAULT_AUTH_SENTINEL = "__default__";

export function ProviderAdvancedSection({
  tenant,
  advanced,
  isSubscriptionProvider = false,
}: ProviderAdvancedSectionProps) {
  const {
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
  } = advanced;
  const { t } = useTranslation("modelGateway");

  const trimmedRate = priceRateInput.trim();
  const parsedRate = Number(trimmedRate || "1");
  const priceRateInvalid =
    !countFree &&
    trimmedRate !== "" &&
    (!Number.isFinite(parsedRate) || parsedRate < 0 || parsedRate > 100);

  return (
    <div className="mt-3 flex flex-col gap-4 rounded-lg border bg-muted/15 p-4">
      {!isSubscriptionProvider ? (
        <Field>
          <FieldLabel className="text-xs">{t("authHeader.label")}</FieldLabel>
          <OptionSelect
            label={t("authHeader.label")}
            value={authHeader || DEFAULT_AUTH_SENTINEL}
            options={AUTH_HEADERS.map((ah) => ({
              value: ah || DEFAULT_AUTH_SENTINEL,
              label: t(`authHeader.${ah || "default"}` as never),
            }))}
            onChange={(v) => {
              const next = (v === DEFAULT_AUTH_SENTINEL ? "" : v) as ProviderAuthHeader;
              if (next !== authHeader) onAuthHeaderChange(next);
            }}
          />
          <p className="text-xs text-muted-foreground">{t("authHeader.hint")}</p>
        </Field>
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
        <Field data-invalid={priceRateInvalid || undefined}>
          <FieldLabel htmlFor="mgw-ed-price-rate" className="text-xs">
            {t("providerEditor.priceRateLabel")}
          </FieldLabel>
          <Input
            id="mgw-ed-price-rate"
            type="number"
            step="0.05"
            min={0}
            max={100}
            className="h-8 w-36 tabular-nums"
            value={priceRateInput}
            disabled={countFree}
            aria-invalid={priceRateInvalid || undefined}
            onChange={(e) => onPriceRateInputChange(e.target.value)}
          />
          <p className="text-xs text-muted-foreground">{t("providerEditor.priceRateHint")}</p>
          {priceRateInvalid ? <FieldError>{t("providerEditor.priceRateError")}</FieldError> : null}
        </Field>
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
          <p className="pl-10 text-xs text-muted-foreground">{t("providerEditor.countFreeHint")}</p>
        </div>
        <div className="flex flex-col gap-1">
          <div className="flex items-center gap-2">
            <Switch id="mgw-ed-use-first" checked={useFirst} onCheckedChange={onUseFirstChange} />
            <Label htmlFor="mgw-ed-use-first" className="text-xs font-normal">
              {t("providerEditor.useFirstLabel")}
            </Label>
          </div>
          <p className="pl-10 text-xs text-muted-foreground">{t("providerEditor.useFirstHint")}</p>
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
          <p className="pl-10 text-xs text-muted-foreground">{t("providerEditor.noStandInHint")}</p>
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
      </div>
    </div>
  );
}
