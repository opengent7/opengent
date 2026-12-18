import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { PlusIcon, XIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { CopyButton } from "~/components/CopyButton";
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
import {
  Field,
  FieldDescription,
  FieldGroup,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { settingsKeys, ssoQuery } from "~/features/settings/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Tenant = components["schemas"]["Tenant"];
type Input_ = components["schemas"]["SSOConfigInput"] & { protocol: Protocol };
type Mapping = components["schemas"]["RoleMapping"];
type Role = Mapping["role"];
type Protocol = components["schemas"]["SSOProtocol"];
const ROLES: Role[] = ["member", "tenant_admin", "auditor"];
const PROTOCOLS: Protocol[] = ["oidc", "feishu", "dingtalk", "wecom"];
const NONE = "__none__";
type SSOCardProps = { tenant: Tenant };
type SSOFormProps = {
  tenant: Tenant;
  config: components["schemas"]["SSOConfig"] | null;
  queryKey: readonly unknown[];
};

export function SSOCard({ tenant }: SSOCardProps) {
  const key = settingsKeys.sso(tenant.slug);
  const query = useQuery(ssoQuery(tenant.slug));
  if (query.isPending) return <Skeleton className="h-64" />;
  if (query.isError) return <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />;
  return (
    <SSOForm key={JSON.stringify(query.data)} tenant={tenant} config={query.data} queryKey={key} />
  );
}

function initialSSOState(config: components["schemas"]["SSOConfig"] | null): Input_ {
  return {
    protocol: config?.protocol ?? "oidc",
    issuer: config?.protocol === "oidc" ? config.issuer : "",
    org_id: config?.org_id ?? "",
    agent_id: config?.agent_id ?? "",
    client_id: config?.client_id ?? "",
    client_secret: "",
    groups_claim: config?.groups_claim ?? "groups",
    role_mappings: config?.role_mappings ?? [],
    default_role: (config?.default_role ?? "member") as Input_["default_role"],
    enabled: config?.enabled ?? false,
  };
}

function SSOForm({ tenant, config, queryKey }: SSOFormProps) {
  const { t } = useTranslation(["settings", "common", "users"]);
  const baseline = initialSSOState(config);
  const [v, setV] = useState<Input_>(baseline);
  const [test, setTest] = useState<components["schemas"]["SSOTestResult"] | null>(null);
  const dirty = JSON.stringify(v) !== JSON.stringify(baseline);
  const origin = typeof window !== "undefined" ? window.location.origin : "";
  const callbackUrl = config?.callback_url ?? `${origin}/api/v1/auth/oidc/${tenant.slug}/callback`;
  const loginUrl = config?.login_url ?? `${origin}/api/v1/auth/oidc/${tenant.slug}/authorize`;
  const oidc = v.protocol === "oidc";
  const issuer = v.issuer ?? "";
  const issuerValid = /^https:\/\/\S+$/.test(issuer);
  const agentIdValid = /^\d{1,16}$/.test(v.agent_id ?? "");
  const protocolValid = oidc
    ? issuerValid
    : v.default_role !== "" && (v.protocol !== "wecom" || agentIdValid);
  const identityChanged =
    config !== null &&
    (v.protocol !== config.protocol ||
      (oidc
        ? issuer.trim().replace(/\/+$/, "") !== config.issuer.trim().replace(/\/+$/, "")
        : v.client_id.trim() !== config.client_id));
  const secretRequired = config === null || identityChanged;
  const valid =
    protocolValid &&
    v.client_id.trim() !== "" &&
    (!secretRequired || (v.client_secret ?? "") !== "");
  const save = useApiMutation({
    mutationFn: () =>
      api.tenants.putSSO({
        path: { tenant: tenant.slug },
        body: {
          ...v,
          issuer: oidc ? issuer : undefined,
          org_id: v.protocol === "feishu" || v.protocol === "dingtalk" ? v.org_id : undefined,
          agent_id: v.protocol === "wecom" ? v.agent_id : undefined,
          client_secret: v.client_secret || undefined,
          role_mappings: oidc ? v.role_mappings.filter((m) => m.group.trim() !== "") : [],
        },
      }),
    invalidate: [queryKey],
    success: t("settings:saved"),
    onSuccess: () => setV((cur) => ({ ...cur, client_secret: "" })),
  });
  const runTest = useApiMutation({
    mutationFn: () => api.tenants.testSSO({ path: { tenant: tenant.slug } }),
    onSuccess: (r) => setTest(r),
  });
  const setMapping = (i: number, m: Partial<Mapping>) =>
    setV({ ...v, role_mappings: v.role_mappings.map((x, j) => (j === i ? { ...x, ...m } : x)) });
  const roleOptions = ROLES.map((r) => ({ value: r, label: t(`users:roles.${r}`) }));
  const protocolOptions = PROTOCOLS.map((p) => ({
    value: p,
    label: t(`settings:sso.protocols.${p}`),
  }));
  const setProtocol = (protocol: Protocol) =>
    setV({
      ...v,
      protocol,
      default_role: protocol !== "oidc" && v.default_role === "" ? "member" : v.default_role,
    });

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("settings:sso.title")}</CardTitle>
        <CardDescription>{t("settings:sso.description")}</CardDescription>
      </CardHeader>
      <CardContent>
        <FieldGroup>
          <div className="flex flex-col gap-2 rounded-md bg-muted p-3 text-xs">
            {config ? null : (
              <p className="text-muted-foreground">{t("settings:sso.setupUrlHelp")}</p>
            )}
            {(
              [
                ["callback", callbackUrl],
                ["login", loginUrl],
              ] as const
            ).map(([k, url]) => (
              <div key={k} className="flex items-center gap-2">
                <span className="w-24 shrink-0 text-muted-foreground">
                  {t(`settings:sso.${k}Url`)}
                </span>
                <code className="flex-1 truncate">{url}</code>
                <CopyButton value={url} label={t(`settings:sso.${k}Url`)} size="icon-sm" />
              </div>
            ))}
          </div>
          <Field orientation="horizontal">
            <Switch
              id="sso-enabled"
              checked={v.enabled}
              onCheckedChange={(enabled) => setV({ ...v, enabled })}
            />
            <FieldLabel htmlFor="sso-enabled">{t("settings:sso.enabled")}</FieldLabel>
          </Field>
          <Field className="w-56">
            <FieldLabel>{t("settings:sso.protocol")}</FieldLabel>
            <OptionSelect
              label={t("settings:sso.protocol")}
              value={v.protocol}
              options={protocolOptions}
              onChange={(p) => setProtocol(p as Protocol)}
            />
          </Field>
          {oidc ? (
            <Field data-invalid={issuer !== "" && !issuerValid}>
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor="sso-issuer">{t("settings:sso.issuer")}</FieldLabel>
                <HelpTip content={t("settings:sso.issuerHelp")} />
              </div>
              <Input
                id="sso-issuer"
                maxLength={512}
                className="font-mono"
                placeholder="https://login.example.com"
                value={issuer}
                onChange={(e) => setV({ ...v, issuer: e.target.value.trim() })}
              />
            </Field>
          ) : (
            <Alert>
              <AlertDescription>{t(`settings:sso.protocolHelp.${v.protocol}`)}</AlertDescription>
            </Alert>
          )}
          <div className="grid gap-3 sm:grid-cols-2">
            <Field>
              <FieldLabel htmlFor="sso-client">
                {t(`settings:sso.clientIdLabel.${v.protocol}`)}
              </FieldLabel>
              <Input
                id="sso-client"
                maxLength={256}
                className="font-mono"
                value={v.client_id}
                onChange={(e) => setV({ ...v, client_id: e.target.value })}
              />
            </Field>
            <Field data-invalid={identityChanged && (v.client_secret ?? "") === ""}>
              <FieldLabel htmlFor="sso-secret">
                {t(`settings:sso.clientSecretLabel.${v.protocol}`)}
              </FieldLabel>
              <Input
                id="sso-secret"
                type="password"
                maxLength={1024}
                autoComplete="off"
                aria-invalid={identityChanged && (v.client_secret ?? "") === ""}
                placeholder={
                  config && !identityChanged
                    ? t("settings:sso.keepSecret", { last4: config.client_secret_last4 })
                    : undefined
                }
                value={v.client_secret ?? ""}
                onChange={(e) => setV({ ...v, client_secret: e.target.value })}
              />
              {identityChanged && (v.client_secret ?? "") === "" ? (
                <FieldDescription>{t("settings:sso.secretRequiredOnChange")}</FieldDescription>
              ) : null}
            </Field>
          </div>
          {v.protocol === "feishu" || v.protocol === "dingtalk" ? (
            <Field>
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor="sso-org">{t("settings:sso.orgId")}</FieldLabel>
                <HelpTip content={t("settings:sso.orgIdHelp")} />
              </div>
              <Input
                id="sso-org"
                maxLength={128}
                className="font-mono"
                value={v.org_id ?? ""}
                onChange={(e) => setV({ ...v, org_id: e.target.value.trim() })}
              />
            </Field>
          ) : null}
          {v.protocol === "wecom" ? (
            <Field className="w-56" data-invalid={(v.agent_id ?? "") !== "" && !agentIdValid}>
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor="sso-agent">{t("settings:sso.agentId")}</FieldLabel>
                <HelpTip content={t("settings:sso.agentIdHelp")} />
              </div>
              <Input
                id="sso-agent"
                maxLength={16}
                className="font-mono"
                inputMode="numeric"
                aria-invalid={(v.agent_id ?? "") !== "" && !agentIdValid}
                value={v.agent_id ?? ""}
                onChange={(e) => setV({ ...v, agent_id: e.target.value.trim() })}
              />
            </Field>
          ) : null}
          {oidc ? (
            <FieldSet>
              <div className="flex items-center gap-1.5">
                <FieldLegend variant="label" className="mb-0">
                  {t("settings:sso.mappings")}
                </FieldLegend>
                <HelpTip content={t("settings:sso.mappingsHelp")} />
              </div>
              <div className="flex flex-col gap-2">
                <Field className="w-56">
                  <FieldLabel htmlFor="sso-claim">{t("settings:sso.groupsClaim")}</FieldLabel>
                  <Input
                    id="sso-claim"
                    maxLength={64}
                    className="font-mono"
                    value={v.groups_claim ?? ""}
                    onChange={(e) => setV({ ...v, groups_claim: e.target.value })}
                  />
                </Field>
                {v.role_mappings.map((m, i) => (
                  // oxlint-disable-next-line react/no-array-index-key -- 可编辑行没有稳定 ID。
                  <div key={i} className="flex items-center gap-2">
                    <Input
                      aria-label={t("settings:sso.group", { n: i + 1 })}
                      className="font-mono"
                      value={m.group}
                      onChange={(e) => setMapping(i, { group: e.target.value })}
                    />
                    <OptionSelect
                      className="w-40"
                      label={t("settings:sso.role", { n: i + 1 })}
                      value={m.role}
                      options={roleOptions}
                      onChange={(r) => setMapping(i, { role: r as Role })}
                    />
                    <Button
                      variant="ghost"
                      size="icon"
                      aria-label={t("settings:sso.removeMapping", { n: i + 1 })}
                      onClick={() =>
                        setV({ ...v, role_mappings: v.role_mappings.filter((_, j) => j !== i) })
                      }
                    >
                      <XIcon />
                    </Button>
                  </div>
                ))}
                <Button
                  variant="outline"
                  size="sm"
                  className="self-start"
                  onClick={() =>
                    setV({
                      ...v,
                      role_mappings: [...v.role_mappings, { group: "", role: "member" }],
                    })
                  }
                >
                  <PlusIcon data-icon="inline-start" />
                  {t("settings:sso.addMapping")}
                </Button>
              </div>
            </FieldSet>
          ) : null}
          <Field className="w-56">
            <div className="flex items-center gap-1.5">
              <FieldLabel>{t("settings:sso.defaultRole")}</FieldLabel>
              {oidc ? null : <HelpTip content={t("settings:sso.domesticRoleHelp")} />}
            </div>
            <OptionSelect
              label={t("settings:sso.defaultRole")}
              value={v.default_role || NONE}
              options={
                oidc
                  ? [{ value: NONE, label: t("settings:sso.reject") }, ...roleOptions]
                  : roleOptions
              }
              onChange={(r) =>
                setV({ ...v, default_role: (r === NONE ? "" : r) as Input_["default_role"] })
              }
            />
          </Field>
          {test ? (
            <Alert variant={test.ok ? "default" : "destructive"}>
              <AlertTitle>
                {test.ok ? t("settings:sso.testOk") : t("settings:sso.testFailed")}
              </AlertTitle>
              <AlertDescription className="font-mono">
                {test.ok ? test.authorization_endpoint : test.error}
              </AlertDescription>
            </Alert>
          ) : null}
        </FieldGroup>
      </CardContent>
      <CardFooter className="flex-wrap justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <Button
            variant="outline"
            disabled={!config || dirty || runTest.isPending}
            onClick={() => runTest.mutate()}
          >
            {runTest.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("settings:sso.test")}
          </Button>
          {config && dirty ? (
            <span className="text-xs text-muted-foreground">
              {t("settings:sso.saveBeforeTest")}
            </span>
          ) : null}
        </div>
        <Button disabled={!valid || save.isPending} onClick={() => save.mutate()}>
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </Card>
  );
}
