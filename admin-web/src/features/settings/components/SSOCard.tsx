import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { PlusIcon, XIcon } from "~/components/icons";
import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { AdvancedSection } from "~/components/AdvancedSection";
import { CopyButton } from "~/components/CopyButton";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "~/components/ui/card";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { getSessionEpoch } from "~/features/auth/session";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { settingsKeys, ssoQuery } from "~/features/settings/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Tenant = components["schemas"]["Tenant"];
type Mapping = components["schemas"]["RoleMapping"];
type Role = Mapping["role"];
type Protocol = components["schemas"]["SSOProtocol"];
type MappingRow = Mapping & { rowId: number };
type SSOFormState = Omit<components["schemas"]["SSOConfigInput"], "role_mappings"> & {
  protocol: Protocol;
  role_mappings: MappingRow[];
};

const ROLES: Role[] = ["member", "tenant_admin", "auditor"];
const PROTOCOLS: Protocol[] = ["oidc", "feishu", "dingtalk", "wecom"];
const NONE = "__none__";

type SSOCardProps = {
  tenant: Tenant;
  onDirtyChange?: (dirty: boolean) => void;
};
type SSOFormProps = {
  tenant: Tenant;
  config: components["schemas"]["SSOConfig"] | null;
  queryKey: readonly unknown[];
  onDirtyChange?: (dirty: boolean) => void;
};

export function SSOCard({ tenant, onDirtyChange }: SSOCardProps) {
  const key = settingsKeys.sso(tenant.slug);
  const query = useQuery(ssoQuery(tenant.slug));
  if (query.isPending) return <Skeleton className="h-64" />;
  if (query.isError) return <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />;
  return (
    <SSOForm
      key={JSON.stringify(query.data)}
      tenant={tenant}
      config={query.data}
      queryKey={key}
      onDirtyChange={onDirtyChange}
    />
  );
}

function initialSSOState(config: components["schemas"]["SSOConfig"] | null): SSOFormState {
  return {
    protocol: config?.protocol ?? "oidc",
    issuer: config?.protocol === "oidc" ? config.issuer : "",
    org_id: config?.org_id ?? "",
    agent_id: config?.agent_id ?? "",
    client_id: config?.client_id ?? "",
    client_secret: "",
    groups_claim: config?.groups_claim ?? "groups",
    role_mappings: (config?.role_mappings ?? []).map((m, idx) => ({ ...m, rowId: idx + 1 })),
    default_role: (config?.default_role ?? "member") as SSOFormState["default_role"],
    enabled: config?.enabled ?? false,
  };
}

function serializeForDirty(state: SSOFormState): string {
  return JSON.stringify({
    ...state,
    role_mappings: state.role_mappings.map(({ group, role }) => ({ group, role })),
  });
}

