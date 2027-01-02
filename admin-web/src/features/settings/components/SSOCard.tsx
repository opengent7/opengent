import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { PlusIcon, XIcon } from "~/components/icons";
import { memo, useEffect, useRef, useState } from "react";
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
import { useRowWindow } from "~/hooks/useRowWindow";

type Tenant = components["schemas"]["Tenant"];
type SSOConfig = components["schemas"]["SSOConfig"];
type Mapping = components["schemas"]["RoleMapping"];
type Role = Mapping["role"];
type Protocol = components["schemas"]["SSOProtocol"];
type MappingRow = Mapping & { rowId: number };
type SSOCredState = {
  protocol: Protocol;
  issuer: string;
  org_id: string;
  agent_id: string;
  client_id: string;
  client_secret: string;
  default_role: components["schemas"]["SSOConfigInput"]["default_role"];
  enabled: boolean;
};

const ROLES: Role[] = ["member", "tenant_admin", "auditor"];
const PROTOCOLS: Protocol[] = ["oidc", "feishu", "dingtalk", "wecom"];
const NONE = "__none__";
const ROLE_MAPPING_ROW_HEIGHT = 44;
const ROLE_MAPPING_VIEWPORT_HEIGHT = 400;
const ROLE_MAPPING_VIRTUAL_THRESHOLD = 30;

type SSOCardProps = {
  tenant: Tenant;
  onDirtyChange?: (dirty: boolean) => void;
};
type SSOFormProps = {
  tenant: Tenant;
  config: SSOConfig | null;
  queryKey: readonly unknown[];
  onDirtyChange?: (dirty: boolean) => void;
};

function roleMappingsEqual(a: readonly Mapping[], b: readonly Mapping[]): boolean {
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) {
    if (a[i]!.group !== b[i]!.group || a[i]!.role !== b[i]!.role) return false;
  }
  return true;
}

function ssoConfigEqual(a: SSOConfig | null, b: SSOConfig | null): boolean {
  if (a === b) return true;
  if (!a || !b) return false;
  return (
    a.protocol === b.protocol &&
    a.issuer === b.issuer &&
    (a.org_id ?? "") === (b.org_id ?? "") &&
    (a.agent_id ?? "") === (b.agent_id ?? "") &&
    a.client_id === b.client_id &&
    (a.client_secret_last4 ?? "") === (b.client_secret_last4 ?? "") &&
    (a.groups_claim ?? "groups") === (b.groups_claim ?? "groups") &&
    (a.default_role ?? "member") === (b.default_role ?? "member") &&
    a.enabled === b.enabled &&
    (a.callback_url ?? "") === (b.callback_url ?? "") &&
    (a.login_url ?? "") === (b.login_url ?? "") &&
    roleMappingsEqual(a.role_mappings ?? [], b.role_mappings ?? [])
  );
}

function initialCredState(config: SSOConfig | null): SSOCredState {
  return {
    protocol: config?.protocol ?? "oidc",
    issuer: config?.protocol === "oidc" ? config.issuer : "",
    org_id: config?.org_id ?? "",
    agent_id: config?.agent_id ?? "",
    client_id: config?.client_id ?? "",
    client_secret: "",
    default_role: (config?.default_role ?? "member") as SSOCredState["default_role"],
    enabled: config?.enabled ?? false,
  };
}

function initialMappingRows(config: SSOConfig | null): MappingRow[] {
  return (config?.role_mappings ?? []).map((m, idx) => ({ ...m, rowId: idx + 1 }));
}

function credEquals(a: SSOCredState, b: SSOCredState): boolean {
  return (
    a.protocol === b.protocol &&
    a.issuer === b.issuer &&
    a.org_id === b.org_id &&
    a.agent_id === b.agent_id &&
    a.client_id === b.client_id &&
    a.client_secret === b.client_secret &&
    a.default_role === b.default_role &&
    a.enabled === b.enabled
  );
}

