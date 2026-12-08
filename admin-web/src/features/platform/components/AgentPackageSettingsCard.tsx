import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { ChevronDownIcon, ChevronRightIcon, TriangleAlertIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { HelpTip } from "~/components/HelpTip";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { CardContent } from "~/components/ui/card";
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Switch } from "~/components/ui/switch";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { agentPackageSettingsQuery, platformKeys } from "~/features/platform/api";
import {
  QuerySettingsCard,
  SettingsCardForm,
} from "~/features/platform/components/SettingsCardForm";
import { useApiMutation } from "~/hooks/useApiMutation";

type Settings = components["schemas"]["AgentPackageSettings"];
type SettingsBody = Required<
  Pick<
    Settings,
    | "cli_source"
    | "auto_fetch_on_publish"
    | "allow_tenant_override"
    | "start_wait"
    | "start_wait_seconds"
    | "compatible_fallback"
    | "gc_unreferenced_objects"
    | "fetch_verified_only"
    | "fail_on_noncompliant_image"
  >
>;
type SwitchKey =
  | "auto_fetch_on_publish"
  | "allow_tenant_override"
  | "compatible_fallback"
  | "gc_unreferenced_objects"
  | "fetch_verified_only"
  | "fail_on_noncompliant_image";
type AgentPackageSettingsFormProps = { settings: Settings };

const MIN_WAIT_SECONDS = 10;
const MAX_WAIT_SECONDS = 1800;

const SWITCHES: {
  key: SwitchKey;
  i18n:
    | "autoFetch"
    | "fetchVerifiedOnly"
    | "allowTenantOverride"
    | "compatibleFallback"
    | "failOnNoncompliantImage"
    | "gcUnreferencedObjects";
}[] = [
  { key: "auto_fetch_on_publish", i18n: "autoFetch" },
  { key: "fetch_verified_only", i18n: "fetchVerifiedOnly" },
  { key: "allow_tenant_override", i18n: "allowTenantOverride" },
  { key: "compatible_fallback", i18n: "compatibleFallback" },
  { key: "fail_on_noncompliant_image", i18n: "failOnNoncompliantImage" },
  { key: "gc_unreferenced_objects", i18n: "gcUnreferencedObjects" },
];

function toBody(s: Settings): SettingsBody {
  return {
    cli_source: s.cli_source,
    auto_fetch_on_publish: s.auto_fetch_on_publish,
    allow_tenant_override: s.allow_tenant_override ?? false,
    start_wait: s.start_wait ?? "bounded",
    start_wait_seconds: s.start_wait_seconds ?? 180,
    compatible_fallback: s.compatible_fallback ?? false,
    gc_unreferenced_objects: s.gc_unreferenced_objects ?? false,
    fetch_verified_only: s.fetch_verified_only ?? false,
    fail_on_noncompliant_image: s.fail_on_noncompliant_image ?? false,
  };
}

export function hasActiveAgentPackageOverrides(settings: Settings | undefined): boolean {
  if (!settings) return false;
  const body = toBody(settings);
  return (
    settings.effective === false ||
    body.cli_source === "package" ||
    SWITCHES.some((s) => body[s.key]) ||
    body.start_wait !== "bounded" ||
    body.start_wait_seconds !== 180
  );
}

export function AgentPackageSettingsCard() {
  const { t } = useTranslation("platform");
  const query = useQuery(agentPackageSettingsQuery());
  return (
    <QuerySettingsCard
      title={
        <span className="flex items-center gap-2">
          {t("agentPackages.collapsedTitle")}
          <Badge variant="secondary">{t("agentPackages.deprecatedBadge")}</Badge>
        </span>
      }
      query={query}
      testId="agent-package-settings-card"
    >
      {(settings) => (
        <AgentPackageSettingsForm key={JSON.stringify(toBody(settings))} settings={settings} />
      )}
    </QuerySettingsCard>
  );
}

