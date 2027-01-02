import { useState } from "react";
import { useTranslation } from "react-i18next";

import { HelpTip } from "~/components/HelpTip";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { PlatformEntryField } from "~/features/machines/components/PlatformEntryField";
import {
  enabledSandboxCapabilities,
  formatLimits,
  hasLimits,
  sameConfigurationSchema,
} from "~/features/machines/sandboxCapabilities";
import {
  analyzeSandboxEndpoint,
  applyDriverSwitch,
  applyPlatformChoice,
  type Driver,
  emptySandboxInput,
  flattenSandboxOptions,
  maxConcurrencyValid,
  optionField,
  optionPattern,
  optionValid,
  optionValue,
  saasDefaults,
  sandboxAdvancedHasErrors,
  sandboxBody,
  sandboxEndpointPlaceholder,
  type SandboxInput,
  sandboxInputValid,
  sandboxOptions,
  type SandboxPlatformOption,
  sandboxTransportError,
  sandboxTransportValid,
  sandboxUrlHelpKey,
  sandboxUrlPlaceholder,
  secureOrPrivate,
  sessionCapPattern,
  sessionCapValid,
  suggestSandboxName,
  supportsSessionCap,
  usesSandboxTrafficUrl,
} from "~/features/machines/sandboxInput";

export {
  analyzeSandboxEndpoint,
  applyDriverSwitch,
  applyPlatformChoice,
  type Driver,
  emptySandboxInput,
  flattenSandboxOptions,
  maxConcurrencyValid,
  optionPattern,
  saasDefaults,
  sandboxAdvancedHasErrors,
  sandboxBody,
  sandboxEndpointPlaceholder,
  type SandboxInput,
  sandboxInputValid,
  sandboxOptions,
  type SandboxPlatformOption,
  sandboxTransportError,
  sandboxTransportValid,
  sandboxUrlHelpKey,
  sandboxUrlPlaceholder,
  secureOrPrivate,
  sessionCapPattern,
  sessionCapValid,
  suggestSandboxName,
  supportsSessionCap,
  usesSandboxTrafficUrl,
};

export function DynamicDriverOptions({
  driver,
  value,
  addressingLocked,
  disabled,
  onChange,
}: {
  driver: Driver | undefined;
  addressingLocked?: boolean;
  value: SandboxInput;
  disabled?: boolean;
  onChange: (patch: Partial<SandboxInput>) => void;
}) {
  const { t } = useTranslation("machines");
  const specs = (driver?.configuration_schema?.option_specs ?? []).filter(
    (spec) =>
      spec.storage === "extra_options" ||
      (optionField(spec) &&
        spec.key !== "session_cap" &&
        value.driver !== "vercel" &&
        value.driver !== "daytona"),
  );
  if (specs.length === 0) return null;
  return (
    <div className="flex flex-col gap-3 rounded-md border bg-muted/20 p-3">
      <p className="text-xs font-medium">{t("sandbox.driverOptions")}</p>
      {specs.map((spec) => {
        const id = "sandbox-driver-option-" + spec.key.replace(/[^A-Za-z0-9_-]/g, "-");
        const raw = optionValue(value, spec);
        const field = optionField(spec);
        const invalid = !optionValid(spec, raw);
        return (
          <Field key={spec.key} data-invalid={invalid || undefined}>
            <FieldLabel htmlFor={id}>
              {spec.label || spec.key}
              {spec.required ? <span className="text-destructive"> *</span> : null}
            </FieldLabel>
            <Input
              id={id}
              aria-required={spec.required}
              aria-describedby={invalid ? id + "-error" : id + "-hint"}
              disabled={disabled || (addressingLocked && spec.addressing)}
              value={raw}
              aria-invalid={invalid}
              onChange={(event) =>
                onChange(
                  field
                    ? { [field]: event.target.value }
                    : { extraOptions: { ...value.extraOptions, [spec.key]: event.target.value } },
                )
              }
            />
            <FieldDescription id={id + "-hint"}>
              {spec.required
                ? t("sandbox.driverOptionRequired")
                : t("sandbox.driverOptionOptional")}
            </FieldDescription>
            {invalid ? (
              <FieldError id={id + "-error"}>
                {t("sandbox.driverOptionMissing", { format: spec.format, max: spec.max_length })}
              </FieldError>
            ) : null}
          </Field>
        );
      })}
    </div>
  );
}