export function SSOCard({ tenant, onDirtyChange }: SSOCardProps) {
  const key = settingsKeys.sso(tenant.slug);
  const query = useQuery(ssoQuery(tenant.slug));
  if (query.isPending) return <Skeleton className="h-64" />;
  if (query.isError) return <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />;
  return (
    <SSOForm
      key={tenant.slug}
      tenant={tenant}
      config={query.data}
      queryKey={key}
      onDirtyChange={onDirtyChange}
    />
  );
}

type RoleOption = { value: Role; label: string };

type SSORoleMappingRowProps = {
  row: MappingRow;
  index: number;
  roleOptions: RoleOption[];
  virtualized: boolean;
  onUpdate: (rowId: number, patch: Partial<Mapping>) => void;
  onRemove: (rowId: number) => void;
};

const SSORoleMappingRow = memo(function SSORoleMappingRow({
  row,
  index,
  roleOptions,
  virtualized,
  onUpdate,
  onRemove,
}: SSORoleMappingRowProps) {
  const { t } = useTranslation("settings");
  return (
    <div
      className="flex items-center gap-2"
      style={virtualized ? { height: ROLE_MAPPING_ROW_HEIGHT } : undefined}
    >
      <Input
        aria-label={t("sso.group", { n: index + 1 })}
        placeholder={t("sso.groupPlaceholder")}
        className="font-mono"
        value={row.group}
        onChange={(e) => onUpdate(row.rowId, { group: e.target.value })}
      />
      <OptionSelect
        className="w-40"
        label={t("sso.role", { n: index + 1 })}
        value={row.role}
        options={roleOptions}
        onChange={(r) => onUpdate(row.rowId, { role: r as Role })}
      />
      <Button
        variant="ghost"
        size="icon"
        aria-label={t("sso.removeMapping", { n: index + 1 })}
        onClick={() => onRemove(row.rowId)}
      >
        <XIcon />
      </Button>
    </div>
  );
});

type SSORoleMappingsSectionProps = {
  groupsClaim: string;
  roleMappings: MappingRow[];
  defaultOpen: boolean;
  onChangeGroupsClaim: (next: string) => void;
  onUpdateMapping: (rowId: number, patch: Partial<Mapping>) => void;
  onRemoveMapping: (rowId: number) => void;
  onAddMapping: () => void;
};

const SSORoleMappingsSection = memo(function SSORoleMappingsSection({
  groupsClaim,
  roleMappings,
  defaultOpen,
  onChangeGroupsClaim,
  onUpdateMapping,
  onRemoveMapping,
  onAddMapping,
}: SSORoleMappingsSectionProps) {
  const { t } = useTranslation(["settings", "users"]);
  const roleOptions: RoleOption[] = ROLES.map((r) => ({ value: r, label: t(`users:roles.${r}`) }));
  const {
    range: mappingRange,
    ref: mappingsScroller,
    enabled: virtualizeMappings,
    scrollToRow,
  } = useRowWindow<HTMLDivElement>(
    roleMappings.length,
    ROLE_MAPPING_ROW_HEIGHT,
    ROLE_MAPPING_VIEWPORT_HEIGHT,
    ROLE_MAPPING_VIRTUAL_THRESHOLD,
  );
  const visibleMappings = roleMappings.slice(mappingRange.startIndex, mappingRange.endIndex);

  return (
    <AdvancedSection
      title={t("settings:sso.mappings")}
      description={t("settings:sso.mappingsHelp")}
      badge={roleMappings.length > 0 ? String(roleMappings.length) : undefined}
      defaultOpen={defaultOpen}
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
              value={groupsClaim}
              onChange={(e) => onChangeGroupsClaim(e.target.value)}
            />
          </Field>
        </div>
        {roleMappings.length > 0 ? (
          <div
            ref={mappingsScroller}
            className={
              virtualizeMappings ? "max-h-[400px] overflow-y-auto pr-1" : "flex flex-col gap-2"
            }
          >
            {mappingRange.topSpacer > 0 ? (
              <div aria-hidden="true" style={{ height: mappingRange.topSpacer }} />
            ) : null}
            {visibleMappings.map((m, offset) => (
              <SSORoleMappingRow
                key={m.rowId}
                row={m}
                index={mappingRange.startIndex + offset}
                roleOptions={roleOptions}
                virtualized={virtualizeMappings}
                onUpdate={onUpdateMapping}
                onRemove={onRemoveMapping}
              />
            ))}
            {mappingRange.bottomSpacer > 0 ? (
              <div aria-hidden="true" style={{ height: mappingRange.bottomSpacer }} />
            ) : null}
          </div>
        ) : null}
        <Button
          variant="outline"
          size="sm"
          className="self-start"
          onClick={() => {
            const targetIndex = roleMappings.length;
            onAddMapping();
            if (targetIndex + 1 > ROLE_MAPPING_VIRTUAL_THRESHOLD) {
              requestAnimationFrame(() => scrollToRow(targetIndex));
            }
          }}
        >
          <PlusIcon data-icon="inline-start" />
          {t("settings:sso.addMapping")}
        </Button>
      </div>
    </AdvancedSection>
  );
});

