import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { Button } from "~/components/ui/button";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { toast } from "~/components/ui/toast";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import {
  type Mcp,
  NO_SECRET,
  type OAuthTokenScope,
  type RemoteMode,
  type SecretOption,
  webSearchCanonicalUrl,
  type WebSearchProvider,
} from "~/features/capabilities/components/mcpDialogTypes";
import { ValueRows, type ValueRef } from "~/features/capabilities/components/ValueRows";
import { OptionSelect } from "~/features/config/components/OptionSelect";

async function runDiscoverMcpOAuth(args: {
  tenant: string;
  mcpServerId: string;
  successTitle: string;
  onDiscoveringOAuthChange: (v: boolean) => void;
  onOauthIssuerUrlChange: (v: string) => void;
  onOauthAuthUrlChange: (v: string) => void;
  onOauthTokenUrlChange: (v: string) => void;
  onOauthScopesTextChange: (v: string) => void;
  onError: (err: unknown) => void;
}): Promise<void> {
  args.onDiscoveringOAuthChange(true);
  try {
    const res = await api.mcpServers.discoverOAuth({
      headers: { "X-OpenGent-Tenant": args.tenant },
      path: { mcp_server: args.mcpServerId },
    });
    if (res.issuer_url) args.onOauthIssuerUrlChange(res.issuer_url);
    if (res.authorization_url) args.onOauthAuthUrlChange(res.authorization_url);
    if (res.token_url) args.onOauthTokenUrlChange(res.token_url);
    if (res.scopes?.length) args.onOauthScopesTextChange(res.scopes.join(" "));
    toast.add({
      type: "success",
      title: args.successTitle,
    });
  } catch (err) {
    args.onError(err);
  } finally {
    args.onDiscoveringOAuthChange(false);
  }
}