type SandboxTargetFieldsProps = {
  drivers: Driver[];
  value: SandboxInput;
  apiKey: string;
  disabled?: boolean;
  onChange: (v: SandboxInput) => void;
  onApiKeyChange: (key: string) => void;
  onPlatformSelect?: (opt: SandboxPlatformOption) => void;
};

export function SandboxTargetFields({
  drivers,
  value,
  apiKey,
  disabled,
  onChange,
  onApiKeyChange,
  onPlatformSelect,
}: SandboxTargetFieldsProps) {
  const { t, i18n } = useTranslation("machines");
  const options = flattenSandboxOptions(drivers);
  const selectedKey = value.driver ? `${value.driver}:${value.hosting}` : "";
  const selectedOption = options.find(
    (o) =>
      o.key === selectedKey && sameConfigurationSchema(o.meta.configuration_schema, value.schema),
  );
  const optionLabel = (opt: SandboxPlatformOption) => {
    const apiDisplayName = opt.meta.display_name?.trim();
    if (apiDisplayName) {
      return opt.meta.hosting.length > 1
        ? `${apiDisplayName} (${t(`sandbox.hostings.${opt.hosting}`)})`
        : apiDisplayName;
    }
    if (i18n.exists(`machines:sandbox.platformChoices.${opt.choiceKey}`)) {
      return t(`sandbox.platformChoices.${opt.choiceKey}` as never);
    }
    const base = i18n.exists(`machines:sandbox.drivers.${opt.driver}`)
      ? t(`sandbox.drivers.${opt.driver}` as never)
      : opt.driver;
    return opt.meta.hosting.length > 1 ? `${base} (${t(`sandbox.hostings.${opt.hosting}`)})` : base;
  };
  const selectedCapabilities = enabledSandboxCapabilities(selectedOption?.meta.capabilities);
  const [editingSaasMeta, setEditingSaasMeta] = useState(
    () =>
      value.hosting === "saas" && (value.region.trim() === "" || value.dataProcessor.trim() === ""),
  );

  const set = (patch: Partial<SandboxInput>) => onChange({ ...value, ...patch });

  const manualTraffic = Boolean(value.sandboxUrlManual);
  const endpointInfo = analyzeSandboxEndpoint(value.driver, value.endpoint);
  const cubeAutoTraffic =
    value.driver === "cubesandbox" &&
    value.hosting === "self-hosted" &&
    !manualTraffic &&
    (!endpointInfo.valid ||
      (endpointInfo.simpleOrigin &&
        (value.sandboxUrl === "" || value.sandboxUrl === endpointInfo.suggestedSandboxUrl)));

  const showTrafficInput =
    (value.schema?.uses_traffic_url ?? usesSandboxTrafficUrl(value.driver)) &&
    value.hosting !== "saas" &&
    (value.driver !== "cubesandbox" || !cubeAutoTraffic);

  const transportError = value.endpoint && sandboxTransportError(value);

  const saasHasMeta = value.region.trim() !== "" && value.dataProcessor.trim() !== "";
  const showSaasMetaInputs = value.hosting === "saas" && (!saasHasMeta || editingSaasMeta);

  function handlePlatformChange(nextKey: string) {
    const opt = options.find((o) => o.key === nextKey);
    if (!opt) return;
    const next = applyPlatformChoice(value, opt);
    setEditingSaasMeta(
      next.hosting === "saas" && (next.region.trim() === "" || next.dataProcessor.trim() === ""),
    );
    onChange(next);
    onPlatformSelect?.(opt);
  }

  function handleEndpointChange(raw: string) {
    const endpoint = raw.trim();
    const info = analyzeSandboxEndpoint(value.driver, endpoint);
    if (value.driver === "cubesandbox" && !manualTraffic) {
      if (info.valid && info.simpleOrigin) {
        set({ endpoint, sandboxUrl: info.suggestedSandboxUrl, sandboxUrlManual: false });
      } else if (info.valid && !info.simpleOrigin) {
        set({ endpoint, sandboxUrl: "", sandboxUrlManual: true });
      } else {
        set({ endpoint, sandboxUrl: "" });
      }
      return;
    }
    if (
      (value.driver === "e2b" || value.driver === "space") &&
      value.hosting === "self-hosted" &&
      !manualTraffic
    ) {
      set({ endpoint, sandboxUrl: info.suggestedSandboxUrl });
      return;
    }
    set({ endpoint });
  }

  return (
    <FieldGroup>
      <Field>
        <div className="flex items-center gap-1.5">
          <FieldLabel>{t("sandbox.platform")}</FieldLabel>
          <HelpTip content={t("sandbox.driverHelp")} />
        </div>
        <ToggleGroup
          variant="outline"
          size="sm"
          className="flex-wrap"
          aria-label={t("sandbox.platform")}
          disabled={disabled}
          value={selectedOption ? [selectedKey] : []}
          onValueChange={(v) => {
            if (v[0]) handlePlatformChange(v[0]);
          }}
        >
          {options.map((opt) => (
            <ToggleGroupItem key={opt.key} value={opt.key}>
              {optionLabel(opt)}
            </ToggleGroupItem>
          ))}
        </ToggleGroup>
        {selectedOption && selectedCapabilities.length > 0 ? (
          <div className="flex flex-wrap gap-1 pt-1">
            {selectedCapabilities.map((flag) => (
              <Badge key={flag} variant="secondary">
                {t(`sandbox.capabilities.${flag}`)}
              </Badge>
            ))}
          </div>
        ) : null}
        {selectedOption?.meta.capabilities.hibernate === "stop" ? (
          <FieldDescription>{t("sandbox.hibernateStopHelp")}</FieldDescription>
        ) : null}
        {value.driver === "space" ? (
          <FieldDescription>{t("sandbox.spaceRequirements")}</FieldDescription>
        ) : null}
        {selectedOption && hasLimits(selectedOption.meta.limits) ? (
          <FieldDescription>
            {t("sandbox.driverLimits", { limits: formatLimits(selectedOption.meta.limits) })}
          </FieldDescription>
        ) : null}
      </Field>
      <DynamicDriverOptions
        driver={selectedOption?.meta}
        value={value}
        disabled={disabled}
        onChange={set}
      />

      {value.driver && !selectedOption ? (
        <p role="alert">{t("sandbox.selectionLost", { driver: value.driver })}</p>
      ) : null}
      {value.schema?.requires_public_entry ? (
        <FieldDescription>{t("sandbox.publicEntry")}</FieldDescription>
      ) : null}
      {selectedOption ? (
        <>
          {value.hosting === "self-hosted" ? (
            <Field data-invalid={transportError ? true : undefined}>
              <FieldLabel htmlFor="sandbox-endpoint">{t("sandbox.endpoint")}</FieldLabel>
              <Input
                id="sandbox-endpoint"
                className="font-mono"
                maxLength={500}
                disabled={disabled}
                placeholder={sandboxEndpointPlaceholder(value.driver, value.hosting)}
                value={value.endpoint}
                onChange={(e) => handleEndpointChange(e.target.value)}
              />
              {transportError ? <FieldError>{t(transportError)}</FieldError> : null}
              {value.driver === "cubesandbox" && cubeAutoTraffic && endpointInfo.valid ? (
                <div className="flex items-center gap-2 text-xs text-muted-foreground">
                  <span>{t("sandbox.sandboxUrlSameAsApi")}</span>
                  <Button
                    type="button"
                    variant="link"
                    size="sm"
                    className="h-auto p-0 text-xs"
                    disabled={disabled}
                    onClick={() => set({ sandboxUrlManual: true })}
                  >
                    {t("sandbox.sandboxUrlEdit")}
                  </Button>
                </div>
              ) : null}
            </Field>
          ) : null}

          {showTrafficInput ? (
            <Field>
              <div className="flex items-center justify-between gap-2">
                <div className="flex items-center gap-1.5">
                  <FieldLabel htmlFor="sandbox-url">{t("sandbox.sandboxUrl")}</FieldLabel>
                  <HelpTip content={t(sandboxUrlHelpKey(value.driver))} />
                </div>
                {endpointInfo.valid &&
                (value.driver !== "cubesandbox" || endpointInfo.simpleOrigin) &&
                value.sandboxUrl !== value.endpoint ? (
                  <Button
                    type="button"
                    variant="link"
                    size="sm"
                    className="h-auto p-0 text-xs"
                    disabled={disabled}
                    onClick={() => {
                      if (value.driver === "cubesandbox" && endpointInfo.simpleOrigin) {
                        set({
                          sandboxUrl: endpointInfo.suggestedSandboxUrl,
                          sandboxUrlManual: false,
                        });
                      } else {
                        set({ sandboxUrl: value.endpoint, sandboxUrlManual: true });
                      }
                    }}
                  >
                    {t("sandbox.sandboxUrlUseSame")}
                  </Button>
                ) : null}
              </div>
              <Input
                id="sandbox-url"
                className="font-mono"
                maxLength={500}
                disabled={disabled}
                placeholder={sandboxUrlPlaceholder(value.driver)}
                value={value.sandboxUrl}
                onChange={(e) => set({ sandboxUrl: e.target.value.trim(), sandboxUrlManual: true })}
              />
            </Field>
          ) : null}

          {value.driver === "vercel" ? (
            <>
              <FieldDescription>{t("sandbox.vercel.requirements")}</FieldDescription>
              <div className="grid gap-3 sm:grid-cols-2">
                <Field>
                  <FieldLabel htmlFor="sandbox-team">{t("sandbox.options.team_id")}</FieldLabel>
                  <Input
                    id="sandbox-team"
                    className="font-mono"
                    placeholder="team_…"
                    disabled={disabled}
                    value={value.teamId}
                    onChange={(e) => set({ teamId: e.target.value.trim() })}
                  />
                </Field>
                <Field>
                  <div className="flex items-center gap-1.5">
                    <FieldLabel htmlFor="sandbox-project">
                      {t("sandbox.options.project_id")}
                    </FieldLabel>
                    <HelpTip content={t("sandbox.options.vercelHelp")} />
                  </div>
                  <Input
                    id="sandbox-project"
                    className="font-mono"
                    placeholder="prj_…"
                    disabled={disabled}
                    value={value.projectId}
                    onChange={(e) => set({ projectId: e.target.value.trim() })}
                  />
                </Field>
              </div>
            </>
          ) : null}

          <Field>
            <FieldLabel htmlFor="sandbox-api-key">
              {value.driver === "vercel" ? t("sandbox.accessToken") : t("sandbox.apiKey")}
            </FieldLabel>
            <Input
              id="sandbox-api-key"
              type="password"
              autoComplete="off"
              disabled={disabled}
              value={apiKey}
              onChange={(e) => onApiKeyChange(e.target.value)}
            />
            <FieldDescription>{t("sandbox.apiKeyHelp")}</FieldDescription>
          </Field>

          {value.hosting === "saas" ? (
            <div className="flex flex-col gap-3 rounded-md border bg-muted/20 p-3">
              {showSaasMetaInputs ? (
                <div className="flex flex-col gap-3">
                  <div className="grid gap-3 sm:grid-cols-2">
                    <Field>
                      <FieldLabel htmlFor="sandbox-region">
                        {t("sandbox.region")}
                        <span className="text-destructive" aria-hidden>
                          {" "}
                          *
                        </span>
                      </FieldLabel>
                      <Input
                        id="sandbox-region"
                        maxLength={100}
                        disabled={disabled}
                        placeholder="us-east"
                        value={value.region}
                        onChange={(e) => {
                          setEditingSaasMeta(true);
                          set({ region: e.target.value, acknowledged: false });
                        }}
                      />
                    </Field>
                    <Field>
                      <FieldLabel htmlFor="sandbox-processor">
                        {t("sandbox.dataProcessor")}
                        <span className="text-destructive" aria-hidden>
                          {" "}
                          *
                        </span>
                      </FieldLabel>
                      <Input
                        id="sandbox-processor"
                        maxLength={200}
                        disabled={disabled}
                        placeholder={
                          saasDefaults[value.driver as Driver["driver"]]?.dataProcessor ?? "E2B"
                        }
                        value={value.dataProcessor}
                        onChange={(e) => {
                          setEditingSaasMeta(true);
                          set({ dataProcessor: e.target.value, acknowledged: false });
                        }}
                      />
                    </Field>
                  </div>
                  {saasHasMeta ? (
                    <div>
                      <Button
                        type="button"
                        variant="link"
                        size="sm"
                        className="h-auto p-0 text-xs"
                        disabled={disabled}
                        onClick={() => setEditingSaasMeta(false)}
                      >
                        {t("sandbox.saasAckDone")}
                      </Button>
                    </div>
                  ) : null}
                </div>
              ) : null}
              <Field orientation="horizontal">
                <Checkbox
                  id="sandbox-ack"
                  checked={value.acknowledged}
                  disabled={disabled || !saasHasMeta}
                  onCheckedChange={(c) => set({ acknowledged: c === true })}
                />
                <div className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5">
                  <FieldLabel htmlFor="sandbox-ack" className="font-normal">
                    {saasHasMeta
                      ? t("sandbox.saasAckSummary", {
                          processor: value.dataProcessor.trim(),
                          region: value.region.trim(),
                        })
                      : t("sandbox.acknowledge")}
                  </FieldLabel>
                  {saasHasMeta && !showSaasMetaInputs ? (
                    <Button
                      type="button"
                      variant="link"
                      size="sm"
                      className="h-auto p-0 text-xs"
                      disabled={disabled}
                      onClick={() => setEditingSaasMeta(true)}
                    >
                      {t("sandbox.saasAckEdit")}
                    </Button>
                  ) : null}
                </div>
              </Field>
            </div>
          ) : null}
        </>
      ) : null}
    </FieldGroup>
  );
}

