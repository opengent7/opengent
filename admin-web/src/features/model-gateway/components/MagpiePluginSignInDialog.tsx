import { useQuery } from "@tanstack/react-query";
import { CheckIcon, CopyIcon, ExternalLinkIcon, KeyRoundIcon, ShieldCheckIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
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
import { toast } from "~/components/ui/toast";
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
  return (
    <Dialog open={plugin !== null} onOpenChange={(open) => !open && onClose()}>
      {plugin ? (
        <SignInBody key={plugin.id} tenant={tenant} plugin={plugin} onClose={onClose} />
      ) : null}
    </Dialog>
  );
}

function SignInBody({
  tenant,
  plugin,
  onClose,
}: {
  tenant: string;
  plugin: ProviderPlugin;
  onClose: () => void;
}) {
  const { t, i18n } = useTranslation(["modelGateway", "common"]);
  const providersQuery = useQuery(allGatewayProvidersQuery(tenant));
  const matchingProviders = (providersQuery.data ?? []).filter(
    (p) => p.upstream_provider === "magpie_plugin" && p.upstream_config?.plugin_id === plugin.id,
  );
  const [selectedProviderId, setSelectedProviderId] = useState<string>("");
  const providerId = selectedProviderId || matchingProviders[0]?.id || "";

  const methods =
    plugin.auth_methods.length > 0
      ? plugin.auth_methods
      : [{ type: "api" as const, label: "API Key" }];
  const [methodIdx, setMethodIdx] = useState(0);
  const activeMethod = methods[methodIdx] ?? methods[0]!;

  const [inputs, setInputs] = useState<Record<string, string>>({});
  const [apiKey, setApiKey] = useState("");
  const [accountLabel, setAccountLabel] = useState("");
  const [oauthSession, setOAuthSession] = useState<ProviderPluginOAuthStart | null>(null);
  const [oauthCode, setOAuthCode] = useState("");
  const [copiedCode, setCopiedCode] = useState(false);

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
    mutationFn: () =>
      api.modelGatewayPlugins.startModelGatewayProviderPluginOAuth({
        path: { plugin: plugin.id },
        body: {
          method_index: methodIdx,
          ...(Object.keys(resolvedInputs).length > 0 ? { inputs: resolvedInputs } : {}),
        },
      }),
    onSuccess: (res) => {
      setOAuthSession(res);
      setOAuthCode("");
    },
  });

  const finishOAuth = useApiMutation({
    mutationFn: () =>
      api.modelGatewayPlugins.finishModelGatewayProviderPluginOAuth({
        path: { plugin: plugin.id },
        body: {
          provider_id: providerId,
          session_id: oauthSession!.session_id,
          code: oauthCode.trim() || undefined,
          account_label: accountLabel.trim() || undefined,
        },
      }),
    invalidate: [
      modelGatewayKeys.providers(tenant),
      modelGatewayKeys.routeGroups(tenant),
      modelGatewayKeys.globalHealth(tenant),
      ...(providerId ? [modelGatewayKeys.accounts(tenant, providerId)] : []),
    ],
    success: (acc) => t("modelGateway:magpiePlugins.signIn.saved", { label: acc.account_label }),
    onSuccess: () => onClose(),
  });

  const saveApiKey = useApiMutation({
    mutationFn: () =>
      api.modelGatewayPlugins.addModelGatewayProviderPluginAPIKey({
        path: { plugin: plugin.id },
        body: {
          provider_id: providerId,
          method_index: methodIdx,
          ...(Object.keys(resolvedInputs).length > 0 ? { inputs: resolvedInputs } : {}),
          api_key: apiKey.trim() || undefined,
          account_label: accountLabel.trim() || undefined,
        },
      }),
    invalidate: [
      modelGatewayKeys.providers(tenant),
      modelGatewayKeys.routeGroups(tenant),
      modelGatewayKeys.globalHealth(tenant),
      ...(providerId ? [modelGatewayKeys.accounts(tenant, providerId)] : []),
    ],
    success: (acc) => t("modelGateway:magpiePlugins.signIn.saved", { label: acc.account_label }),
    onSuccess: () => onClose(),
  });

  const copyDeviceCode = async (code: string) => {
    try {
      await navigator.clipboard.writeText(code);
      setCopiedCode(true);
      toast.add({ type: "success", title: t("modelGateway:magpiePlugins.signIn.codeCopied") });
      setTimeout(() => setCopiedCode(false), 1800);
    } catch {
      // ignore clipboard error in restricted contexts
    }
  };

  const activeError = startOAuth.error ?? finishOAuth.error ?? saveApiKey.error;
  const busy = startOAuth.isPending || finishOAuth.isPending || saveApiKey.isPending;

  return (
    <DialogContent className="sm:max-w-lg">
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

        {matchingProviders.length === 0 ? (
          <Alert>
            <AlertDescription>{t("modelGateway:magpiePlugins.signIn.noProvider")}</AlertDescription>
          </Alert>
        ) : (
          <>
            <div className="flex flex-col gap-1.5">
              <Label>{t("modelGateway:magpiePlugins.signIn.providerLabel")}</Label>
              <OptionSelect
                label={t("modelGateway:magpiePlugins.signIn.providerLabel")}
                value={providerId}
                options={matchingProviders.map((p) => ({ value: p.id, label: p.name }))}
                onChange={(v) => setSelectedProviderId(v)}
              />
            </div>

            {methods.length > 1 ? (
              <div className="flex flex-col gap-1.5">
                <Label>{t("modelGateway:magpiePlugins.signIn.methodLabel")}</Label>
                <OptionSelect
                  label={t("modelGateway:magpiePlugins.signIn.methodLabel")}
                  value={String(methodIdx)}
                  options={methods.map((m, idx) => ({
                    value: String(idx),
                    label: `${methodLabel(m)} (${m.type.toUpperCase()})`,
                  }))}
                  onChange={(v) => {
                    setMethodIdx(Number(v) || 0);
                    setOAuthSession(null);
                    setInputs({});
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
                    options={pr.options.map((opt) => ({ value: opt, label: opt }))}
                    onChange={(v) => setInputs((prev) => ({ ...prev, [pr.key]: v }))}
                  />
                ) : (
                  <Input
                    id={`plugin-prompt-${pr.key}`}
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
                      <Button
                        type="button"
                        size="icon-sm"
                        variant="ghost"
                        aria-label={t("modelGateway:magpiePlugins.signIn.copyCode")}
                        onClick={() => void copyDeviceCode(oauthSession.device_code!)}
                      >
                        {copiedCode ? (
                          <CheckIcon className="size-3.5" />
                        ) : (
                          <CopyIcon className="size-3.5" />
                        )}
                      </Button>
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
                      placeholder={t("modelGateway:magpiePlugins.signIn.pasteCodePlaceholder")}
                      value={oauthCode}
                      onChange={(e) => setOAuthCode(e.target.value)}
                    />
                  </div>
                ) : null}
              </div>
            ) : null}
          </>
        )}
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
              onClick={() => saveApiKey.mutate()}
            >
              {saveApiKey.isPending ? <Spinner /> : <ShieldCheckIcon data-icon="inline-start" />}
              {t("modelGateway:magpiePlugins.signIn.saveApiKey")}
            </Button>
          ) : !oauthSession ? (
            <Button type="button" disabled={busy} onClick={() => startOAuth.mutate()}>
              {startOAuth.isPending ? <Spinner /> : null}
              {t("modelGateway:magpiePlugins.signIn.startOAuth")}
            </Button>
          ) : (
            <Button
              type="button"
              disabled={busy || (oauthSession.method === "code" && !oauthCode.trim())}
              onClick={() => finishOAuth.mutate()}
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