function SSOForm({ tenant, config, queryKey, onDirtyChange }: SSOFormProps) {
  const { t } = useTranslation(["settings", "common", "users"]);
  const baseline = initialSSOState(config);
  const [v, setV] = useState<SSOFormState>(baseline);
  const nextRowId = useRef(baseline.role_mappings.length + 1);
  const testDraftRev = useRef(0);
  const defaultRoleByProtocol = useRef<Partial<Record<Protocol, SSOFormState["default_role"]>>>({
    [baseline.protocol]: baseline.default_role,
  });
  const [test, setTest] = useState<components["schemas"]["SSOTestResult"] | null>(null);
  const [testError, setTestError] = useState<unknown>(null);
  const dirty = serializeForDirty(v) !== serializeForDirty(baseline);

  const invalidateTest = () => {
    testDraftRev.current += 1;
    setTest(null);
    setTestError(null);
  };

  const updateTestField = (patch: Partial<SSOFormState>) => {
    invalidateTest();
    setV((cur) => ({ ...cur, ...patch }));
  };

  useEffect(() => {
    onDirtyChange?.(dirty);
    return () => onDirtyChange?.(false);
  }, [dirty, onDirtyChange]);

  const origin = typeof window !== "undefined" ? window.location.origin : "";
  const callbackUrl = config?.callback_url ?? `${origin}/api/v1/auth/oidc/${tenant.slug}/callback`;
  const loginUrl = config?.login_url ?? `${origin}/api/v1/auth/oidc/${tenant.slug}/authorize`;
  const oidc = v.protocol === "oidc";
  const issuer = v.issuer ?? "";
  const issuerValid = /^https:\/\/\S+$/.test(issuer);
  const issuerInvalid = issuer !== "" && !issuerValid;
  const agentIdValid = /^\d{1,16}$/.test(v.agent_id ?? "");
  const agentIdInvalid = (v.agent_id ?? "") !== "" && !agentIdValid;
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

  const useDraftTest = !config || dirty;
  const canTestSaved = Boolean(config) && !dirty;
  const canTestDraft = oidc
    ? issuerValid
    : v.client_id.trim() !== "" &&
      (v.protocol !== "wecom" || agentIdValid) &&
      ((v.client_secret ?? "") !== "" ||
        (config !== null &&
          v.protocol === config.protocol &&
          v.client_id.trim() === config.client_id));
  const canTest = useDraftTest ? canTestDraft : canTestSaved;

  const save = useApiMutation({
    mutationFn: () =>
      api.tenants.putSSO({
        path: { tenant: tenant.slug },
        body: {
          protocol: v.protocol,
          client_id: v.client_id,
          groups_claim: v.groups_claim,
          default_role: v.default_role,
          enabled: v.enabled,
          issuer: oidc ? issuer : undefined,
          org_id: v.protocol === "feishu" || v.protocol === "dingtalk" ? v.org_id : undefined,
          agent_id: v.protocol === "wecom" ? v.agent_id : undefined,
          client_secret: v.client_secret || undefined,
          role_mappings: oidc
            ? v.role_mappings
                .filter((m) => m.group.trim() !== "")
                .map(({ group, role }) => ({ group, role }))
            : [],
        },
      }),
    invalidate: [queryKey],
    success: t("settings:saved"),
    onSuccess: () => {
      invalidateTest();
      setV((cur) => ({ ...cur, client_secret: "" }));
    },
  });

  const runTest = useApiMutation({
    mutationFn: async ({ rev, epoch }: { rev: number; epoch: number }) => {
      const res = !useDraftTest
        ? await api.tenants.testSSO({ path: { tenant: tenant.slug } })
        : await api.tenants.testSSODraft({
            path: { tenant: tenant.slug },
            body: {
              protocol: v.protocol,
              ...(oidc ? { issuer: issuer.trim() } : {}),
              ...(v.client_id.trim() ? { client_id: v.client_id.trim() } : {}),
              ...(v.protocol === "feishu" || v.protocol === "dingtalk"
                ? v.org_id?.trim()
                  ? { org_id: v.org_id.trim() }
                  : {}
                : {}),
              ...(v.protocol === "wecom" && v.agent_id?.trim()
                ? { agent_id: v.agent_id.trim() }
                : {}),
              ...(v.client_secret ? { client_secret: v.client_secret } : {}),
            },
          });
      return { rev, epoch, res };
    },
    toastError: false,
    onSuccess: ({ rev, epoch, res }) => {
      if (rev === testDraftRev.current && getSessionEpoch() === epoch) {
        setTestError(null);
        setTest(res);
      }
    },
  });

  const handleRunTest = () => {
    const rev = testDraftRev.current + 1;
    testDraftRev.current = rev;
    const epoch = getSessionEpoch();
    setTest(null);
    setTestError(null);
    runTest.mutate(
      { rev, epoch },
      {
        onError: (err) => {
          if (rev === testDraftRev.current && getSessionEpoch() === epoch) {
            setTestError(err);
          }
        },
      },
    );
  };

  const setMapping = (rowId: number, m: Partial<Mapping>) =>
    setV({
      ...v,
      role_mappings: v.role_mappings.map((x) => (x.rowId === rowId ? { ...x, ...m } : x)),
    });
  const roleOptions = ROLES.map((r) => ({ value: r, label: t(`users:roles.${r}`) }));
  const protocolOptions = PROTOCOLS.map((p) => ({
    value: p,
    label: t(`settings:sso.protocols.${p}`),
  }));
  const setProtocol = (protocol: Protocol) => {
    if (protocol === v.protocol) return;
    invalidateTest();
    defaultRoleByProtocol.current[v.protocol] = v.default_role;
    const matchesSaved = config !== null && config.protocol === protocol;
    const rememberedRole = defaultRoleByProtocol.current[protocol];
    const nextDefaultRole: SSOFormState["default_role"] =
      rememberedRole !== undefined
        ? protocol !== "oidc" && rememberedRole === ""
          ? "member"
          : rememberedRole
        : matchesSaved
          ? ((config.default_role ?? "") as SSOFormState["default_role"])
          : protocol !== "oidc" && v.default_role === ""
            ? "member"
            : v.default_role;
    setV((cur) => ({
      ...cur,
      protocol,
      issuer: protocol === "oidc" ? (matchesSaved ? config.issuer : "") : "",
      client_id: matchesSaved ? config.client_id : "",
      client_secret: "",
      org_id:
        protocol === "feishu" || protocol === "dingtalk"
          ? matchesSaved
            ? (config.org_id ?? "")
            : ""
          : "",
      agent_id: protocol === "wecom" ? (matchesSaved ? (config.agent_id ?? "") : "") : "",
      default_role: nextDefaultRole,
    }));
  };

  const hasNonDefaultMappings =
    v.role_mappings.length > 0 || (v.groups_claim ?? "groups") !== "groups";

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("settings:sso.title")}</CardTitle>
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
          <div className="grid gap-3 sm:grid-cols-2">
            <Field>
              <FieldLabel>{t("settings:sso.protocol")}</FieldLabel>
              <OptionSelect
                label={t("settings:sso.protocol")}
                value={v.protocol}
                options={protocolOptions}
                onChange={(p) => setProtocol(p as Protocol)}
              />
            </Field>
            <Field>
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
                onChange={(r) => {
                  const nextRole = (r === NONE ? "" : r) as SSOFormState["default_role"];
                  defaultRoleByProtocol.current[v.protocol] = nextRole;
                  setV({ ...v, default_role: nextRole });
                }}
              />
            </Field>
          </div>
          {oidc ? (
            <Field data-invalid={issuerInvalid || undefined}>
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor="sso-issuer">{t("settings:sso.issuer")}</FieldLabel>
                <HelpTip content={t("settings:sso.issuerHelp")} />
              </div>
              <Input
                id="sso-issuer"
                maxLength={512}
                className="font-mono"
                placeholder="https://login.example.com"
                aria-invalid={issuerInvalid || undefined}
                value={issuer}
                onChange={(e) => updateTestField({ issuer: e.target.value.trim() })}
              />
              {issuerInvalid ? <FieldError>{t("settings:sso.issuerInvalid")}</FieldError> : null}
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
                onChange={(e) => updateTestField({ client_id: e.target.value })}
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
                onChange={(e) => updateTestField({ client_secret: e.target.value })}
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
                onChange={(e) => updateTestField({ org_id: e.target.value.trim() })}
              />
            </Field>
          ) : null}
          {v.protocol === "wecom" ? (
            <div className="grid gap-3 sm:grid-cols-2">
              <Field data-invalid={agentIdInvalid || undefined}>
                <div className="flex items-center gap-1.5">
                  <FieldLabel htmlFor="sso-agent">{t("settings:sso.agentId")}</FieldLabel>
                  <HelpTip content={t("settings:sso.agentIdHelp")} />
                </div>
                <Input
                  id="sso-agent"
                  maxLength={16}
                  className="font-mono"
                  inputMode="numeric"
                  aria-invalid={agentIdInvalid || undefined}
                  value={v.agent_id ?? ""}
                  onChange={(e) => updateTestField({ agent_id: e.target.value.trim() })}
                />
                {agentIdInvalid ? (
                  <FieldError>{t("settings:sso.agentIdInvalid")}</FieldError>
                ) : null}
              </Field>
            </div>
          ) : null}
          {oidc ? (
            <AdvancedSection
              title={t("settings:sso.mappings")}
              description={t("settings:sso.mappingsHelp")}
              badge={v.role_mappings.length > 0 ? String(v.role_mappings.length) : undefined}
              defaultOpen={hasNonDefaultMappings}
              testId="sso-role-mappings-section"
            >
              <div className="flex flex-col gap-2">
                <div className="grid gap-3 sm:grid-cols-2">
                  <Field>
                    <FieldLabel htmlFor="sso-claim">{t("settings:sso.groupsClaim")}</FieldLabel>
                    <Input
                      id="sso-claim"
                      maxLength={64}
                      className="font-mono"
                      value={v.groups_claim ?? ""}
                      onChange={(e) => setV({ ...v, groups_claim: e.target.value })}
                    />
                  </Field>
                </div>
                {v.role_mappings.map((m, i) => (
                  <div key={m.rowId} className="flex items-center gap-2">
                    <Input
                      aria-label={t("settings:sso.group", { n: i + 1 })}
                      placeholder={t("settings:sso.groupPlaceholder")}
                      className="font-mono"
                      value={m.group}
                      onChange={(e) => setMapping(m.rowId, { group: e.target.value })}
                    />
                    <OptionSelect
                      className="w-40"
                      label={t("settings:sso.role", { n: i + 1 })}
                      value={m.role}
                      options={roleOptions}
                      onChange={(r) => setMapping(m.rowId, { role: r as Role })}
                    />
                    <Button
                      variant="ghost"
                      size="icon"
                      aria-label={t("settings:sso.removeMapping", { n: i + 1 })}
                      onClick={() =>
                        setV({
                          ...v,
                          role_mappings: v.role_mappings.filter((x) => x.rowId !== m.rowId),
                        })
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
                  onClick={() => {
                    const rowId = nextRowId.current;
                    nextRowId.current += 1;
                    setV({
                      ...v,
                      role_mappings: [...v.role_mappings, { rowId, group: "", role: "member" }],
                    });
                  }}
                >
                  <PlusIcon data-icon="inline-start" />
                  {t("settings:sso.addMapping")}
                </Button>
              </div>
            </AdvancedSection>
          ) : null}
          {testError ? <ErrorAlert error={testError} /> : null}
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
            disabled={!canTest || runTest.isPending}
            onClick={handleRunTest}
          >
            {runTest.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("settings:sso.test")}
          </Button>
          {useDraftTest && canTest ? (
            <span className="text-xs text-muted-foreground">{t("settings:sso.testDraftHint")}</span>
          ) : null}
        </div>
        <Button disabled={!dirty || !valid || save.isPending} onClick={() => save.mutate()}>
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </Card>
  );
}