function SSOForm({ tenant, config, queryKey, onDirtyChange }: SSOFormProps) {
  const { t } = useTranslation(["settings", "common", "users"]);
  const [syncedConfig, setSyncedConfig] = useState<SSOConfig | null>(config);
  const [baselineCred, setBaselineCred] = useState<SSOCredState>(() => initialCredState(config));
  const [baselineGroupsClaim, setBaselineGroupsClaim] = useState<string>(
    () => config?.groups_claim ?? "groups",
  );
  const [baselineMappings, setBaselineMappings] = useState<readonly Mapping[]>(
    () => config?.role_mappings ?? [],
  );
  const [cred, setCred] = useState<SSOCredState>(baselineCred);
  const [groupsClaim, setGroupsClaim] = useState<string>(baselineGroupsClaim);
  const [roleMappings, setRoleMappings] = useState<MappingRow[]>(() => initialMappingRows(config));
  const nextRowId = useRef(roleMappings.length + 1);
  const testDraftRev = useRef(0);
  const testAbortRef = useRef<AbortController | null>(null);
  const [activeTestRev, setActiveTestRev] = useState<number | null>(null);
  const defaultRoleByProtocol = useRef<Partial<Record<Protocol, SSOCredState["default_role"]>>>({
    [baselineCred.protocol]: baselineCred.default_role,
  });
  const [test, setTest] = useState<components["schemas"]["SSOTestResult"] | null>(null);
  const [testError, setTestError] = useState<unknown>(null);

  if (config !== syncedConfig && !ssoConfigEqual(syncedConfig, config)) {
    const nextCred = initialCredState(config);
    const nextGroups = config?.groups_claim ?? "groups";
    const nextMappings = initialMappingRows(config);
    setSyncedConfig(config);
    setBaselineCred(nextCred);
    setBaselineGroupsClaim(nextGroups);
    setBaselineMappings(config?.role_mappings ?? []);
    setCred(nextCred);
    setGroupsClaim(nextGroups);
    setRoleMappings(nextMappings);
    setTest(null);
    setTestError(null);
    setActiveTestRev(null);
  }

  const abortTest = () => {
    testAbortRef.current?.abort();
    testAbortRef.current = null;
  };

  const syncedConfigRef = useRef(syncedConfig);

  useEffect(() => {
    if (syncedConfigRef.current === syncedConfig) return;
    syncedConfigRef.current = syncedConfig;
    testAbortRef.current?.abort();
    testAbortRef.current = null;
    testDraftRev.current += 1;
  }, [syncedConfig]);

  useEffect(() => {
    return () => {
      testAbortRef.current?.abort();
      testAbortRef.current = null;
    };
  }, []);

  const dirty =
    !credEquals(cred, baselineCred) ||
    groupsClaim !== baselineGroupsClaim ||
    !roleMappingsEqual(roleMappings, baselineMappings);

  const invalidateTest = () => {
    abortTest();
    testDraftRev.current += 1;
    setActiveTestRev(null);
    setTest(null);
    setTestError(null);
  };

  const updateTestField = (patch: Partial<SSOCredState>) => {
    invalidateTest();
    setCred((cur) => ({ ...cur, ...patch }));
  };

  useEffect(() => {
    onDirtyChange?.(dirty);
    return () => onDirtyChange?.(false);
  }, [dirty, onDirtyChange]);

  const origin = typeof window !== "undefined" ? window.location.origin : "";
  const callbackUrl = config?.callback_url ?? `${origin}/api/v1/auth/oidc/${tenant.slug}/callback`;
  const loginUrl = config?.login_url ?? `${origin}/api/v1/auth/oidc/${tenant.slug}/authorize`;
  const oidc = cred.protocol === "oidc";
  const issuer = cred.issuer;
  const issuerValid = /^https:\/\/\S+$/.test(issuer);
  const issuerInvalid = issuer !== "" && !issuerValid;
  const agentIdValid = /^\d{1,16}$/.test(cred.agent_id);
  const agentIdInvalid = cred.agent_id !== "" && !agentIdValid;
  const protocolValid = oidc
    ? issuerValid
    : cred.default_role !== "" && (cred.protocol !== "wecom" || agentIdValid);
  const identityChanged =
    config !== null &&
    (cred.protocol !== config.protocol ||
      (oidc
        ? issuer.trim().replace(/\/+$/, "") !== config.issuer.trim().replace(/\/+$/, "")
        : cred.client_id.trim() !== config.client_id));
  const secretRequired = config === null || identityChanged;
  const valid =
    protocolValid && cred.client_id.trim() !== "" && (!secretRequired || cred.client_secret !== "");

  const useDraftTest = !config || dirty;
  const canTestSaved = Boolean(config) && !dirty;
  const canTestDraft = oidc
    ? issuerValid
    : cred.client_id.trim() !== "" &&
      (cred.protocol !== "wecom" || agentIdValid) &&
      (cred.client_secret !== "" ||
        (config !== null &&
          cred.protocol === config.protocol &&
          cred.client_id.trim() === config.client_id));
  const canTest = useDraftTest ? canTestDraft : canTestSaved;
  const isTesting = activeTestRev !== null;

  const save = useApiMutation({
    mutationFn: () =>
      api.tenants.putSSO({
        path: { tenant: tenant.slug },
        body: {
          protocol: cred.protocol,
          client_id: cred.client_id,
          groups_claim: groupsClaim,
          default_role: cred.default_role,
          enabled: cred.enabled,
          issuer: oidc ? issuer : undefined,
          org_id:
            cred.protocol === "feishu" || cred.protocol === "dingtalk" ? cred.org_id : undefined,
          agent_id: cred.protocol === "wecom" ? cred.agent_id : undefined,
          client_secret: cred.client_secret || undefined,
          role_mappings: oidc
            ? roleMappings
                .filter((m) => m.group.trim() !== "")
                .map(({ group, role }) => ({ group, role }))
            : [],
        },
      }),
    invalidate: [queryKey],
    success: t("settings:saved"),
    onSuccess: () => {
      invalidateTest();
      setCred((cur) => ({ ...cur, client_secret: "" }));
    },
  });

  const runTest = useApiMutation({
    mutationFn: async ({
      rev,
      epoch,
      signal,
    }: {
      rev: number;
      epoch: number;
      signal: AbortSignal;
    }) => {
      const res = !useDraftTest
        ? await api.tenants.testSSO({ path: { tenant: tenant.slug }, signal })
        : await api.tenants.testSSODraft({
            path: { tenant: tenant.slug },
            body: {
              protocol: cred.protocol,
              ...(oidc ? { issuer: issuer.trim() } : {}),
              ...(cred.client_id.trim() ? { client_id: cred.client_id.trim() } : {}),
              ...(cred.protocol === "feishu" || cred.protocol === "dingtalk"
                ? cred.org_id.trim()
                  ? { org_id: cred.org_id.trim() }
                  : {}
                : {}),
              ...(cred.protocol === "wecom" && cred.agent_id.trim()
                ? { agent_id: cred.agent_id.trim() }
                : {}),
              ...(cred.client_secret ? { client_secret: cred.client_secret } : {}),
            },
            signal,
          });
      return { rev, epoch, signal, res };
    },
    toastError: false,
    onSuccess: ({ rev, epoch, signal, res }) => {
      if (!signal.aborted && rev === testDraftRev.current && getSessionEpoch() === epoch) {
        setActiveTestRev(null);
        setTestError(null);
        setTest(res);
      }
    },
  });

  const handleRunTest = () => {
    abortTest();
    const controller = new AbortController();
    testAbortRef.current = controller;
    const rev = testDraftRev.current + 1;
    testDraftRev.current = rev;
    const epoch = getSessionEpoch();
    setActiveTestRev(rev);
    setTest(null);
    setTestError(null);
    runTest.mutate(
      { rev, epoch, signal: controller.signal },
      {
        onError: (err) => {
          if (
            !controller.signal.aborted &&
            rev === testDraftRev.current &&
            getSessionEpoch() === epoch
          ) {
            setActiveTestRev(null);
            setTestError(err);
          }
        },
      },
    );
  };

  const handleChangeGroupsClaim = (next: string) => {
    invalidateTest();
    setGroupsClaim(next);
  };

  const handleUpdateMapping = (rowId: number, patch: Partial<Mapping>) => {
    invalidateTest();
    setRoleMappings((prev) => prev.map((x) => (x.rowId === rowId ? { ...x, ...patch } : x)));
  };

  const handleRemoveMapping = (rowId: number) => {
    invalidateTest();
    setRoleMappings((prev) => prev.filter((x) => x.rowId !== rowId));
  };

  const handleAddMapping = () => {
    invalidateTest();
    setRoleMappings((prev) => {
      let maxId = nextRowId.current - 1;
      for (const row of prev) {
        if (row.rowId > maxId) maxId = row.rowId;
      }
      const rowId = maxId + 1;
      nextRowId.current = rowId + 1;
      return [...prev, { rowId, group: "", role: "member" }];
    });
  };

  const handleSave = () => {
    invalidateTest();
    save.mutate();
  };

  const roleOptions = ROLES.map((r) => ({ value: r, label: t(`users:roles.${r}`) }));
  const protocolOptions = PROTOCOLS.map((p) => ({
    value: p,
    label: t(`settings:sso.protocols.${p}`),
  }));
  const setProtocol = (protocol: Protocol) => {
    if (protocol === cred.protocol) return;
    invalidateTest();
    defaultRoleByProtocol.current[cred.protocol] = cred.default_role;
    const matchesSaved = config !== null && config.protocol === protocol;
    const rememberedRole = defaultRoleByProtocol.current[protocol];
    const nextDefaultRole: SSOCredState["default_role"] =
      rememberedRole !== undefined
        ? protocol !== "oidc" && rememberedRole === ""
          ? "member"
          : rememberedRole
        : matchesSaved
          ? ((config.default_role ?? "") as SSOCredState["default_role"])
          : protocol !== "oidc" && cred.default_role === ""
            ? "member"
            : cred.default_role;
    setCred((cur) => ({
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
    (config?.role_mappings?.length ?? 0) > 0 || (config?.groups_claim ?? "groups") !== "groups";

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
              checked={cred.enabled}
              onCheckedChange={(enabled) => {
                invalidateTest();
                setCred((cur) => ({ ...cur, enabled }));
              }}
            />
            <FieldLabel htmlFor="sso-enabled">{t("settings:sso.enabled")}</FieldLabel>
          </Field>
          <div className="grid gap-3 sm:grid-cols-2">
            <Field>
              <FieldLabel>{t("settings:sso.protocol")}</FieldLabel>
              <OptionSelect
                label={t("settings:sso.protocol")}
                value={cred.protocol}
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
                value={cred.default_role || NONE}
                options={
                  oidc
                    ? [{ value: NONE, label: t("settings:sso.reject") }, ...roleOptions]
                    : roleOptions
                }
                onChange={(r) => {
                  const nextRole = (r === NONE ? "" : r) as SSOCredState["default_role"];
                  defaultRoleByProtocol.current[cred.protocol] = nextRole;
                  invalidateTest();
                  setCred((cur) => ({ ...cur, default_role: nextRole }));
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
              <AlertDescription>{t(`settings:sso.protocolHelp.${cred.protocol}`)}</AlertDescription>
            </Alert>
          )}
          <div className="grid gap-3 sm:grid-cols-2">
            <Field>
              <FieldLabel htmlFor="sso-client">
                {t(`settings:sso.clientIdLabel.${cred.protocol}`)}
              </FieldLabel>
              <Input
                id="sso-client"
                maxLength={256}
                className="font-mono"
                value={cred.client_id}
                onChange={(e) => updateTestField({ client_id: e.target.value })}
              />
            </Field>
            <Field data-invalid={identityChanged && cred.client_secret === ""}>
              <FieldLabel htmlFor="sso-secret">
                {t(`settings:sso.clientSecretLabel.${cred.protocol}`)}
              </FieldLabel>
              <Input
                id="sso-secret"
                type="password"
                maxLength={1024}
                autoComplete="off"
                aria-invalid={identityChanged && cred.client_secret === ""}
                placeholder={
                  config && !identityChanged
                    ? t("settings:sso.keepSecret", { last4: config.client_secret_last4 })
                    : undefined
                }
                value={cred.client_secret}
                onChange={(e) => updateTestField({ client_secret: e.target.value })}
              />
              {identityChanged && cred.client_secret === "" ? (
                <FieldDescription>{t("settings:sso.secretRequiredOnChange")}</FieldDescription>
              ) : null}
            </Field>
          </div>
          {cred.protocol === "feishu" || cred.protocol === "dingtalk" ? (
            <Field>
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor="sso-org">{t("settings:sso.orgId")}</FieldLabel>
                <HelpTip content={t("settings:sso.orgIdHelp")} />
              </div>
              <Input
                id="sso-org"
                maxLength={128}
                className="font-mono"
                value={cred.org_id}
                onChange={(e) => updateTestField({ org_id: e.target.value.trim() })}
              />
            </Field>
          ) : null}
          {cred.protocol === "wecom" ? (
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
                  value={cred.agent_id}
                  onChange={(e) => updateTestField({ agent_id: e.target.value.trim() })}
                />
                {agentIdInvalid ? (
                  <FieldError>{t("settings:sso.agentIdInvalid")}</FieldError>
                ) : null}
              </Field>
            </div>
          ) : null}
          {oidc ? (
            <SSORoleMappingsSection
              groupsClaim={groupsClaim}
              roleMappings={roleMappings}
              defaultOpen={hasNonDefaultMappings}
              onChangeGroupsClaim={handleChangeGroupsClaim}
              onUpdateMapping={handleUpdateMapping}
              onRemoveMapping={handleRemoveMapping}
              onAddMapping={handleAddMapping}
            />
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
          <Button variant="outline" disabled={!canTest || isTesting} onClick={handleRunTest}>
            {isTesting ? <Spinner data-icon="inline-start" /> : null}
            {t("settings:sso.test")}
          </Button>
          {useDraftTest && canTest ? (
            <span className="text-xs text-muted-foreground">{t("settings:sso.testDraftHint")}</span>
          ) : null}
        </div>
        <Button disabled={!dirty || !valid || save.isPending} onClick={handleSave}>
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </Card>
  );
}
