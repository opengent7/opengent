import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { isApiError } from "~/api/errors";
import { AdvancedSection } from "~/components/AdvancedSection";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import {
  isBuiltinDriver,
  machineKeys,
  sandboxDriversQuery,
  tenantHeaders,
} from "~/features/machines/api";
import { SandboxStaleRevisionAlert } from "~/features/machines/components/SandboxAlerts";
import { DynamicDriverOptions } from "~/features/machines/components/SandboxTargetFields";
import { VercelTargetOptions } from "~/features/machines/components/VercelTargetOptions";
import {
  isStaleSandboxRevision,
  sameConfigurationSchema,
  sandboxDriverDisplayName,
  sandboxRevision,
} from "~/features/machines/sandboxCapabilities";
import {
  applyDriverSwitch,
  maxConcurrencyValid,
  saasDefaults,
  sandboxEndpointPlaceholder,
  type SandboxInput,
  sandboxInputValid,
  sandboxOptions,
  sandboxTransportError,
  sandboxUrlHelpKey,
  sandboxUrlPlaceholder,
  sessionCapValid,
  supportsSessionCap,
  usesSandboxTrafficUrl,
} from "~/features/machines/sandboxInput";
import { useApiMutation } from "~/hooks/useApiMutation";

type Target = components["schemas"]["Target"];
type Driver = components["schemas"]["SandboxDriver"];
type SandboxConfig = NonNullable<Target["sandbox"]>;
type UpdateSandboxBody = components["schemas"]["UpdateSandboxTargetRequest"];

type SandboxConfigEditorProps = {
  tenant: string;
  target: Target;
  onDone: () => void;
};

function initialSandboxInput(sb: SandboxConfig): SandboxInput {
  return {
    driver: sb.driver,
    hosting: sb.hosting,
    endpoint: sb.endpoint,
    sandboxUrl: sb.sandbox_url ?? "",
    egressPolicy: sb.egress_policy,
    platformEntry: sb.platform_entry,
    maxConcurrency: String(sb.max_concurrency),
    region: sb.region,
    dataProcessor: sb.data_processor,
    acknowledged: sb.hosting === "saas",
    teamId: sb.options.team_id ?? "",
    projectId: sb.options.project_id ?? "",
    platformRegion: sb.options.region ?? "",
    sessionCap: sb.options.session_cap ?? "",
    extraOptions: sb.extra_options ?? {},
    schema: sb.configuration_schema,
  };
}

function needsSaasAck(value: SandboxInput, current: SandboxConfig): boolean {
  return (
    value.hosting === "saas" &&
    (current.hosting !== "saas" ||
      value.driver !== current.driver ||
      value.region.trim() !== current.region ||
      value.dataProcessor.trim() !== current.data_processor)
  );
}

function buildUpdateBody(value: SandboxInput, current: SandboxConfig): UpdateSandboxBody {
  const requireAck = needsSaasAck(value, current);
  return {
    driver: value.driver as NonNullable<UpdateSandboxBody["driver"]>,
    hosting: value.hosting,
    endpoint: value.endpoint.trim(),
    ...((value.schema?.uses_traffic_url ?? usesSandboxTrafficUrl(value.driver))
      ? { sandbox_url: value.hosting === "saas" ? "" : value.sandboxUrl.trim() }
      : {}),
    egress_policy:
      (value.schema?.allows_cluster_egress ?? value.driver === "opensandbox") &&
      value.hosting === "self-hosted"
        ? value.egressPolicy
        : "sandbox",
    max_concurrency: Number(value.maxConcurrency),
    ...sandboxOptions(value, true),
    ...(value.hosting === "saas"
      ? {
          region: value.region.trim(),
          data_processor: value.dataProcessor.trim(),
          ...(requireAck ? { acknowledge_data_processing: value.acknowledged } : {}),
        }
      : {}),
  };
}