export function AgentPackageSettingsForm({ settings }: AgentPackageSettingsFormProps) {
  const { t } = useTranslation(["platform", "settings"]);
  const initial = toBody(settings);
  const [form, setForm] = useState<SettingsBody>(initial);
  const [seconds, setSeconds] = useState(String(initial.start_wait_seconds));
  const [expanded, setExpanded] = useState(() => hasActiveAgentPackageOverrides(settings));
  const parsedSeconds = Number(seconds);
  const secondsValid =
    Number.isInteger(parsedSeconds) &&
    parsedSeconds >= MIN_WAIT_SECONDS &&
    parsedSeconds <= MAX_WAIT_SECONDS;
  const body: SettingsBody = {
    ...form,
    start_wait_seconds: secondsValid ? parsedSeconds : form.start_wait_seconds,
  };
  const dirty = JSON.stringify(body) !== JSON.stringify(initial);
  const save = useApiMutation({
    mutationFn: () => api.platform.updateAgentPackageSettings({ body }),
    invalidate: [platformKeys.agentPackageSettings()],
    success: t("settings:saved"),
  });

  if (!expanded) {
    return (
      <CardContent className="flex flex-col gap-3">
        <p className="text-xs text-muted-foreground">
          {t("platform:agentPackages.collapsedDescription")}
        </p>
        <div>
          <Button
            type="button"
            variant="outline"
            size="sm"
            aria-expanded={false}
            onClick={() => setExpanded(true)}
          >
            <ChevronRightIcon data-icon="inline-start" />
            {t("platform:agentPackages.expand")}
          </Button>
        </div>
      </CardContent>
    );
  }

  return (
    <SettingsCardForm
      canSave={dirty && (form.start_wait !== "bounded" || secondsValid)}
      saving={save.isPending}
      onSave={() => save.mutate()}
    >
      <div className="mb-4 flex items-start justify-between gap-4">
        <p className="text-xs text-muted-foreground">
          {t("platform:agentPackages.collapsedDescription")}
        </p>
        {!dirty && !hasActiveAgentPackageOverrides(settings) ? (
          <Button
            type="button"
            variant="ghost"
            size="sm"
            className="h-7 shrink-0 text-xs text-muted-foreground"
            aria-expanded={true}
            onClick={() => setExpanded(false)}
          >
            <ChevronDownIcon data-icon="inline-start" />
            {t("platform:agentPackages.collapse")}
          </Button>
        ) : null}
      </div>
      {settings.effective === false ? (
        <Alert className="mb-4" data-testid="agent-packages-ineffective">
          <TriangleAlertIcon />
          <AlertTitle>{t("platform:agentPackages.ineffective.title")}</AlertTitle>
          <AlertDescription>
            {t(
              `platform:agentPackages.ineffective.${settings.ineffective_reason ?? "object_storage_not_configured"}`,
            )}
          </AlertDescription>
        </Alert>
      ) : null}
      <FieldGroup>
        <Field>
          <div className="flex items-center gap-1.5">
            <FieldLabel>{t("platform:agentPackages.cliSource")}</FieldLabel>
            <HelpTip content={t(`platform:agentPackages.sourceHelp.${form.cli_source}`)} />
          </div>
          <OptionSelect
            label={t("platform:agentPackages.cliSource")}
            className="w-72"
            value={form.cli_source}
            options={[
              { value: "image", label: t("platform:agentPackages.sources.image") },
              { value: "package", label: t("platform:agentPackages.sources.package") },
            ]}
            onChange={(v) => {
              const nextSource = v === "package" ? "package" : "image";
              setForm({ ...form, cli_source: nextSource });
            }}
          />
        </Field>
        <Field data-invalid={form.start_wait === "bounded" && !secondsValid}>
          <div className="flex items-center gap-1.5">
            <FieldLabel>{t("platform:agentPackages.startWait.label")}</FieldLabel>
            <HelpTip content={t(`platform:agentPackages.startWait.help.${form.start_wait}`)} />
          </div>
          <div className="flex items-center gap-2">
            <OptionSelect
              label={t("platform:agentPackages.startWait.label")}
              className="w-56"
              value={form.start_wait}
              options={(["bounded", "always", "never"] as const).map((v) => ({
                value: v,
                label: t(`platform:agentPackages.startWait.modes.${v}`),
              }))}
              onChange={(v) =>
                setForm({
                  ...form,
                  start_wait: v === "always" || v === "never" ? v : "bounded",
                })
              }
            />
            {form.start_wait === "bounded" ? (
              <Input
                id="agent-packages-wait-seconds"
                type="number"
                className="w-28 tabular-nums"
                min={MIN_WAIT_SECONDS}
                max={MAX_WAIT_SECONDS}
                aria-label={t("platform:agentPackages.startWait.seconds")}
                aria-invalid={!secondsValid}
                value={seconds}
                onChange={(e) => setSeconds(e.target.value)}
              />
            ) : null}
          </div>
          {form.start_wait === "bounded" && !secondsValid ? (
            <FieldError>
              {t("platform:agentPackages.startWait.invalidSeconds", {
                min: MIN_WAIT_SECONDS,
                max: MAX_WAIT_SECONDS,
              })}
            </FieldError>
          ) : null}
        </Field>
        {SWITCHES.map(({ key, i18n }) => (
          <Field key={key} orientation="horizontal">
            <Switch
              id={`agent-packages-${key}`}
              checked={form[key]}
              onCheckedChange={(c) => setForm({ ...form, [key]: c })}
            />
            <div className="flex items-center gap-1.5">
              <FieldLabel htmlFor={`agent-packages-${key}`}>
                {t(`platform:agentPackages.switches.${i18n}.label`)}
              </FieldLabel>
              <HelpTip content={t(`platform:agentPackages.switches.${i18n}.help`)} />
            </div>
          </Field>
        ))}
      </FieldGroup>
    </SettingsCardForm>
  );
}
