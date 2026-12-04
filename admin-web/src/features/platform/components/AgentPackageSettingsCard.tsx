import type { components } from "@opengent/sdk";
import { queryOptions, useQuery } from "@tanstack/react-query";
import { ChevronDownIcon, ChevronRightIcon, TriangleAlertIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { platformKeys } from "~/features/platform/api";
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

/** 有限等待的范围（秒），与服务端校验一致。 */
const MIN_WAIT_SECONDS = 10;
const MAX_WAIT_SECONDS = 1800;

/** 开关的显示顺序与 i18n key（platform:agentPackages.switches.<key>）。 */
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

/** 响应中省略的开关取默认值（默认值即已确认的行为）。 */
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

export const agentPackageSettingsKey = () =>
  [...platformKeys.all, "agent-package-settings"] as const;

export const agentPackageSettingsQuery = () =>
  queryOptions({
    queryKey: agentPackageSettingsKey(),
    queryFn: () => api.platform.getAgentPackageSettings(),
  });

/**
 * Agent CLI 来源（需求文档 §9.7，plan-execution-runtime.md 6.1，待确认第 243、252 项）：image（默认）使用 Runtime 镜像预装的
 * CLI；package 在实例启动、唤醒、重启时挂载按版本解析出的制品，失败时退回镜像 CLI。部署没有对象存储时不能改为 package
 * （OBJECT_STORAGE_NOT_CONFIGURED），已经是 package 的设置标明不生效（effective=false，待确认第 276 项）。
 * 其余开关（第 243、248、250–252、262 项）的默认值保持已确认的行为。
 */
export function AgentPackageSettingsCard() {
  const { t } = useTranslation("platform");
  const query = useQuery(agentPackageSettingsQuery());
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("agentPackages.title")}</CardTitle>
        <CardDescription>{t("agentPackages.description")}</CardDescription>
      </CardHeader>
      {query.isPending ? (
        <CardContent>
          <Skeleton className="h-12" />
        </CardContent>
      ) : query.isError ? (
        <CardContent>
          <ErrorAlert error={query.error} />
        </CardContent>
      ) : (
        <AgentPackageSettingsForm key={JSON.stringify(toBody(query.data))} settings={query.data} />
      )}
    </Card>
  );
}

export function AgentPackageSettingsForm({ settings }: AgentPackageSettingsFormProps) {
  const { t } = useTranslation(["platform", "common", "settings"]);
  const initial = toBody(settings);
  const [form, setForm] = useState<SettingsBody>(initial);
  const [seconds, setSeconds] = useState(String(initial.start_wait_seconds));
  const [advancedOpen, setAdvancedOpen] = useState(
    initial.cli_source === "package" ||
      SWITCHES.some((s) => initial[s.key]) ||
      initial.start_wait !== "bounded" ||
      initial.start_wait_seconds !== 180,
  );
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
    invalidate: [agentPackageSettingsKey()],
    success: t("settings:saved"),
  });
  return (
    <>
      <CardContent>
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
                if (nextSource === "package") setAdvancedOpen(true);
              }}
            />
          </Field>
          <div>
            <Button
              type="button"
              variant="ghost"
              size="sm"
              className="-ml-2 h-8 text-xs text-muted-foreground"
              aria-expanded={advancedOpen}
              onClick={() => setAdvancedOpen((v) => !v)}
            >
              {advancedOpen ? (
                <ChevronDownIcon data-icon="inline-start" />
              ) : (
                <ChevronRightIcon data-icon="inline-start" />
              )}
              {t("platform:agentPackages.advancedToggle")}
            </Button>
          </div>
          {advancedOpen ? (
            <>
              <Field data-invalid={form.start_wait === "bounded" && !secondsValid}>
                <div className="flex items-center gap-1.5">
                  <FieldLabel>{t("platform:agentPackages.startWait.label")}</FieldLabel>
                  <HelpTip
                    content={t(`platform:agentPackages.startWait.help.${form.start_wait}`)}
                  />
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
            </>
          ) : null}
        </FieldGroup>
      </CardContent>
      <CardFooter className="justify-end">
        <Button
          disabled={!dirty || save.isPending || (form.start_wait === "bounded" && !secondsValid)}
          onClick={() => save.mutate()}
        >
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </>
  );
}