export function SandboxConfigEditor({ tenant, target, onDone }: SandboxConfigEditorProps) {
  const { t, i18n } = useTranslation(["machines", "common"]);
  const queryClient = useQueryClient();
  const sb = target.sandbox!;
  const [value, setValue] = useState<SandboxInput>(() => initialSandboxInput(sb));
  const [editingSaasMeta, setEditingSaasMeta] = useState(
    () => sb.hosting === "saas" && (sb.region.trim() === "" || sb.data_processor.trim() === ""),
  );
  const [error, setError] = useState<unknown>(null);
  const driversQuery = useQuery(sandboxDriversQuery(tenant));
  const fetched = (driversQuery.data?.selectable ?? []).filter((d) => d.hosting.length > 0);
  const drivers: Driver[] = fetched.some((d) => d.driver === sb.driver)
    ? fetched
    : [
        {
          driver: sb.driver,
          configuration_schema: sb.configuration_schema,
          hosting: [sb.hosting],
          capabilities: sb.capabilities,
          limits: sb.limits,
          egress_modes: sb.egress_modes,
        },
        ...fetched,
      ];
  const driver = drivers.find((d) => d.driver === value.driver);
  const selectedUnsupported = driversQuery.data?.unsupported.find((d) => d.driver === value.driver);
  const addressingLocked = sb.running_instances > 0;
  const set = (patch: Partial<SandboxInput>) => setValue((prev) => ({ ...prev, ...patch }));
  const transportError = value.endpoint && sandboxTransportError(value);
  const concurrencyInvalid = !maxConcurrencyValid(value.maxConcurrency);
  const regionInvalid =
    value.hosting === "saas" && (value.region.trim() === "" || value.region.trim().length > 100);
  const processorInvalid =
    value.hosting === "saas" &&
    (value.dataProcessor.trim() === "" || value.dataProcessor.trim().length > 200);
  const schemaChanged =
    !sameConfigurationSchema(value.schema, driver?.configuration_schema) &&
    (value.schema !== undefined || !isBuiltinDriver(value.driver));
  const unavailable =
    Boolean(selectedUnsupported) ||
    !driver?.hosting.includes(value.hosting) ||
    schemaChanged ||
    (!isBuiltinDriver(value.driver) && sb.configuration_revision === undefined) ||
    (!value.schema && sb.configuration_revision !== undefined);
  const needsAck = needsSaasAck(value, sb);
  const valid =
    !unavailable &&
    (driversQuery.isSuccess || value.driver === sb.driver) &&
    sandboxInputValid(needsAck ? value : { ...value, acknowledged: true }, driver);

  const defaultSaasEndpoint =
    value.hosting === "saas" ? saasDefaults[value.driver as Driver["driver"]]?.endpoint : undefined;
  const hideSaasEndpointUnderAdvanced = Boolean(defaultSaasEndpoint);
  const endpointCustomOrInvalid =
    Boolean(transportError) ||
    value.endpoint.trim() === "" ||
    (defaultSaasEndpoint !== undefined && value.endpoint !== defaultSaasEndpoint);
  const saasHasMeta = value.region.trim() !== "" && value.dataProcessor.trim() !== "";
  const showSaasMetaInputs = value.hosting === "saas" && (!saasHasMeta || editingSaasMeta);

  const save = useApiMutation({
    mutationFn: () =>
      api.targets.update({
        path: { target: target.id },
        headers: tenantHeaders(tenant),
        body: { ...sandboxRevision(sb), sandbox: buildUpdateBody(value, sb) },
      }),
    invalidate: [machineKeys.target(tenant, target.id), machineKeys.targetLists(tenant)],
    success: t("machines:sandbox.configSaved"),
    onSuccess: onDone,
    toastError: false,
  });

  const errorMessageOverride = (() => {
    if (!isApiError(error, "INVALID_STATE")) return undefined;
    const reason = error.details?.reason;
    if (reason === "target_has_instances") return t("machines:sandbox.errors.targetHasInstances");
    if (reason === "saas_not_allowed") return t("machines:sandbox.errors.saasNotAllowed");
    return undefined;
  })();

  const reloadTarget = () => {
    setError(null);
    void queryClient.invalidateQueries({ queryKey: machineKeys.target(tenant, target.id) });
  };

  const endpointField = (
    <Field data-invalid={Boolean(transportError) || undefined}>
      <FieldLabel htmlFor="sandbox-edit-endpoint">{t("machines:sandbox.endpoint")}</FieldLabel>
      <Input
        id="sandbox-edit-endpoint"
        className="font-mono"
        maxLength={500}
        disabled={save.isPending || addressingLocked}
        aria-invalid={Boolean(transportError) || undefined}
        placeholder={sandboxEndpointPlaceholder(value.driver, value.hosting)}
        value={value.endpoint}
        onChange={(e) => set({ endpoint: e.target.value.trim() })}
      />
      {transportError ? <FieldError>{t(transportError)}</FieldError> : null}
    </Field>
  );

  return (
    <div className="flex flex-col gap-4 rounded-lg border bg-muted/20 p-4">
      {driversQuery.isPending ? <p role="status">{t("machines:sandbox.loading")}</p> : null}
      {driversQuery.isError ? (
        <ErrorAlert
          title={t("machines:sandbox.driversLoadError")}
          error={driversQuery.error}
          onRetry={
            isApiError(driversQuery.error, "PERMISSION_DENIED")
              ? undefined
              : () => void driversQuery.refetch()
          }
        />
      ) : null}
      {unavailable ? (
        <p role="alert">
          {selectedUnsupported
            ? `${selectedUnsupported.display_name || selectedUnsupported.driver} `
            : ""}
          {t("machines:sandbox.unsupported")}
        </p>
      ) : null}
      {isStaleSandboxRevision(error) ? (
        <SandboxStaleRevisionAlert error={error} onReload={reloadTarget} />
      ) : error ? (
        <ErrorAlert error={error} message={errorMessageOverride} />
      ) : null}
      <FieldGroup>
        <Field>
          <FieldLabel>{t("machines:sandbox.driver")}</FieldLabel>
          <ToggleGroup
            variant="outline"
            size="sm"
            aria-label={t("machines:sandbox.driver")}
            disabled={save.isPending || addressingLocked}
            value={value.driver ? [value.driver] : []}
            onValueChange={(v) => {
              const next = drivers.find((d) => d.driver === v[0]);
              if (next) {
                const patch = applyDriverSwitch(value, next);
                const nextHosting = patch.hosting ?? value.hosting;
                const nextRegion = (patch.region ?? value.region).trim();
                const nextProcessor = (patch.dataProcessor ?? value.dataProcessor).trim();
                const sameSaas =
                  nextHosting === "saas" &&
                  sb.hosting === "saas" &&
                  next.driver === sb.driver &&
                  nextRegion === sb.region &&
                  nextProcessor === sb.data_processor;
                setEditingSaasMeta(
                  nextHosting === "saas" && (nextRegion === "" || nextProcessor === ""),
                );
                set({
                  ...patch,
                  acknowledged: sameSaas,
                });
              }
            }}
          >
            {drivers.map((d) => (
              <ToggleGroupItem key={d.driver} value={d.driver}>
                {sandboxDriverDisplayName(d.driver, drivers, (key) =>
                  i18n.exists(`machines:sandbox.drivers.${key}`)
                    ? t(`machines:sandbox.drivers.${key}` as never)
                    : undefined,
                )}
              </ToggleGroupItem>
            ))}
          </ToggleGroup>
          {addressingLocked ? (
            <FieldDescription>{t("machines:sandbox.driverLockedWithInstances")}</FieldDescription>
          ) : null}
        </Field>
        {driver && driver.hosting.length > 1 ? (
          <Field>
            <FieldLabel>{t("machines:sandbox.hosting")}</FieldLabel>
            <ToggleGroup
              variant="outline"
              size="sm"
              aria-label={t("machines:sandbox.hosting")}
              disabled={save.isPending || addressingLocked}
              value={[value.hosting]}
              onValueChange={(v) => {
                if (v[0] === "self-hosted" || v[0] === "saas") {
                  const defaults = saasDefaults[value.driver as Driver["driver"]];
                  if (v[0] === "saas") {
                    const nextDataProcessor = defaults
                      ? value.dataProcessor || defaults.dataProcessor
                      : value.dataProcessor;
                    const nextRegion = defaults
                      ? value.region || defaults.region || ""
                      : value.region;
                    const sameSaas =
                      sb.hosting === "saas" &&
                      value.driver === sb.driver &&
                      nextRegion.trim() === sb.region &&
                      nextDataProcessor.trim() === sb.data_processor;
                    setEditingSaasMeta(nextRegion.trim() === "" || nextDataProcessor.trim() === "");
                    set({
                      hosting: "saas",
                      sandboxUrl: "",
                      ...(defaults
                        ? {
                            endpoint: defaults.endpoint,
                            dataProcessor: nextDataProcessor,
                            region: nextRegion,
                          }
                        : {}),
                      acknowledged: sameSaas,
                    });
                  } else {
                    setEditingSaasMeta(false);
                    set({
                      hosting: "self-hosted",
                      ...(defaults && value.endpoint === defaults.endpoint
                        ? {
                            endpoint:
                              sb.driver === value.driver && sb.hosting === "self-hosted"
                                ? sb.endpoint
                                : "",
                          }
                        : {}),
                      acknowledged: false,
                    });
                  }
                }
              }}
            >
              {driver.hosting.map((h) => (
                <ToggleGroupItem key={h} value={h}>
                  {t(`machines:sandbox.hostings.${h}`)}
                </ToggleGroupItem>
              ))}
            </ToggleGroup>
          </Field>
        ) : null}
        {!hideSaasEndpointUnderAdvanced ? endpointField : null}
        {(value.schema?.uses_traffic_url ?? usesSandboxTrafficUrl(value.driver)) &&
        value.hosting !== "saas" ? (
          <Field>
            <FieldLabel htmlFor="sandbox-edit-url">{t("machines:sandbox.sandboxUrl")}</FieldLabel>
            <Input
              id="sandbox-edit-url"
              className="font-mono"
              maxLength={500}
              disabled={save.isPending || addressingLocked}
              placeholder={sandboxUrlPlaceholder(value.driver)}
              value={value.sandboxUrl}
              onChange={(e) => set({ sandboxUrl: e.target.value.trim() })}
            />
            <FieldDescription>{t(`machines:${sandboxUrlHelpKey(value.driver)}`)}</FieldDescription>
          </Field>
        ) : null}
        {(value.schema?.supports_session_cap ?? supportsSessionCap(value.driver)) ? (
          <Field>
            <FieldLabel htmlFor="sandbox-edit-session-cap">
              {t("machines:sandbox.options.session_cap")}
            </FieldLabel>
            <Input
              id="sandbox-edit-session-cap"
              className="w-32 font-mono"
              disabled={save.isPending}
              placeholder={value.hosting === "saas" ? "24h" : "0"}
              value={value.sessionCap}
              onChange={(e) => set({ sessionCap: e.target.value.trim() })}
            />
            <FieldDescription>
              {t(
                value.hosting === "saas"
                  ? "machines:sandbox.options.sessionCapHelp.saas"
                  : "machines:sandbox.options.sessionCapHelp.selfHosted",
              )}
            </FieldDescription>
            {!sessionCapValid(value.sessionCap) ? (
              <FieldError>{t("machines:sandbox.options.sessionCapInvalid")}</FieldError>
            ) : null}
          </Field>
        ) : null}
        {value.driver === "vercel" ? (
          <VercelTargetOptions
            value={value}
            disabled={save.isPending || addressingLocked}
            onChange={set}
          />
        ) : null}
        {value.driver === "daytona" ? (
          <Field>
            <FieldLabel htmlFor="sandbox-edit-platform-region">
              {t("machines:sandbox.options.region")}
            </FieldLabel>
            <Input
              id="sandbox-edit-platform-region"
              className="font-mono"
              disabled={save.isPending || addressingLocked}
              placeholder="us"
              value={value.platformRegion}
              onChange={(e) => set({ platformRegion: e.target.value.trim() })}
            />
            <FieldDescription>{t("machines:sandbox.options.daytonaHelp")}</FieldDescription>
          </Field>
        ) : null}
        {(value.schema?.allows_cluster_egress ?? value.driver === "opensandbox") &&
        value.hosting === "self-hosted" ? (
          <Field>
            <FieldLabel>{t("machines:sandbox.egressPolicy")}</FieldLabel>
            <ToggleGroup
              variant="outline"
              size="sm"
              aria-label={t("machines:sandbox.egressPolicy")}
              disabled={save.isPending}
              value={[value.egressPolicy]}
              onValueChange={(v) => {
                if (v[0] === "sandbox" || v[0] === "cluster") set({ egressPolicy: v[0] });
              }}
            >
              {(["sandbox", "cluster"] as const).map((p) => (
                <ToggleGroupItem key={p} value={p}>
                  {t(`machines:sandbox.egressPolicies.${p}`)}
                </ToggleGroupItem>
              ))}
            </ToggleGroup>
            <FieldDescription>
              {t(`machines:sandbox.egressPolicyHelp.${value.egressPolicy}`)}
            </FieldDescription>
          </Field>
        ) : null}
        <DynamicDriverOptions
          driver={driver && { ...driver, configuration_schema: value.schema }}
          value={value}
          disabled={save.isPending}
          addressingLocked={addressingLocked}
          onChange={set}
        />
        <Field data-invalid={concurrencyInvalid}>
          <FieldLabel htmlFor="sandbox-edit-concurrency">
            {t("machines:sandbox.concurrency")}
          </FieldLabel>
          <Input
            id="sandbox-edit-concurrency"
            type="number"
            min={1}
            max={10000}
            disabled={save.isPending}
            aria-invalid={concurrencyInvalid}
            className="w-32 tabular-nums"
            value={value.maxConcurrency}
            onChange={(e) => set({ maxConcurrency: e.target.value })}
          />
          <FieldDescription>{t("machines:sandbox.concurrencyHelp")}</FieldDescription>
          {concurrencyInvalid ? (
            <FieldError>{t("machines:sandbox.concurrencyInvalid")}</FieldError>
          ) : null}
        </Field>
        {hideSaasEndpointUnderAdvanced ? (
          <AdvancedSection
            title={t("machines:wizard.advanced")}
            badge={transportError ? t("machines:wizard.advancedHasErrors") : undefined}
            defaultOpen={endpointCustomOrInvalid}
            forceOpen={Boolean(transportError) || value.endpoint.trim() === ""}
          >
            {endpointField}
          </AdvancedSection>
        ) : null}
        {value.hosting === "saas" ? (
          <div className="flex flex-col gap-3 rounded-md border bg-background/60 p-3">
            {showSaasMetaInputs ? (
              <div className="flex flex-col gap-3">
                <div className="grid gap-3 sm:grid-cols-2">
                  <Field data-invalid={regionInvalid || undefined}>
                    <FieldLabel htmlFor="sandbox-edit-region">
                      {t("machines:sandbox.region")}
                    </FieldLabel>
                    <Input
                      id="sandbox-edit-region"
                      maxLength={100}
                      disabled={save.isPending}
                      aria-invalid={regionInvalid || undefined}
                      value={value.region}
                      onChange={(e) => {
                        setEditingSaasMeta(true);
                        set({ region: e.target.value, acknowledged: false });
                      }}
                    />
                    {regionInvalid ? (
                      <FieldError>{t("machines:sandbox.regionRequired")}</FieldError>
                    ) : null}
                  </Field>
                  <Field data-invalid={processorInvalid || undefined}>
                    <FieldLabel htmlFor="sandbox-edit-processor">
                      {t("machines:sandbox.dataProcessor")}
                    </FieldLabel>
                    <Input
                      id="sandbox-edit-processor"
                      maxLength={200}
                      disabled={save.isPending}
                      aria-invalid={processorInvalid || undefined}
                      value={value.dataProcessor}
                      onChange={(e) => {
                        setEditingSaasMeta(true);
                        set({ dataProcessor: e.target.value, acknowledged: false });
                      }}
                    />
                    {processorInvalid ? (
                      <FieldError>{t("machines:sandbox.dataProcessorRequired")}</FieldError>
                    ) : null}
                  </Field>
                </div>
                {saasHasMeta ? (
                  <div>
                    <Button
                      type="button"
                      variant="link"
                      size="sm"
                      className="h-auto p-0 text-xs"
                      disabled={save.isPending}
                      onClick={() => setEditingSaasMeta(false)}
                    >
                      {t("machines:sandbox.saasAckDone")}
                    </Button>
                  </div>
                ) : null}
              </div>
            ) : null}
            {needsAck ? (
              <Field orientation="horizontal">
                <Checkbox
                  id="sandbox-edit-ack"
                  checked={value.acknowledged}
                  disabled={save.isPending || !saasHasMeta}
                  onCheckedChange={(c) => set({ acknowledged: c === true })}
                />
                <div className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5">
                  <FieldLabel htmlFor="sandbox-edit-ack" className="font-normal">
                    {saasHasMeta
                      ? t("machines:sandbox.saasAckSummary", {
                          processor: value.dataProcessor.trim(),
                          region: value.region.trim(),
                        })
                      : t("machines:sandbox.acknowledge")}
                  </FieldLabel>
                  {saasHasMeta && !showSaasMetaInputs ? (
                    <Button
                      type="button"
                      variant="link"
                      size="sm"
                      className="h-auto p-0 text-xs"
                      disabled={save.isPending}
                      onClick={() => setEditingSaasMeta(true)}
                    >
                      {t("machines:sandbox.saasAckEdit")}
                    </Button>
                  ) : null}
                </div>
              </Field>
            ) : !showSaasMetaInputs ? (
              <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-muted-foreground">
                <span>
                  {t("machines:sandbox.saasMetaSummary", {
                    processor: value.dataProcessor.trim(),
                    region: value.region.trim(),
                  })}
                </span>
                <Button
                  type="button"
                  variant="link"
                  size="sm"
                  className="h-auto p-0 text-xs"
                  disabled={save.isPending}
                  onClick={() => setEditingSaasMeta(true)}
                >
                  {t("machines:sandbox.saasAckEdit")}
                </Button>
              </div>
            ) : null}
          </div>
        ) : null}
      </FieldGroup>
      <p className="text-xs text-muted-foreground">{t("machines:sandbox.configRecheckHint")}</p>
      <div className="flex gap-2">
        <Button
          size="sm"
          disabled={!valid || save.isPending || isStaleSandboxRevision(error)}
          onClick={() => {
            setError(null);
            save.mutate(undefined, { onError: setError });
          }}
        >
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
        <Button variant="outline" size="sm" disabled={save.isPending} onClick={onDone}>
          {t("common:actions.cancel")}
        </Button>
      </div>
    </div>
  );
}