type SandboxAdvancedFieldsProps = {
  value: SandboxInput;
  relayAvailable: boolean;
  relaySelectable?: boolean;
  disabled?: boolean;
  onChange: (v: SandboxInput) => void;
};

export function SandboxAdvancedFields({
  value,
  relayAvailable,
  relaySelectable,
  disabled,
  onChange,
}: SandboxAdvancedFieldsProps) {
  const { t } = useTranslation("machines");
  if (!value.driver) return null;
  const set = (patch: Partial<SandboxInput>) => onChange({ ...value, ...patch });
  const transportError = value.endpoint && sandboxTransportError(value);
  const concurrencyInvalid = !maxConcurrencyValid(value.maxConcurrency);
  return (
    <FieldGroup>
      {value.hosting === "saas" ? (
        <Field data-invalid={transportError ? true : undefined}>
          <FieldLabel htmlFor="sandbox-endpoint-adv">{t("sandbox.endpoint")}</FieldLabel>
          <Input
            id="sandbox-endpoint-adv"
            className="font-mono"
            maxLength={500}
            disabled={disabled}
            placeholder={sandboxEndpointPlaceholder(value.driver, value.hosting)}
            value={value.endpoint}
            onChange={(e) => set({ endpoint: e.target.value.trim() })}
          />
          {transportError ? <FieldError>{t(transportError)}</FieldError> : null}
        </Field>
      ) : null}
      {value.driver === "vercel" ? (
        <Field>
          <div className="flex items-center gap-1.5">
            <FieldLabel htmlFor="sandbox-platform-region">{t("sandbox.options.region")}</FieldLabel>
            <HelpTip content={t("sandbox.vercel.regionHelp")} />
          </div>
          <Input
            id="sandbox-platform-region"
            className="font-mono"
            placeholder="iad1"
            disabled={disabled}
            value={value.platformRegion}
            onChange={(e) => set({ platformRegion: e.target.value.trim() })}
          />
        </Field>
      ) : null}
      {value.driver === "daytona" ? (
        <Field>
          <div className="flex items-center gap-1.5">
            <FieldLabel htmlFor="sandbox-platform-region">{t("sandbox.options.region")}</FieldLabel>
            <HelpTip
              content={
                <div className="flex flex-col gap-1.5">
                  <p>{t("sandbox.options.daytonaHelp")}</p>
                  <p>{t("sandbox.options.daytonaRequirements")}</p>
                </div>
              }
            />
          </div>
          <Input
            id="sandbox-platform-region"
            className="font-mono"
            placeholder="us"
            disabled={disabled}
            value={value.platformRegion}
            onChange={(e) => set({ platformRegion: e.target.value.trim() })}
          />
        </Field>
      ) : null}
      {(value.schema?.supports_session_cap ?? supportsSessionCap(value.driver)) ? (
        <Field>
          <div className="flex items-center gap-1.5">
            <FieldLabel htmlFor="sandbox-session-cap">
              {t("sandbox.options.session_cap")}
            </FieldLabel>
            <HelpTip
              content={t(
                value.hosting === "saas"
                  ? "sandbox.options.sessionCapHelp.saas"
                  : "sandbox.options.sessionCapHelp.selfHosted",
              )}
            />
          </div>
          <Input
            id="sandbox-session-cap"
            className="w-32 font-mono"
            disabled={disabled}
            placeholder={value.hosting === "saas" ? "24h" : "0"}
            value={value.sessionCap}
            onChange={(e) => set({ sessionCap: e.target.value.trim() })}
          />
          {!sessionCapValid(value.sessionCap) ? (
            <FieldError>{t("sandbox.options.sessionCapInvalid")}</FieldError>
          ) : null}
        </Field>
      ) : null}
      {(value.schema?.allows_cluster_egress ?? value.driver === "opensandbox") &&
      value.hosting === "self-hosted" ? (
        <Field>
          <div className="flex items-center gap-1.5">
            <FieldLabel>{t("sandbox.egressPolicy")}</FieldLabel>
            <HelpTip content={t(`sandbox.egressPolicyHelp.${value.egressPolicy}`)} />
          </div>
          <ToggleGroup
            variant="outline"
            size="sm"
            aria-label={t("sandbox.egressPolicy")}
            disabled={disabled}
            value={[value.egressPolicy]}
            onValueChange={(v) => {
              if (v[0] === "sandbox" || v[0] === "cluster") set({ egressPolicy: v[0] });
            }}
          >
            {(["sandbox", "cluster"] as const).map((p) => (
              <ToggleGroupItem key={p} value={p}>
                {t(`sandbox.egressPolicies.${p}`)}
              </ToggleGroupItem>
            ))}
          </ToggleGroup>
        </Field>
      ) : null}
      {relayAvailable ? (
        <PlatformEntryField
          value={value.platformEntry}
          relayAvailable={relayAvailable}
          relaySelectable={relaySelectable}
          disabled={disabled}
          onChange={(platformEntry) => set({ platformEntry })}
        />
      ) : null}
      <Field data-invalid={concurrencyInvalid}>
        <div className="flex items-center gap-1.5">
          <FieldLabel htmlFor="sandbox-concurrency">{t("sandbox.concurrency")}</FieldLabel>
          <HelpTip content={t("sandbox.concurrencyHelp")} />
        </div>
        <Input
          id="sandbox-concurrency"
          type="number"
          min={1}
          max={10000}
          disabled={disabled}
          aria-invalid={concurrencyInvalid}
          className="w-32 tabular-nums"
          value={value.maxConcurrency}
          onChange={(e) => set({ maxConcurrency: e.target.value })}
        />
        {concurrencyInvalid ? <FieldError>{t("sandbox.concurrencyInvalid")}</FieldError> : null}
      </Field>
    </FieldGroup>
  );
}