export function McpRemoteFields({
  tenant,
  projectId,
  initial,
  serverName,
  deliveryMode,
  onDeliveryModeChange,
  remoteMode,
  onRemoteModeChange,
  url,
  onUrlChange,
  transport,
  onTransportChange,
  wsProvider,
  onWsProviderChange,
  wsSecretId,
  onWsSecretIdChange,
  wsBaseUrl,
  onWsBaseUrlChange,
  wsMaxResultsText,
  onWsMaxResultsTextChange,
  oauthIssuerUrl,
  onOauthIssuerUrlChange,
  oauthAuthUrl,
  onOauthAuthUrlChange,
  oauthTokenUrl,
  onOauthTokenUrlChange,
  oauthClientId,
  onOauthClientIdChange,
  oauthClientSecretId,
  onOauthClientSecretIdChange,
  oauthScopesText,
  onOauthScopesTextChange,
  oauthTokenScope,
  onOauthTokenScopeChange,
  discoveringOAuth,
  onDiscoveringOAuthChange,
  headers,
  onHeadersChange,
  secretOptions,
  legacyPlaintextKeys,
  onError,
}: {
  tenant: string;
  projectId?: string;
  initial: Mcp | null;
  serverName: string;
  deliveryMode: "direct" | "gateway";
  onDeliveryModeChange: (v: "direct" | "gateway") => void;
  remoteMode: RemoteMode;
  onRemoteModeChange: (v: RemoteMode) => void;
  url: string;
  onUrlChange: (v: string) => void;
  transport: "streamable_http" | "sse";
  onTransportChange: (v: "streamable_http" | "sse") => void;
  wsProvider: WebSearchProvider;
  onWsProviderChange: (v: WebSearchProvider) => void;
  wsSecretId: string;
  onWsSecretIdChange: (v: string) => void;
  wsBaseUrl: string;
  onWsBaseUrlChange: (v: string) => void;
  wsMaxResultsText: string;
  onWsMaxResultsTextChange: (v: string) => void;
  oauthIssuerUrl: string;
  onOauthIssuerUrlChange: (v: string) => void;
  oauthAuthUrl: string;
  onOauthAuthUrlChange: (v: string) => void;
  oauthTokenUrl: string;
  onOauthTokenUrlChange: (v: string) => void;
  oauthClientId: string;
  onOauthClientIdChange: (v: string) => void;
  oauthClientSecretId: string;
  onOauthClientSecretIdChange: (v: string) => void;
  oauthScopesText: string;
  onOauthScopesTextChange: (v: string) => void;
  oauthTokenScope: OAuthTokenScope;
  onOauthTokenScopeChange: (v: OAuthTokenScope) => void;
  discoveringOAuth: boolean;
  onDiscoveringOAuthChange: (v: boolean) => void;
  headers: ValueRef[];
  onHeadersChange: (v: ValueRef[]) => void;
  secretOptions: SecretOption[];
  legacyPlaintextKeys: Set<string>;
  onError: (err: unknown) => void;
}) {
  const { t } = useTranslation(["capabilities"]);

  return (
    <>
      <Field>
        <FieldLabel>{t("capabilities:mcp.deliveryMode")}</FieldLabel>
        <ToggleGroup
          variant="outline"
          size="sm"
          aria-label={t("capabilities:mcp.deliveryMode")}
          value={[deliveryMode]}
          onValueChange={(v) => {
            if (!v[0]) return;
            const next = v[0] as "direct" | "gateway";
            onDeliveryModeChange(next);
            if (next === "direct") onRemoteModeChange("standard");
          }}
        >
          <ToggleGroupItem value="gateway">
            {t("capabilities:mcp.deliveryModes.gateway")}
          </ToggleGroupItem>
          <ToggleGroupItem value="direct">
            {t("capabilities:mcp.deliveryModes.direct")}
          </ToggleGroupItem>
        </ToggleGroup>
        <FieldDescription>
          {deliveryMode === "gateway"
            ? t("capabilities:mcp.deliveryHelp.gateway")
            : t("capabilities:mcp.deliveryHelp.direct")}
        </FieldDescription>
      </Field>
      {deliveryMode === "gateway" ? (
        <Field>
          <FieldLabel>{t("capabilities:mcp.remoteModeLabel")}</FieldLabel>
          <ToggleGroup
            variant="outline"
            size="sm"
            aria-label={t("capabilities:mcp.remoteModeLabel")}
            value={[remoteMode]}
            onValueChange={(v) => {
              if (!v[0]) return;
              const next = v[0] as RemoteMode;
              onRemoteModeChange(next);
              if (next === "web_search") {
                onTransportChange("streamable_http");
                if (!url) onUrlChange(webSearchCanonicalUrl(wsProvider, wsBaseUrl));
              }
            }}
          >
            <ToggleGroupItem value="standard">
              {t("capabilities:mcp.remoteModes.standard")}
            </ToggleGroupItem>
            <ToggleGroupItem value="oauth">
              {t("capabilities:mcp.remoteModes.oauth")}
            </ToggleGroupItem>
            <ToggleGroupItem value="web_search">
              {t("capabilities:mcp.remoteModes.web_search")}
            </ToggleGroupItem>
          </ToggleGroup>
        </Field>
      ) : null}
      {deliveryMode === "gateway" && remoteMode === "web_search" ? (
        <div className="flex flex-col gap-3 rounded-lg border bg-muted/20 p-3.5">
          <p className="text-xs text-muted-foreground">
            {t("capabilities:mcp.webSearch.description")}
          </p>
          <div className="grid gap-3 sm:grid-cols-2">
            <Field>
              <FieldLabel>{t("capabilities:mcp.webSearch.provider")}</FieldLabel>
              <OptionSelect
                label={t("capabilities:mcp.webSearch.provider")}
                value={wsProvider}
                options={[
                  {
                    value: "tavily",
                    label: t("capabilities:mcp.webSearch.providers.tavily"),
                  },
                  {
                    value: "brave",
                    label: t("capabilities:mcp.webSearch.providers.brave"),
                  },
                  {
                    value: "exa",
                    label: t("capabilities:mcp.webSearch.providers.exa"),
                  },
                  {
                    value: "searxng",
                    label: t("capabilities:mcp.webSearch.providers.searxng"),
                  },
                ]}
                onChange={(v) => {
                  const next = v as WebSearchProvider;
                  onWsProviderChange(next);
                  const nextBaseUrl = next === "searxng" ? wsBaseUrl : "";
                  if (next !== "searxng" && wsBaseUrl) onWsBaseUrlChange("");
                  onUrlChange(webSearchCanonicalUrl(next, nextBaseUrl));
                }}
              />
            </Field>
            <Field>
              <FieldLabel>{t("capabilities:mcp.webSearch.secret")}</FieldLabel>
              <OptionSelect
                label={t("capabilities:mcp.webSearch.secret")}
                value={wsSecretId || NO_SECRET}
                options={[
                  {
                    value: NO_SECRET,
                    label:
                      wsProvider === "searxng"
                        ? t("capabilities:mcp.webSearch.secretOptionalPlaceholder")
                        : t("capabilities:mcp.webSearch.secretPlaceholder"),
                  },
                  ...secretOptions.map((s) => ({ value: s.id, label: s.name })),
                ]}
                onChange={(v) => onWsSecretIdChange(v === NO_SECRET ? "" : v)}
              />
            </Field>
          </div>
          <div
            className={
              wsProvider === "searxng"
                ? "grid gap-3 sm:grid-cols-[1fr_140px]"
                : "grid gap-3 sm:grid-cols-[140px]"
            }
          >
            {wsProvider === "searxng" ? (
              <Field>
                <FieldLabel htmlFor="mcp-ws-base-url">
                  {t("capabilities:mcp.webSearch.baseUrl")}
                </FieldLabel>
                <Input
                  id="mcp-ws-base-url"
                  className="font-mono"
                  placeholder="https://search.example.com"
                  value={wsBaseUrl}
                  onChange={(e) => {
                    const next = e.target.value.trim();
                    onWsBaseUrlChange(next);
                    onUrlChange(webSearchCanonicalUrl(wsProvider, next));
                  }}
                />
                <FieldDescription>{t("capabilities:mcp.webSearch.baseUrlHelp")}</FieldDescription>
              </Field>
            ) : null}
            <Field>
              <FieldLabel htmlFor="mcp-ws-max-results">
                {t("capabilities:mcp.webSearch.maxResults")}
              </FieldLabel>
              <Input
                id="mcp-ws-max-results"
                type="number"
                min={1}
                max={20}
                value={wsMaxResultsText}
                onChange={(e) => onWsMaxResultsTextChange(e.target.value)}
                onBlur={() => {
                  const n = Number.parseInt(wsMaxResultsText.trim(), 10);
                  const clamped = Number.isNaN(n) ? 5 : Math.max(1, Math.min(20, n));
                  onWsMaxResultsTextChange(String(clamped));
                }}
              />
            </Field>
          </div>
        </div>
      ) : (
        <>
          <div className="grid gap-3 sm:grid-cols-[1fr_auto]">
            <Field>
              <FieldLabel htmlFor="mcp-url">{t("capabilities:mcp.url")}</FieldLabel>
              <Input
                id="mcp-url"
                className="font-mono"
                placeholder="https://mcp.example.com/mcp"
                value={url}
                onChange={(e) => onUrlChange(e.target.value.trim())}
              />
            </Field>
            <Field>
              <FieldLabel>{t("capabilities:mcp.transport")}</FieldLabel>
              <ToggleGroup
                variant="outline"
                size="sm"
                aria-label={t("capabilities:mcp.transport")}
                value={[transport]}
                onValueChange={(v) => v[0] && onTransportChange(v[0] as "streamable_http" | "sse")}
              >
                <ToggleGroupItem value="streamable_http">Streamable HTTP</ToggleGroupItem>
                <ToggleGroupItem value="sse">SSE</ToggleGroupItem>
              </ToggleGroup>
            </Field>
          </div>
          {transport === "sse" ? (
            <FieldDescription>{t("capabilities:mcp.sseHelp")}</FieldDescription>
          ) : null}
          {deliveryMode === "gateway" && remoteMode === "oauth" ? (
            <div className="flex flex-col gap-3 rounded-lg border bg-muted/20 p-3.5">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <p className="text-xs text-muted-foreground">
                  {t("capabilities:mcp.oauth.description")}
                </p>
                {initial && initial.delivery_mode === "gateway" ? (
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    disabled={discoveringOAuth}
                    onClick={() =>
                      void runDiscoverMcpOAuth({
                        tenant,
                        mcpServerId: initial.id,
                        successTitle: t("capabilities:mcp.oauth.discoverSuccess"),
                        onDiscoveringOAuthChange,
                        onOauthIssuerUrlChange,
                        onOauthAuthUrlChange,
                        onOauthTokenUrlChange,
                        onOauthScopesTextChange,
                        onError,
                      })
                    }
                  >
                    {discoveringOAuth ? <Spinner data-icon="inline-start" /> : null}
                    {discoveringOAuth
                      ? t("capabilities:mcp.oauth.discovering")
                      : t("capabilities:mcp.oauth.discover")}
                  </Button>
                ) : null}
              </div>
              <div className="grid gap-3 sm:grid-cols-2">
                <Field>
                  <FieldLabel htmlFor="mcp-oauth-auth-url">
                    {t("capabilities:mcp.oauth.authorizationUrl")}
                  </FieldLabel>
                  <Input
                    id="mcp-oauth-auth-url"
                    className="font-mono"
                    placeholder="https://auth.example.com/authorize"
                    value={oauthAuthUrl}
                    onChange={(e) => onOauthAuthUrlChange(e.target.value.trim())}
                  />
                </Field>
                <Field>
                  <FieldLabel htmlFor="mcp-oauth-token-url">
                    {t("capabilities:mcp.oauth.tokenUrl")}
                  </FieldLabel>
                  <Input
                    id="mcp-oauth-token-url"
                    className="font-mono"
                    placeholder="https://auth.example.com/oauth/token"
                    value={oauthTokenUrl}
                    onChange={(e) => onOauthTokenUrlChange(e.target.value.trim())}
                  />
                </Field>
              </div>
              <div className="grid gap-3 sm:grid-cols-2">
                <Field>
                  <FieldLabel htmlFor="mcp-oauth-client-id">
                    {t("capabilities:mcp.oauth.clientId")}
                  </FieldLabel>
                  <Input
                    id="mcp-oauth-client-id"
                    className="font-mono"
                    value={oauthClientId}
                    onChange={(e) => onOauthClientIdChange(e.target.value)}
                  />
                </Field>
                <Field>
                  <FieldLabel>{t("capabilities:mcp.oauth.clientSecret")}</FieldLabel>
                  <OptionSelect
                    label={t("capabilities:mcp.oauth.clientSecret")}
                    value={oauthClientSecretId || NO_SECRET}
                    options={[
                      {
                        value: NO_SECRET,
                        label: t("capabilities:mcp.oauth.noClientSecret"),
                      },
                      ...secretOptions.map((s) => ({ value: s.id, label: s.name })),
                    ]}
                    onChange={(v) => onOauthClientSecretIdChange(v === NO_SECRET ? "" : v)}
                  />
                </Field>
              </div>
              <div className="grid gap-3 sm:grid-cols-2">
                <Field>
                  <FieldLabel htmlFor="mcp-oauth-scopes">
                    {t("capabilities:mcp.oauth.scopes")}
                  </FieldLabel>
                  <Input
                    id="mcp-oauth-scopes"
                    className="font-mono"
                    placeholder="read write offline_access"
                    value={oauthScopesText}
                    onChange={(e) => onOauthScopesTextChange(e.target.value)}
                  />
                </Field>
                <Field>
                  <FieldLabel>{t("capabilities:mcp.oauth.tokenScope")}</FieldLabel>
                  <OptionSelect
                    label={t("capabilities:mcp.oauth.tokenScope")}
                    value={oauthTokenScope}
                    options={[
                      {
                        value: "shared",
                        label: t("capabilities:mcp.oauth.tokenScopes.shared"),
                      },
                      {
                        value: "per_user",
                        label: t("capabilities:mcp.oauth.tokenScopes.per_user"),
                      },
                    ]}
                    onChange={(v) => onOauthTokenScopeChange(v as OAuthTokenScope)}
                  />
                </Field>
              </div>
              <Field>
                <FieldLabel htmlFor="mcp-oauth-issuer">
                  {t("capabilities:mcp.oauth.issuerUrl")}
                </FieldLabel>
                <Input
                  id="mcp-oauth-issuer"
                  className="font-mono"
                  placeholder="https://auth.example.com"
                  value={oauthIssuerUrl}
                  onChange={(e) => onOauthIssuerUrlChange(e.target.value.trim())}
                />
              </Field>
            </div>
          ) : null}
          <Field>
            <FieldLabel>{t("capabilities:mcp.headers")}</FieldLabel>
            <ValueRows
              label={t("capabilities:mcp.headers")}
              rows={headers}
              onChange={onHeadersChange}
              secrets={secretOptions}
              namePlaceholder="Authorization"
              withPrefix
              tenant={tenant}
              projectId={projectId}
              serverName={serverName}
              fieldKind="header"
              legacyPlaintextKeys={legacyPlaintextKeys}
            />
          </Field>
        </>
      )}
    </>
  );
}
