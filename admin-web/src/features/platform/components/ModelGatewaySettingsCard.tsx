import type { components } from "@opengent/sdk";
import { queryOptions, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldGroup,
  FieldLabel,
} from "~/components/ui/field";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { platformKeys } from "~/features/platform/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Settings = components["schemas"]["ModelGatewaySettings"];
type BoolKey =
  | "new_tenant_allow_model_virtual_keys"
  | "personal_tokens_manage_model_keys"
  | "audit_virtual_key_requests";

/** 模型网关的平台设置（不属于任何租户）。 */
export const modelGatewaySettingsKey = () =>
  [...platformKeys.all, "model-gateway-settings"] as const;

export const modelGatewaySettingsQuery = () =>
  queryOptions({
    queryKey: modelGatewaySettingsKey(),
    queryFn: () => api.platform.getModelGatewaySettings(),
  });

const SWITCHES = [
  { key: "new_tenant_allow_model_virtual_keys", label: "newTenantVirtualKeys" },
  { key: "personal_tokens_manage_model_keys", label: "personalTokens" },
  { key: "audit_virtual_key_requests", label: "auditRequests" },
] as const satisfies readonly { key: BoolKey; label: string }[];

/**
 * 模型网关的平台设置（D-084 第 148、150、152、155 项）：新租户的模型 API Key 默认值、个人 API Token 能否管理模型 API Key、
 * 虚拟 Key 推理请求审计与推理强度的取舍方向。默认值与开关出现之前相同。
 */
export function ModelGatewaySettingsCard() {
  const { t } = useTranslation("gatewaySwitches");
  const query = useQuery(modelGatewaySettingsQuery());
  return (
    <Card className="max-w-2xl" data-testid="model-gateway-settings">
      <CardHeader>
        <CardTitle>{t("platformSettings.title")}</CardTitle>
        <CardDescription>{t("platformSettings.description")}</CardDescription>
      </CardHeader>
      {query.isPending ? (
        <CardContent>
          <Skeleton className="h-24" />
        </CardContent>
      ) : query.isError ? (
        <CardContent>
          <ErrorAlert error={query.error} />
        </CardContent>
      ) : (
        <SettingsForm key={JSON.stringify(query.data)} settings={query.data} />
      )}
    </Card>
  );
}

function SettingsForm({ settings }: { settings: Settings }) {
  const { t } = useTranslation(["gatewaySwitches", "common", "settings"]);
  const [value, setValue] = useState<Settings>(settings);
  const dirty = JSON.stringify(value) !== JSON.stringify(settings);
  const save = useApiMutation({
    mutationFn: () => api.platform.updateModelGatewaySettings({ body: value }),
    invalidate: [modelGatewaySettingsKey()],
    success: t("settings:saved"),
  });
  return (
    <>
      <CardContent>
        <FieldGroup>
          {SWITCHES.map((s) => {
            const id = `mgw-setting-${s.key}`;
            return (
              <Field key={s.key} orientation="horizontal">
                <Switch
                  id={id}
                  checked={value[s.key]}
                  onCheckedChange={(c) => setValue({ ...value, [s.key]: c })}
                />
                <FieldContent>
                  <FieldLabel htmlFor={id}>
                    {t(`gatewaySwitches:platformSettings.${s.label}`)}
                  </FieldLabel>
                  <FieldDescription>
                    {t(`gatewaySwitches:platformSettings.${s.label}Help`)}
                  </FieldDescription>
                </FieldContent>
              </Field>
            );
          })}
          <Field>
            <FieldLabel>{t("gatewaySwitches:platformSettings.effortRounding")}</FieldLabel>
            <OptionSelect
              label={t("gatewaySwitches:platformSettings.effortRounding")}
              value={value.effort_rounding}
              options={[
                { value: "up", label: t("gatewaySwitches:platformSettings.effortUp") },
                { value: "down", label: t("gatewaySwitches:platformSettings.effortDown") },
              ]}
              onChange={(v) => {
                if (v === "up" || v === "down") setValue({ ...value, effort_rounding: v });
              }}
            />
            <FieldDescription>
              {t("gatewaySwitches:platformSettings.effortRoundingHelp")}
            </FieldDescription>
          </Field>
        </FieldGroup>
      </CardContent>
      <CardFooter className="justify-end pt-4">
        <Button disabled={!dirty || save.isPending} onClick={() => save.mutate()}>
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </>
  );
}
