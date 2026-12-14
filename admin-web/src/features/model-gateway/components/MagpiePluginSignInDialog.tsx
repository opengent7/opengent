import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ExternalLinkIcon, KeyRoundIcon, ShieldCheckIcon } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { CopyButton } from "~/components/CopyButton";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Input } from "~/components/ui/input";
import { Label } from "~/components/ui/label";
import { Spinner } from "~/components/ui/spinner";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  allGatewayProvidersQuery,
  modelGatewayKeys,
  type ProviderPlugin,
  type ProviderPluginOAuthStart,
} from "~/features/model-gateway/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { safeHttpsUrl } from "~/lib/safeUrl";

type MagpiePluginSignInDialogProps = {
  tenant: string;
  plugin: ProviderPlugin | null;
  onClose: () => void;
};

export function MagpiePluginSignInDialog({
  tenant,
  plugin,
  onClose,
}: MagpiePluginSignInDialogProps) {
  const [busy, setBusy] = useState(false);
  return (
    <Dialog
      open={plugin !== null}
      onOpenChange={(open) => {
        if (!open && !busy) onClose();
      }}
    >
      {plugin ? (
        <SignInBody
          key={plugin.id}
          tenant={tenant}
          plugin={plugin}
          busy={busy}
          onClose={onClose}
          onBusyChange={setBusy}
        />
      ) : null}
    </Dialog>
  );
}

function SignInBody({
  tenant,
  plugin,
  busy,
  onClose,
  onBusyChange,
}: {
  tenant: string;
  plugin: ProviderPlugin;
  busy: boolean;
  onClose: () => void;
  onBusyChange: (busy: boolean) => void;
}) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const providersQuery = useQuery(allGatewayProvidersQuery(tenant));
  const matchingProviders = (providersQuery.data ?? []).filter(
    (p) => p.upstream_provider === "magpie_plugin" && p.upstream_config?.plugin_id === plugin.id,
  );

  // Keep SignInForm mounted whenever providers data is already loaded or an OAuth/API-key mutation is
  // in flight so background provider-list refetch errors never unmount the form or re-enable Escape/Cancel.
  if (!busy && matchingProviders.length === 0) {
    return (
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <KeyRoundIcon className="size-4" />
            {t("modelGateway:magpiePlugins.signIn.title", {
              name: plugin.display_name || plugin.provider_id || plugin.spec,
            })}
          </DialogTitle>
          <DialogDescription>
            {t("modelGateway:magpiePlugins.signIn.description")}
          </DialogDescription>
        </DialogHeader>
        <div className="flex flex-col gap-4 py-1">
          {providersQuery.isPending && !providersQuery.data ? (
            <div className="flex items-center justify-center py-6">
              <Spinner />
            </div>
          ) : providersQuery.isError && !providersQuery.data ? (
            <ErrorAlert
              error={providersQuery.error}
              onRetry={() => void providersQuery.refetch()}
            />
          ) : (
            <Alert>
              <AlertDescription>
                {t("modelGateway:magpiePlugins.signIn.noProvider")}
              </AlertDescription>
            </Alert>
          )}
        </div>
        <DialogFooter>
          <Button type="button" variant="outline" onClick={onClose}>
            {t("common:actions.cancel")}
          </Button>
        </DialogFooter>
      </DialogContent>
    );
  }

  return (
    <SignInForm
      tenant={tenant}
      plugin={plugin}
      matchingProviders={matchingProviders}
      initialProviderId={matchingProviders[0]?.id ?? ""}
      onClose={onClose}
      onBusyChange={onBusyChange}
    />
  );
}

function SignInForm({
  tenant,
  plugin,
  matchingProviders,
  initialProviderId,
  onClose,
  onBusyChange,
}: {
  tenant: string;
  plugin: ProviderPlugin;
  matchingProviders: Array<{ id: string; name: string }>;
  initialProviderId: string;
  onClose: () => void;
  onBusyChange: (busy: boolean) => void;
}) {
  const { t, i18n } = useTranslation(["modelGateway", "common"]);
  const queryClient = useQueryClient();
  // Pin the default provider on mount so live background provider list refetches/reorders
  // never silently switch the active OAuth or API-key target provider.
  const [selectedProviderId, setSelectedProviderId] = useState<string>(initialProviderId);
  const [oauthState, setOAuthState] = useState<{
    session: ProviderPluginOAuthStart;
    providerId: string;
  } | null>(null);
  const oauthSession = oauthState?.session ?? null;
  const providerId = oauthState?.providerId || selectedProviderId;

  const methods =
    plugin.auth_methods.length > 0
      ? plugin.auth_methods
      : [{ type: "api" as const, label: "API Key" }];
  const [methodIdx, setMethodIdx] = useState(0);
  const activeMethod = methods[methodIdx] ?? methods[0]!;

  const [inputs, setInputs] = useState<Record<string, string>>({});
  const [apiKey, setApiKey] = useState("");
  const [accountLabel, setAccountLabel] = useState("");
  const [oauthCode, setOAuthCode] = useState("");
  const requestSeqRef = useRef(0);
  const mountedRef = useRef(true);
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      requestSeqRef.current += 1;
    };
  }, []);

  const methodLabel = (m: (typeof methods)[number]) => {
    const lang = i18n.language;
    const base = lang.split("-")[0] ?? lang;
    return m.labels?.[lang] ?? m.labels?.[base] ?? m.label;
  };

  // Merge visible select-prompt defaults so unchanged dropdowns are still submitted to the plugin.
  const resolvedInputs: Record<string, string> = {};
  for (const pr of activeMethod.prompts ?? []) {
    if (pr.type === "select" && pr.options && pr.options.length > 0) {
      resolvedInputs[pr.key] = inputs[pr.key] ?? pr.options[0]!;
    } else if (inputs[pr.key] !== undefined) {
      resolvedInputs[pr.key] = inputs[pr.key]!;
    }
  }
  for (const [k, v] of Object.entries(inputs)) {
    if (!(k in resolvedInputs)) resolvedInputs[k] = v;
  }

  const startOAuth = useApiMutation({
    mutationFn: (vars: {
      seq: number;
      targetProviderId: string;
      methodIndex: number;
      inputs: Record<string, string>;
    }) =>
      api.modelGatewayPlugins.startModelGatewayProviderPluginOAuth({
        path: { plugin: plugin.id },
        headers: { "X-OpenGent-Tenant": tenant },
        body: {
          method_index: vars.methodIndex,
          ...(Object.keys(vars.inputs).length > 0 ? { inputs: vars.inputs } : {}),
        },
      }),
    onSuccess: (res, vars) => {
      if (!mountedRef.current || vars.seq !== requestSeqRef.current) return;
      setSelectedProviderId(vars.targetProviderId);
      setOAuthState({ session: res, providerId: vars.targetProviderId });
      setOAuthCode("");
    },
    toastError: false,
  });

  const finishOAuth = useApiMutation({
    mutationFn: (vars: {
      seq: number;
      targetProviderId: string;
      sessionId: string;
      code: string;
      label: string;
    }) =>
      api.modelGatewayPlugins.finishModelGatewayProviderPluginOAuth({
        path: { plugin: plugin.id },
        headers: { "X-OpenGent-Tenant": tenant },
        body: {
          provider_id: vars.targetProviderId,
          session_id: vars.sessionId,
          code: vars.code || undefined,
          account_label: vars.label || undefined,
        },
      }),
    invalidate: [
      modelGatewayKeys.providers(tenant),
      modelGatewayKeys.routeGroups(tenant),
      modelGatewayKeys.globalHealth(tenant),
    ],
    success: (acc) => t("modelGateway:magpiePlugins.signIn.saved", { label: acc.account_label }),
    onSuccess: async (_acc, vars) => {
      await queryClient.invalidateQueries({
        queryKey: modelGatewayKeys.accounts(tenant, vars.targetProviderId),
      });
      if (!mountedRef.current || vars.seq !== requestSeqRef.current) return;
      onClose();
    },
    toastError: false,
  });

  const saveApiKey = useApiMutation({
    mutationFn: (vars: {
      seq: number;
      targetProviderId: string;
      methodIndex: number;
      inputs: Record<string, string>;
      key: string;
      label: string;
    }) =>
      api.modelGatewayPlugins.addModelGatewayProviderPluginAPIKey({
        path: { plugin: plugin.id },
        headers: { "X-OpenGent-Tenant": tenant },
        body: {
          provider_id: vars.targetProviderId,
          method_index: vars.methodIndex,
          ...(Object.keys(vars.inputs).length > 0 ? { inputs: vars.inputs } : {}),
          api_key: vars.key || undefined,
          account_label: vars.label || undefined,
        },
      }),
    invalidate: [
      modelGatewayKeys.providers(tenant),
      modelGatewayKeys.routeGroups(tenant),
      modelGatewayKeys.globalHealth(tenant),
    ],
    success: (acc) => t("modelGateway:magpiePlugins.signIn.saved", { label: acc.account_label }),
    onSuccess: async (_acc, vars) => {
      await queryClient.invalidateQueries({
        queryKey: modelGatewayKeys.accounts(tenant, vars.targetProviderId),
      });
      if (!mountedRef.current || vars.seq !== requestSeqRef.current) return;
      onClose();
    },
    toastError: false,
  });

  const activeError = startOAuth.error ?? finishOAuth.error ?? saveApiKey.error;
  const busy = startOAuth.isPending || finishOAuth.isPending || saveApiKey.isPending;
  useEffect(() => {
    onBusyChange(busy);
    return () => onBusyChange(false);
  }, [busy, onBusyChange]);

  const resetMethodTransientState = (clearLabel = false) => {
    requestSeqRef.current += 1;
    setOAuthState(null);
    setOAuthCode("");
    setApiKey("");
    setInputs({});
    if (clearLabel) {
      setAccountLabel("");
    }
    startOAuth.reset();
    finishOAuth.reset();
    saveApiKey.reset();
  };

  return (
    <DialogContent className="sm:max-w-lg" showCloseButton={!busy}>
      <DialogHeader>
        <DialogTitle className="flex items-center gap-2">
          <KeyRoundIcon className="size-4" />
          {t("modelGateway:magpiePlugins.signIn.title", {
            name: plugin.display_name || plugin.provider_id || plugin.spec,
          })}
        </DialogTitle>
        <DialogDescription>{t("modelGateway:magpiePlugins.signIn.description")}</DialogDescription>
      </DialogHeader>

      <div className="flex flex-col gap-4 py-1">
        {activeError ? <ErrorAlert error={activeError} /> : null}
        <>
          <div className="flex flex-col gap-1.5">
            <Label>{t("modelGateway:magpiePlugins.signIn.providerLabel")}</Label>
            <OptionSelect
              label={t("modelGateway:magpiePlugins.signIn.providerLabel")}
              value={providerId}
              disabled={busy}
              options={matchingProviders.map((p) => ({ value: p.id, label: p.name }))}
              onChange={(v) => {
                if (busy || v === providerId) return;
                setSelectedProviderId(v);
                resetMethodTransientState(true);
              }}
            />
          </div>

          {methods.length > 1 ? (
            <div className="flex flex-col gap-1.5">
              <Label>{t("modelGateway:magpiePlugins.signIn.methodLabel")}</Label>
              <OptionSelect
                label={t("modelGateway:magpiePlugins.signIn.methodLabel")}
                value={String(methodIdx)}
                disabled={busy}
                options={methods.map((m, idx) => ({
                  value: String(idx),
                  label: `${methodLabel(m)} (${m.type.toUpperCase()})`,
                }))}
                onChange={(v) => {
                  if (busy) return;
                  setMethodIdx(Number(v) || 0);
                  resetMethodTransientState();
                }}
              />
            </div>
          ) : null}

          {(activeMethod.prompts ?? []).map((pr) => (
            <div key={pr.key} className="flex flex-col gap-1.5">
              <Label htmlFor={`plugin-prompt-${pr.key}`}>{pr.message}</Label>
              {pr.type === "select" && pr.options && pr.options.length > 0 ? (
                <OptionSelect
                  label={pr.message}
                  value={inputs[pr.key] ?? pr.options[0] ?? ""}
                  disabled={busy}
                  options={pr.options.map((opt) => ({ value: opt, label: opt }))}
                  onChange={(v) => setInputs((prev) => ({ ...prev, [pr.key]: v }))}
                />
              ) : (
                <Input
                  id={`plugin-prompt-${pr.key}`}
                  disabled={busy}
                  placeholder={pr.placeholder}
                  value={inputs[pr.key] ?? ""}
                  onChange={(e) => setInputs((prev) => ({ ...prev, [pr.key]: e.target.value }))}
                />
              )}
            </div>
          ))}

          <div className="flex flex-col gap-1.5">
            <Label htmlFor="plugin-signin-label">
              {t("modelGateway:magpiePlugins.signIn.accountLabel")}
            </Label>
            <Input
              id="plugin-signin-label"
              disabled={busy}
              placeholder={t("modelGateway:magpiePlugins.signIn.accountLabelPlaceholder")}
              value={accountLabel}
              onChange={(e) => setAccountLabel(e.target.value)}
            />
          </div>

          {activeMethod.type === "api" ? (
            !activeMethod.keyless && !activeMethod.key_asked ? (
              <div className="flex flex-col gap-1.5">
                <Label htmlFor="plugin-signin-apikey">
                  {t("modelGateway:magpiePlugins.signIn.apiKeyLabel")}
                </Label>
                <Input
                  id="plugin-signin-apikey"
                  type="password"
                  autoComplete="off"
                  disabled={busy}
                  placeholder={
                    activeMethod.placeholder ||
                    t("modelGateway:magpiePlugins.signIn.apiKeyPlaceholder")
                  }
                  value={apiKey}
                  onChange={(e) => setApiKey(e.target.value)}
                />
              </div>
            ) : null
          ) : oauthSession ? (
            <div className="flex flex-col gap-3 rounded-lg border bg-muted/20 p-3.5">
              {oauthSession.instructions ? (
                <p className="text-sm text-foreground">{oauthSession.instructions}</p>
              ) : null}
              <div className="flex flex-wrap items-center gap-2">
                {safeHttpsUrl(oauthSession.url) ? (
                  <a
                    href={safeHttpsUrl(oauthSession.url)!}
                    target="_blank"
                    rel="noopener noreferrer"
                    className="inline-flex h-8 items-center gap-1.5 rounded-md border bg-background px-3 text-xs font-medium hover:bg-accent"
                  >
                    <ExternalLinkIcon className="size-3.5" />
                    {t("modelGateway:magpiePlugins.signIn.openAuthUrl")}
                  </a>
                ) : null}
                {oauthSession.device_code ? (
                  <div className="flex items-center gap-1.5">
                    <span className="text-xs text-muted-foreground">
                      {t("modelGateway:magpiePlugins.signIn.deviceCode")}:
                    </span>
                    <Badge variant="secondary" className="font-mono text-xs">
                      {oauthSession.device_code}
                    </Badge>
                    <CopyButton
                      value={oauthSession.device_code}
                      label={t("modelGateway:magpiePlugins.signIn.copyCode")}
                      successToast={t("modelGateway:magpiePlugins.signIn.codeCopied")}
                      size="icon-sm"
                    />
                  </div>
                ) : null}
              </div>
              {oauthSession.method === "code" ? (
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="plugin-oauth-code">
                    {t("modelGateway:magpiePlugins.signIn.pasteCodeLabel")}
                  </Label>
                  <Input
                    id="plugin-oauth-code"
                    autoComplete="off"
                    disabled={busy}
                    placeholder={t("modelGateway:magpiePlugins.signIn.pasteCodePlaceholder")}
                    value={oauthCode}
                    onChange={(e) => setOAuthCode(e.target.value)}
                  />
                </div>
              ) : null}
            </div>
          ) : null}
        </>
      </div>

      <DialogFooter>
        <Button type="button" variant="outline" onClick={onClose} disabled={busy}>
          {t("common:actions.cancel")}
        </Button>
        {matchingProviders.length > 0 ? (
          activeMethod.type === "api" ? (
            <Button
              type="button"
              disabled={
                busy || (!activeMethod.keyless && !activeMethod.key_asked && !apiKey.trim())
              }
              onClick={() => {
                const seq = ++requestSeqRef.current;
                saveApiKey.mutate({
                  seq,
                  targetProviderId: providerId,
                  methodIndex: methodIdx,
                  inputs: { ...resolvedInputs },
                  key: apiKey.trim(),
                  label: accountLabel.trim(),
                });
              }}
            >
              {saveApiKey.isPending ? <Spinner /> : <ShieldCheckIcon data-icon="inline-start" />}
              {t("modelGateway:magpiePlugins.signIn.saveApiKey")}
            </Button>
          ) : !oauthSession ? (
            <Button
              type="button"
              disabled={busy}
              onClick={() => {
                const seq = ++requestSeqRef.current;
                startOAuth.mutate({
                  seq,
                  targetProviderId: providerId,
                  methodIndex: methodIdx,
                  inputs: { ...resolvedInputs },
                });
              }}
            >
              {startOAuth.isPending ? <Spinner /> : null}
              {t("modelGateway:magpiePlugins.signIn.startOAuth")}
            </Button>
          ) : (
            <Button
              type="button"
              disabled={busy || (oauthSession.method === "code" && !oauthCode.trim())}
              onClick={() => {
                const seq = ++requestSeqRef.current;
                finishOAuth.mutate({
                  seq,
                  targetProviderId: oauthState?.providerId ?? providerId,
                  sessionId: oauthSession.session_id,
                  code: oauthCode.trim(),
                  label: accountLabel.trim(),
                });
              }}
            >
              {finishOAuth.isPending ? <Spinner /> : <ShieldCheckIcon data-icon="inline-start" />}
              {t("modelGateway:magpiePlugins.signIn.completeOAuth")}
            </Button>
          )
        ) : null}
      </DialogFooter>
    </DialogContent>
  );
}
