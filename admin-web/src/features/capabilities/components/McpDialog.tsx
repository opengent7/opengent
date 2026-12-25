import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { type ClipboardEvent, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { LockIcon } from "~/components/icons";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import { toast } from "~/components/ui/toast";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { useCan } from "~/features/access/useCan";
import { capKeys, mcpQuery } from "~/features/capabilities/api";
import { AgentPicker, type AgentKind } from "~/features/capabilities/components/AgentPicker";
import { McpNameWarning } from "~/features/capabilities/components/McpNameWarning";
import {
  CapabilityDiscoverSection,
  type CustomMcpPrefill,
} from "~/features/capabilities/components/CapabilityDiscoverSection";
import { McpDisabledToolsField } from "~/features/capabilities/components/McpDisabledToolsField";
import {
  type CmdLineError,
  type Install,
  type Mcp,
  type OAuthTokenScope,
  parseDisabledTools,
  parseScopes,
  type RemoteMode,
  type ResolvedDraft,
  sameOriginUrl,
  type ViewMode,
  webSearchCanonicalUrl,
  type WebSearchProvider,
} from "~/features/capabilities/components/mcpDialogTypes";
import { McpPasteManyDialog } from "~/features/capabilities/components/McpPasteManyDialog";
import { McpRemoteFields } from "~/features/capabilities/components/McpRemoteFields";
import { McpStdioFields } from "~/features/capabilities/components/McpStdioFields";
import { legacyPlaintextKey, type ValueRef } from "~/features/capabilities/components/ValueRows";
import {
  CAPABILITY_DESCRIPTION_MAX,
  CAPABILITY_NAME_RE,
  valueRowsValid,
} from "~/features/capabilities/limits";
import {
  canEditAsSingleLine,
  detectPackageInstall,
  formatCommandLine,
  formatMcpJson,
  type ParsedMcpServer,
  parseMcpJson,
  recordToValueRefs,
} from "~/features/capabilities/mcpPaste";
import {
  detectSensitiveCredential,
  filterMcpSecrets,
  gatewayMcpSecretIds,
} from "~/features/capabilities/secretFilter";
import { secretsQuery } from "~/features/config/api";
import { tenantQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type McpDialogProps = {
  tenant: string;
  projectId?: string;
  initial: Mcp | null;
  prefill?: CustomMcpPrefill | null;
  onClose: () => void;
  onCreated?: (m: Mcp) => void;
};

export function McpDialog({
  tenant,
  projectId,
  initial,
  prefill,
  onClose,
  onCreated,
}: McpDialogProps) {
  const { t } = useTranslation(["capabilities", "common"]);
  const canViewSettings = useCan("settings.view");
  const scope = projectId ? "project" : "tenant";
  const nameRef = useRef<HTMLInputElement>(null);
  const descRef = useRef<HTMLInputElement>(null);

  const tenantRes = useQuery({
    ...tenantQuery(tenant),
    enabled: Boolean(tenant) && canViewSettings,
    retry: false,
  });
  const managedOnly = tenantRes.data?.security_policy.allow_member_capabilities === false;

  const secrets = useQuery(
    secretsQuery(tenant, projectId ? { project_id: projectId } : { scope: "tenant" }),
  );
  const [pasteMany, setPasteMany] = useState<ParsedMcpServer[] | null>(null);
  const existingMcps = useQuery({
    ...mcpQuery(tenant, projectId),
    retry: false,
  });

  const [viewMode, setViewMode] = useState<ViewMode>("form");
  const [name, setName] = useState(initial?.name ?? prefill?.name ?? "");
  const [description, setDescription] = useState(initial?.description ?? "");
  const [kind, setKind] = useState<"stdio" | "remote">(initial?.kind ?? prefill?.kind ?? "stdio");
  const [command, setCommand] = useState(initial?.stdio?.command ?? prefill?.command ?? "");
  const [argsText, setArgsText] = useState(
    (initial?.stdio?.args ?? prefill?.args ?? []).join("\n"),
  );
  const [advancedArgs, setAdvancedArgs] = useState<boolean>(
    Boolean(initial) || !canEditAsSingleLine(prefill?.args ?? []),
  );
  const [cmdLine, setCmdLine] = useState(() => {
    if (initial?.stdio) {
      return formatCommandLine(initial.stdio.command, initial.stdio.args ?? []);
    }
    if (prefill?.kind === "stdio" && prefill.command) {
      return formatCommandLine(prefill.command, prefill.args ?? []);
    }
    return "";
  });
  const [cmdLineError, setCmdLineError] = useState<CmdLineError>(null);
  const [env, setEnv] = useState<ValueRef[]>(initial?.stdio?.env ?? []);
  const [install, setInstall] = useState<Install | null>(
    (initial?.stdio?.install as Install | undefined) ?? null,
  );
  const [url, setUrl] = useState(initial?.remote?.url ?? prefill?.url ?? "");
  const [transport, setTransport] = useState<"streamable_http" | "sse">(
    initial?.remote?.transport ?? prefill?.transport ?? "streamable_http",
  );
  const [deliveryMode, setDeliveryMode] = useState<"direct" | "gateway">(
    initial ? (initial.delivery_mode ?? "direct") : "gateway",
  );
  const [remoteMode, setRemoteMode] = useState<RemoteMode>(() => {
    if (initial?.remote?.builtin_web_search) return "web_search";
    if (initial?.remote?.oauth) return "oauth";
    return "standard";
  });
  const [wsProvider, setWsProvider] = useState<WebSearchProvider>(
    (initial?.remote?.builtin_web_search?.provider as WebSearchProvider | undefined) ?? "tavily",
  );
  const [wsSecretId, setWsSecretId] = useState(
    initial?.remote?.builtin_web_search?.secret_id ?? "",
  );
  const [wsBaseUrl, setWsBaseUrl] = useState(initial?.remote?.builtin_web_search?.base_url ?? "");
  const [wsMaxResultsText, setWsMaxResultsText] = useState(
    String(initial?.remote?.builtin_web_search?.max_results ?? 5),
  );
  const wsMaxResults = /^\d+$/.test(wsMaxResultsText.trim())
    ? Number.parseInt(wsMaxResultsText.trim(), 10)
    : Number.NaN;
  const [oauthIssuerUrl, setOauthIssuerUrl] = useState(initial?.remote?.oauth?.issuer_url ?? "");
  const [oauthAuthUrl, setOauthAuthUrl] = useState(initial?.remote?.oauth?.authorization_url ?? "");
  const [oauthTokenUrl, setOauthTokenUrl] = useState(initial?.remote?.oauth?.token_url ?? "");
  const [oauthClientId, setOauthClientId] = useState(initial?.remote?.oauth?.client_id ?? "");
  const [oauthClientSecretId, setOauthClientSecretId] = useState(
    initial?.remote?.oauth?.client_secret_id ?? "",
  );
  const [oauthScopesText, setOauthScopesText] = useState(
    (initial?.remote?.oauth?.scopes ?? []).join(" "),
  );
  const [oauthTokenScope, setOauthTokenScope] = useState<OAuthTokenScope>(
    (initial?.remote?.oauth?.token_scope as OAuthTokenScope | undefined) ?? "shared",
  );
  const [discoveringOAuth, setDiscoveringOAuth] = useState(false);
  const [headers, setHeaders] = useState<ValueRef[]>(initial?.remote?.headers ?? []);
  const [disabledToolsText, setDisabledToolsText] = useState(
    (initial?.disabled_tools ?? []).join("\n"),
  );
  const [discoveringTools, setDiscoveringTools] = useState(false);
  const [discoveredTools, setDiscoveredTools] = useState<
    components["schemas"]["McpServerTool"][] | null
  >(null);
  const [discoveredTruncated, setDiscoveredTruncated] = useState(false);
  const [agents, setAgents] = useState<AgentKind[]>(
    (initial?.applicable_agents as AgentKind[] | undefined) ?? [],
  );
  const [mode, setMode] = useState<"default" | "optional">("default");
  const [jsonText, setJsonText] = useState("");
  const [jsonBaseline, setJsonBaseline] = useState("");
  const [jsonExtraFields, setJsonExtraFields] = useState<Record<string, unknown>>({});
  const [jsonError, setJsonError] = useState<string | null>(null);
  const [jsonManyHint, setJsonManyHint] = useState<ParsedMcpServer[] | null>(null);
  const [error, setError] = useState<unknown>(null);

  const legacyKeysForOrigin = (targetUrl: string): Set<string> => {
    const s = new Set<string>();
    if (sameOriginUrl(initial?.remote?.url, targetUrl)) {
      for (const h of initial?.remote?.headers ?? []) {
        if (!h.secret_id && h.value) s.add(legacyPlaintextKey(h.name, h.value));
      }
    }
    return s;
  };
  const legacyPlaintextKeys = legacyKeysForOrigin(url);
  const legacyStdioPlaintextKeys = (() => {
    const s = new Set<string>();
    for (const e of initial?.stdio?.env ?? []) {
      if (!e.secret_id && e.value) s.add(legacyPlaintextKey(e.name, e.value));
    }
    return s;
  })();

  const otherGatewaySecretIds = gatewayMcpSecretIds(
    (existingMcps.data?.items ?? []).filter((m) => m.id !== initial?.id),
  );

  const secretOptions = (() => {
    const excludeIds =
      kind === "stdio" || deliveryMode === "direct" ? otherGatewaySecretIds : undefined;
    const allowed = filterMcpSecrets(secrets.data?.items, { scope, projectId, excludeIds });
    const byId = new Map(allowed.map((s) => [s.id, { id: s.id, name: s.name }]));
    const referencedIds = new Set<string>();
    for (const r of [...(initial?.stdio?.env ?? []), ...(initial?.remote?.headers ?? [])]) {
      if (r.secret_id) referencedIds.add(r.secret_id);
    }
    if (initial?.remote?.builtin_web_search?.secret_id) {
      referencedIds.add(initial.remote.builtin_web_search.secret_id);
    }
    if (initial?.remote?.oauth?.client_secret_id) {
      referencedIds.add(initial.remote.oauth.client_secret_id);
    }
    for (const s of secrets.data?.items ?? []) {
      if (referencedIds.has(s.id) && !byId.has(s.id)) {
        byId.set(s.id, { id: s.id, name: s.name });
      }
    }
    return [...byId.values()];
  })();

  const secretNamesById = new Map<string, string>();
  const secretsByName = new Map<string, string[]>();
  const secretNameCounts = new Map<string, number>();
  const secretIds = new Set<string>();
  for (const s of secretOptions) {
    secretNamesById.set(s.id, s.name);
    secretIds.add(s.id);
    const arr = secretsByName.get(s.name) ?? [];
    arr.push(s.id);
    secretsByName.set(s.name, arr);
    secretNameCounts.set(s.name, arr.length);
  }

  const existingNames = new Set<string>();
  for (const m of existingMcps.data?.items ?? []) {
    if (projectId ? m.scope === "project" && m.project_id === projectId : m.scope === "tenant") {
      existingNames.add(m.name);
    }
  }

  const parseCreateArgs = (text: string) =>
    text
      .split("\n")
      .map((a) => a.trim())
      .filter(Boolean);

  const effectiveArgs = initial
    ? argsText === ""
      ? []
      : argsText.split("\n")
    : parseCreateArgs(argsText);

  const canUseSingleLine = canEditAsSingleLine(effectiveArgs);

  const detectedInstall =
    kind === "stdio" && !install ? detectPackageInstall(command, effectiveArgs) : null;

  const draftSignature = JSON.stringify([
    name,
    description,
    kind,
    command,
    argsText,
    env,
    install,
    url,
    transport,
    deliveryMode,
    remoteMode,
    wsProvider,
    wsSecretId,
    wsBaseUrl,
    wsMaxResults,
    oauthIssuerUrl,
    oauthAuthUrl,
    oauthTokenUrl,
    oauthClientId,
    oauthClientSecretId,
    oauthScopesText,
    oauthTokenScope,
    headers,
    disabledToolsText,
    agents,
    mode,
    jsonExtraFields,
  ]);
  const [baselineSignature] = useState(draftSignature);
  const isDirty =
    draftSignature !== baselineSignature || (viewMode === "json" && jsonText !== jsonBaseline);

  const hasBlockedCreds = (
    draftKind: "stdio" | "remote",
    draftUrl: string,
    draftHeaders: ValueRef[],
    draftEnv: ValueRef[],
  ) => {
    if (draftKind === "remote") {
      const legacy = legacyKeysForOrigin(draftUrl);
      return draftHeaders.some(
        (h) =>
          !h.secret_id &&
          Boolean(h.value) &&
          detectSensitiveCredential(h.name, h.value ?? "", "header") === "block" &&
          !legacy.has(legacyPlaintextKey(h.name, h.value ?? "")),
      );
    }
    return draftEnv.some(
      (e) =>
        !e.secret_id &&
        Boolean(e.value) &&
        detectSensitiveCredential(e.name, e.value ?? "", "env") === "block" &&
        !legacyStdioPlaintextKeys.has(legacyPlaintextKey(e.name, e.value ?? "")),
    );
  };

  const isHttpsUrl = (v: string) =>
    /^https:\/\/\S+$/.test(v) && !v.includes("#") && v.length <= 512;

  const draftValid = (d: ResolvedDraft, hasCmdErr: boolean) => {
    if (
      !CAPABILITY_NAME_RE.test(d.name.trim()) ||
      d.description.length > CAPABILITY_DESCRIPTION_MAX
    )
      return false;
    if (hasBlockedCreds(d.kind, d.url, d.headers, d.env)) return false;
    if (d.kind === "stdio") {
      return (
        !hasCmdErr &&
        d.command.trim() !== "" &&
        valueRowsValid(d.env, "env") &&
        (!d.install || (d.install.package.trim() !== "" && d.install.version.trim() !== ""))
      );
    }
    if (d.deliveryMode === "gateway" && d.remoteMode === "web_search") {
      const effectiveBaseUrl = d.wsProvider === "searxng" ? d.wsBaseUrl : "";
      const canonical = webSearchCanonicalUrl(d.wsProvider, effectiveBaseUrl);
      if (!isHttpsUrl(canonical)) return false;
      if (d.wsProvider !== "searxng" && d.wsSecretId.trim() === "") return false;
      if (d.wsProvider === "searxng" && !isHttpsUrl(d.wsBaseUrl.trim())) return false;
      return d.wsMaxResults >= 1 && d.wsMaxResults <= 20;
    }
    if (!isHttpsUrl(d.url) || !valueRowsValid(d.headers, "header")) return false;
    if (d.deliveryMode === "gateway" && d.remoteMode === "oauth") {
      if (d.oauthIssuerUrl.trim() && !isHttpsUrl(d.oauthIssuerUrl.trim())) return false;
      return (
        isHttpsUrl(d.oauthAuthUrl.trim()) &&
        isHttpsUrl(d.oauthTokenUrl.trim()) &&
        d.oauthClientId.trim() !== ""
      );
    }
    return true;
  };

  const currentDraft: ResolvedDraft = {
    name,
    description,
    kind,
    command,
    argsText,
    env,
    install,
    url,
    transport,
    deliveryMode,
    remoteMode,
    wsProvider,
    wsSecretId,
    wsBaseUrl,
    wsMaxResults,
    oauthIssuerUrl,
    oauthAuthUrl,
    oauthTokenUrl,
    oauthClientId,
    oauthClientSecretId,
    oauthScopesText,
    oauthTokenScope,
    headers,
    disabledToolsText,
    agents,
    mode,
  };

  const jsonServers = !initial && viewMode === "json" ? parseMcpJson(jsonText) : null;
  const valid =
    viewMode === "json"
      ? jsonText.trim() !== ""
      : draftValid(currentDraft, !advancedArgs && Boolean(cmdLineError));

  const parseServerIntoDraft = (
    server: ParsedMcpServer,
  ):
    | { ok: true; draft: ResolvedDraft; extraFields: Record<string, unknown> }
    | { ok: false; error: string } => {
    if (initial && server.kind !== initial.kind) {
      return { ok: false, error: t("capabilities:mcp.jsonKindImmutable") };
    }
    const envRes = recordToValueRefs(server.env, secretsByName, secretIds);
    const headerRes = recordToValueRefs(server.headers, secretsByName, secretIds);
    const unresolved = [...envRes.unresolvedSecretNames, ...headerRes.unresolvedSecretNames];
    if (unresolved.length > 0) {
      return {
        ok: false,
        error: t("capabilities:mcp.pasteMany.unresolvedSecret", { names: unresolved.join(", ") }),
      };
    }
    const ambiguous = [...envRes.ambiguousSecretNames, ...headerRes.ambiguousSecretNames];
    if (ambiguous.length > 0) {
      return {
        ok: false,
        error: t("capabilities:mcp.pasteMany.ambiguousSecret", { names: ambiguous.join(", ") }),
      };
    }
    const nextArgs = server.args ?? [];
    const nextDraft: ResolvedDraft = {
      ...currentDraft,
      name: initial ? initial.name : server.name || currentDraft.name,
      kind: initial ? initial.kind : server.kind,
      command: server.kind === "stdio" ? (server.command ?? "") : currentDraft.command,
      argsText: server.kind === "stdio" ? nextArgs.join("\n") : currentDraft.argsText,
      env: server.kind === "stdio" ? envRes.rows : currentDraft.env,
      url: server.kind === "remote" ? (server.url ?? "") : currentDraft.url,
      transport:
        server.kind === "remote" ? (server.transport ?? "streamable_http") : currentDraft.transport,
      headers: server.kind === "remote" ? headerRes.rows : currentDraft.headers,
    };
    return { ok: true, draft: nextDraft, extraFields: server.extraFields ?? {} };
  };

  const applyDraft = (d: ResolvedDraft, extraFields?: Record<string, unknown>) => {
    setName(d.name);
    setKind(d.kind);
    setCommand(d.command);
    setArgsText(d.argsText);
    const argsList = d.argsText === "" ? [] : d.argsText.split("\n");
    setCmdLineError(null);
    if (!canEditAsSingleLine(argsList)) {
      setAdvancedArgs(true);
    } else {
      setCmdLine(formatCommandLine(d.command, argsList));
    }
    setEnv(d.env);
    setUrl(d.url);
    setTransport(d.transport);
    setHeaders(d.headers);
    if (extraFields !== undefined) {
      setJsonExtraFields(extraFields);
    }
  };

  const resolveJsonDraft = ():
    | { ok: true; draft: ResolvedDraft; extraFields: Record<string, unknown> }
    | { ok: false; error: string } => {
    setJsonManyHint(null);
    const parsed = parseMcpJson(jsonText);
    if (!parsed || parsed.length === 0) {
      return { ok: false, error: t("capabilities:mcp.jsonInvalid") };
    }
    if (parsed.length > 1) {
      if (!initial) setJsonManyHint(parsed);
      return { ok: false, error: t("capabilities:mcp.jsonSingleOnly", { count: parsed.length }) };
    }
    return parseServerIntoDraft(parsed[0]!);
  };

  const switchViewMode = (next: ViewMode) => {
    if (next === viewMode) return;
    if (next === "json") {
      setJsonError(null);
      setJsonManyHint(null);
      const effectiveRemoteUrl =
        kind === "remote" && deliveryMode === "gateway" && remoteMode === "web_search"
          ? url.trim() ||
            webSearchCanonicalUrl(wsProvider, wsProvider === "searxng" ? wsBaseUrl : "")
          : url;
      const formatted = formatMcpJson({
        name,
        kind,
        command,
        args: effectiveArgs,
        env,
        url: effectiveRemoteUrl,
        transport,
        headers,
        secretNamesById,
        secretNameCounts,
        extraFields: jsonExtraFields,
      });
      setJsonText(formatted);
      setJsonBaseline(formatted);
      setViewMode("json");
      return;
    }
    if (viewMode === "json") {
      const res = resolveJsonDraft();
      if (!res.ok) {
        setJsonError(res.error);
        return;
      }
      setJsonError(null);
      applyDraft(res.draft, res.extraFields);
    }
    setViewMode(next);
  };

  const handlePaste = (e: ClipboardEvent<HTMLDivElement>) => {
    if (viewMode !== "form") return;
    const target = e.target as HTMLElement | null;
    if (target?.dataset.mcpJson === "true") return;
    const text = e.clipboardData?.getData("text/plain") ?? "";
    if (!text.includes("{")) return;
    const parsed = parseMcpJson(text);
    if (!parsed || parsed.length === 0) return;
    e.preventDefault();
    if (parsed.length > 1) {
      if (initial) {
        toast.add({
          type: "error",
          title: t("capabilities:mcp.jsonSingleOnly", { count: parsed.length }),
        });
        return;
      }
      setPasteMany(parsed);
      return;
    }
    const res = parseServerIntoDraft(parsed[0]!);
    if (!res.ok) {
      toast.add({ type: "error", title: res.error });
      return;
    }
    applyDraft(res.draft, res.extraFields);
    toast.add({ type: "success", title: t("capabilities:mcp.pasteFilled") });
  };

  const save = useApiMutation({
    mutationFn: (override?: ResolvedDraft) => {
      const d = override ?? currentDraft;
      if (initial) {
        const descriptionChanged = d.description !== (initial.description ?? "");
        const initialAgents = (initial.applicable_agents as AgentKind[] | undefined) ?? [];
        const agentsChanged =
          d.agents.length !== initialAgents.length ||
          [...d.agents].sort().join("\0") !== [...initialAgents].sort().join("\0");

        const initialArgs = initial.stdio?.args ?? [];
        const initialArgsText = initialArgs.join("\n");
        const argsChanged = d.argsText !== initialArgsText;
        const stdioConfigChanged =
          d.kind === "stdio" &&
          (d.command !== (initial.stdio?.command ?? "") ||
            argsChanged ||
            JSON.stringify(d.env) !== JSON.stringify(initial.stdio?.env ?? []) ||
            JSON.stringify(d.install ?? null) !== JSON.stringify(initial.stdio?.install ?? null));
        const editedArgs = d.argsText === "" ? [] : d.argsText.split("\n");
        const patchStdio = stdioConfigChanged
          ? {
              command: d.command.trim(),
              args: argsChanged ? editedArgs : initialArgs,
              env: d.env,
              install: d.install ?? undefined,
            }
          : undefined;

        const buildGatewayRemote = (): components["schemas"]["McpRemote"] => {
          if (d.remoteMode === "web_search") {
            const baseUrl = d.wsProvider === "searxng" ? d.wsBaseUrl.trim() : "";
            return {
              url: webSearchCanonicalUrl(d.wsProvider, baseUrl),
              transport: "streamable_http",
              headers: [],
              builtin_web_search: {
                provider: d.wsProvider,
                ...(d.wsSecretId ? { secret_id: d.wsSecretId } : {}),
                ...(baseUrl ? { base_url: baseUrl } : {}),
                max_results: d.wsMaxResults,
              },
            };
          }
          if (d.remoteMode === "oauth") {
            const scopes = parseScopes(d.oauthScopesText);
            return {
              url: d.url,
              transport: d.transport,
              headers: d.headers,
              oauth: {
                ...(d.oauthIssuerUrl.trim() ? { issuer_url: d.oauthIssuerUrl.trim() } : {}),
                authorization_url: d.oauthAuthUrl.trim(),
                token_url: d.oauthTokenUrl.trim(),
                client_id: d.oauthClientId.trim(),
                ...(d.oauthClientSecretId ? { client_secret_id: d.oauthClientSecretId } : {}),
                ...(scopes.length > 0 ? { scopes } : {}),
                token_scope: d.oauthTokenScope,
              },
            };
          }
          return { url: d.url, transport: d.transport, headers: d.headers };
        };

        const initialDeliveryMode = initial.delivery_mode ?? "direct";
        const modeChanged = d.kind === "remote" && d.deliveryMode !== initialDeliveryMode;
        const nextGatewayRemote =
          d.kind === "remote" && d.deliveryMode === "gateway" ? buildGatewayRemote() : undefined;
        const initialRemoteCompare = initial.remote
          ? {
              url: initial.remote.url,
              transport: initial.remote.transport,
              headers: initial.remote.headers ?? [],
              builtin_web_search: initial.remote.builtin_web_search ?? undefined,
              oauth: initial.remote.oauth ?? undefined,
            }
          : null;
        const nextRemoteCompare =
          d.kind === "remote"
            ? nextGatewayRemote
              ? {
                  url: nextGatewayRemote.url,
                  transport: nextGatewayRemote.transport,
                  headers: nextGatewayRemote.headers ?? [],
                  builtin_web_search: nextGatewayRemote.builtin_web_search ?? undefined,
                  oauth: nextGatewayRemote.oauth ?? undefined,
                }
              : {
                  url: d.url,
                  transport: d.transport,
                  headers: d.headers,
                  builtin_web_search: undefined,
                  oauth: undefined,
                }
            : null;
        const remoteConfigChanged =
          d.kind === "remote" &&
          (modeChanged ||
            JSON.stringify(nextRemoteCompare) !== JSON.stringify(initialRemoteCompare));
        const nextDisabledTools = parseDisabledTools(d.disabledToolsText);
        const initialDisabledTools = initial.disabled_tools ?? [];
        const disabledToolsChanged =
          JSON.stringify(nextDisabledTools) !== JSON.stringify(initialDisabledTools);

        if (
          d.kind === "remote" &&
          d.deliveryMode === "gateway" &&
          (modeChanged ||
            (remoteConfigChanged && (d.remoteMode === "web_search" || d.remoteMode === "oauth")))
        ) {
          return api.mcpServers.updateGateway({
            headers: { "X-OpenGent-Tenant": tenant },
            path: { mcp_server: initial.id },
            body: {
              ...(descriptionChanged ? { description: d.description } : {}),
              remote: nextGatewayRemote!,
              ...(disabledToolsChanged ? { disabled_tools: nextDisabledTools } : {}),
              expected_config_version: initial.config_version,
              ...(agentsChanged ? { applicable_agents: d.agents } : {}),
            },
          });
        }
        const patchRemote = remoteConfigChanged
          ? (nextGatewayRemote ?? { url: d.url, transport: d.transport, headers: d.headers })
          : undefined;
        if (stdioConfigChanged || remoteConfigChanged || disabledToolsChanged) {
          return api.mcpServers.updateConfig({
            headers: { "X-OpenGent-Tenant": tenant },
            path: { mcp_server: initial.id },
            body: {
              expected_config_version: initial.config_version,
              ...(descriptionChanged ? { description: d.description } : {}),
              ...(patchStdio ? { stdio: patchStdio } : {}),
              ...(patchRemote ? { remote: patchRemote } : {}),
              ...(disabledToolsChanged ? { disabled_tools: nextDisabledTools } : {}),
              ...(modeChanged ? { delivery_mode: "direct" as const } : {}),
              ...(agentsChanged ? { applicable_agents: d.agents } : {}),
            },
          });
        }
        return api.mcpServers.update({
          headers: { "X-OpenGent-Tenant": tenant },
          path: { mcp_server: initial.id },
          body: {
            ...(descriptionChanged ? { description: d.description } : {}),
            ...(agentsChanged ? { applicable_agents: d.agents } : {}),
          },
        });
      }
      const nextDisabledTools = parseDisabledTools(d.disabledToolsText);
      const stdio =
        d.kind === "stdio"
          ? {
              command: d.command.trim(),
              args: parseCreateArgs(d.argsText),
              env: d.env,
              install: d.install ?? undefined,
            }
          : undefined;
      if (d.kind === "remote" && d.deliveryMode === "gateway") {
        let gatewayRemote: components["schemas"]["McpRemote"];
        if (d.remoteMode === "web_search") {
          const baseUrl = d.wsProvider === "searxng" ? d.wsBaseUrl.trim() : "";
          gatewayRemote = {
            url: webSearchCanonicalUrl(d.wsProvider, baseUrl),
            transport: "streamable_http",
            headers: [],
            builtin_web_search: {
              provider: d.wsProvider,
              ...(d.wsSecretId ? { secret_id: d.wsSecretId } : {}),
              ...(baseUrl ? { base_url: baseUrl } : {}),
              max_results: d.wsMaxResults,
            },
          };
        } else if (d.remoteMode === "oauth") {
          const scopes = parseScopes(d.oauthScopesText);
          gatewayRemote = {
            url: d.url,
            transport: d.transport,
            headers: d.headers,
            oauth: {
              ...(d.oauthIssuerUrl.trim() ? { issuer_url: d.oauthIssuerUrl.trim() } : {}),
              authorization_url: d.oauthAuthUrl.trim(),
              token_url: d.oauthTokenUrl.trim(),
              client_id: d.oauthClientId.trim(),
              ...(d.oauthClientSecretId ? { client_secret_id: d.oauthClientSecretId } : {}),
              ...(scopes.length > 0 ? { scopes } : {}),
              token_scope: d.oauthTokenScope,
            },
          };
        } else {
          gatewayRemote = { url: d.url, transport: d.transport, headers: d.headers };
        }
        return api.mcpServers.createGateway({
          headers: { "X-OpenGent-Tenant": tenant },
          body: {
            scope,
            project_id: projectId,
            name: d.name.trim(),
            description: d.description,
            remote: gatewayRemote,
            ...(nextDisabledTools.length > 0 ? { disabled_tools: nextDisabledTools } : {}),
            applicable_agents: d.agents,
            mode: d.mode,
          },
        });
      }
      const directRemote =
        d.kind === "remote"
          ? { url: d.url, transport: d.transport, headers: d.headers }
          : undefined;
      return api.mcpServers.create({
        headers: { "X-OpenGent-Tenant": tenant },
        body: {
          scope,
          project_id: projectId,
          name: d.name.trim(),
          description: d.description,
          kind: d.kind,
          stdio,
          remote: directRemote,
          ...(nextDisabledTools.length > 0 ? { disabled_tools: nextDisabledTools } : {}),
          applicable_agents: d.agents,
          mode: d.mode,
        },
      });
    },
    invalidate: [capKeys.all(tenant)],
    success: initial ? t("capabilities:mcp.updated") : t("capabilities:mcp.created"),
    onSuccess: (m) => {
      onClose();
      onCreated?.(m);
    },
    toastError: false,
  });

  const closeGuard = useDirtyGuard({
    dirty: isDirty,
    onClose,
    blocked: save.isPending,
  });

  if (pasteMany) {
    return (
      <McpPasteManyDialog
        tenant={tenant}
        projectId={projectId}
        servers={pasteMany}
        existingNames={existingNames}
        loadingExisting={existingMcps.isLoading}
        secrets={secretOptions}
        onClose={() => setPasteMany(null)}
        onDone={() => {
          setPasteMany(null);
          onClose();
        }}
      />
    );
  }

  const handleSave = () => {
    setError(null);
    if (viewMode === "json") {
      const res = resolveJsonDraft();
      if (!res.ok) {
        setJsonError(res.error);
        return;
      }
      setJsonError(null);
      if (hasBlockedCreds(res.draft.kind, res.draft.url, res.draft.headers, res.draft.env)) {
        applyDraft(res.draft, res.extraFields);
        setViewMode("form");
        toast.add({
          type: "info",
          title: t("capabilities:mcp.switchedForSecrets"),
        });
        return;
      }
      if (!draftValid(res.draft, false)) {
        setJsonError(t("capabilities:mcp.jsonValidationFailed"));
        return;
      }
      applyDraft(res.draft, res.extraFields);
      save.mutate(res.draft, { onError: setError });
      return;
    }
    save.mutate(undefined, { onError: setError });
  };

  return (
    <Dialog open onOpenChange={closeGuard.onOpenChange}>
      <DialogContent
        className="sm:max-w-2xl"
        initialFocus={initial ? descRef : nameRef}
        onPaste={handlePaste}
      >
        <DialogHeader className="flex-row items-center justify-between gap-3 pr-8">
          <DialogTitle>
            {initial
              ? t("capabilities:mcp.edit", { name: initial.name })
              : t("capabilities:mcp.create")}
          </DialogTitle>
          <ToggleGroup
            variant="outline"
            size="sm"
            aria-label={t("capabilities:mcp.viewMode")}
            value={[viewMode]}
            onValueChange={(v) => {
              if (v[0]) switchViewMode(v[0] as ViewMode);
            }}
          >
            <ToggleGroupItem value="form">{t("capabilities:mcp.views.form")}</ToggleGroupItem>
            <ToggleGroupItem value="json">{t("capabilities:mcp.views.json")}</ToggleGroupItem>
            {!initial ? (
              <ToggleGroupItem value="market">{t("capabilities:mcp.views.market")}</ToggleGroupItem>
            ) : null}
          </ToggleGroup>
        </DialogHeader>

        {viewMode === "market" ? (
          <CapabilityDiscoverSection
            tenant={tenant}
            projectId={projectId}
            kind="mcp"
            compact
            onInstalled={onClose}
            onAddCustomMcp={(c) => {
              setName(c.name);
              setKind("remote");
              setUrl(c.url ?? "");
              setTransport(c.transport ?? "streamable_http");
              setDeliveryMode("gateway");
              setViewMode("form");
            }}
          />
        ) : viewMode === "json" ? (
          <div className="flex max-h-[65vh] flex-col gap-4 overflow-y-auto pr-1">
            {error ? <ErrorAlert error={error} /> : null}
            {jsonError ? (
              <Alert variant="destructive">
                <AlertDescription className="flex flex-wrap items-center justify-between gap-2">
                  <span>{jsonError}</span>
                  {jsonManyHint ? (
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      onClick={() => setPasteMany(jsonManyHint)}
                    >
                      {t("capabilities:mcp.pasteMany.openFromJson", { count: jsonManyHint.length })}
                    </Button>
                  ) : null}
                </AlertDescription>
              </Alert>
            ) : null}
            <Field>
              <FieldLabel htmlFor="mcp-json-editor">{t("capabilities:mcp.jsonLabel")}</FieldLabel>
              <Textarea
                id="mcp-json-editor"
                data-mcp-json="true"
                rows={12}
                className="font-mono text-xs"
                value={jsonText}
                onChange={(e) => {
                  setJsonText(e.target.value);
                  setJsonError(null);
                  setJsonManyHint(null);
                }}
              />
              <FieldDescription>{t("capabilities:mcp.jsonHelp")}</FieldDescription>
              {jsonServers?.length === 1 && <McpNameWarning name={jsonServers[0]!.name || name} />}
            </Field>
            <AgentPicker
              tenant={tenant}
              capability="mcp"
              idPrefix="mcp-agent-json"
              value={agents}
              onChange={setAgents}
            />
          </div>
        ) : (
          <div className="max-h-[65vh] overflow-y-auto pr-1">
            <FieldGroup>
              {error ? <ErrorAlert error={error} /> : null}
              {managedOnly || initial ? (
                <Alert data-testid="mcp-managed-policy-guidance">
                  <LockIcon className="text-muted-foreground" />
                  <AlertTitle>
                    {managedOnly
                      ? t("capabilities:mcp.managedPolicy.managedOnlyTitle")
                      : t("capabilities:mcp.managedPolicy.lockedTitle")}
                  </AlertTitle>
                  <AlertDescription>
                    {managedOnly
                      ? t("capabilities:mcp.managedPolicy.managedOnlyDescription")
                      : t("capabilities:mcp.managedPolicy.lockedDescription")}
                  </AlertDescription>
                </Alert>
              ) : null}
              {Object.keys(jsonExtraFields).length > 0 ? (
                <Alert data-testid="mcp-preserved-json-fields">
                  <AlertDescription>
                    {t("capabilities:mcp.preservedJsonFields", {
                      keys: Object.keys(jsonExtraFields).join(", "),
                    })}
                  </AlertDescription>
                </Alert>
              ) : null}
              {!initial ? (
                <p className="text-xs text-muted-foreground">{t("capabilities:mcp.pasteHint")}</p>
              ) : null}
              <div className="grid gap-3 sm:grid-cols-2">
                <Field>
                  <FieldLabel htmlFor="mcp-name">{t("capabilities:fields.name")}</FieldLabel>
                  <Input
                    ref={nameRef}
                    id="mcp-name"
                    className="font-mono"
                    disabled={Boolean(initial)}
                    value={name}
                    onChange={(e) => setName(e.target.value)}
                  />
                  {!initial && <McpNameWarning name={name} />}
                </Field>
                <Field>
                  <FieldLabel htmlFor="mcp-description">
                    {t("capabilities:fields.description")}
                  </FieldLabel>
                  <Input
                    ref={descRef}
                    id="mcp-description"
                    maxLength={CAPABILITY_DESCRIPTION_MAX}
                    value={description}
                    onChange={(e) => setDescription(e.target.value)}
                  />
                </Field>
              </div>
              <Field>
                <FieldLabel>{t("capabilities:mcp.kind")}</FieldLabel>
                <ToggleGroup
                  variant="outline"
                  size="sm"
                  aria-label={t("capabilities:mcp.kind")}
                  disabled={Boolean(initial)}
                  value={[kind]}
                  onValueChange={(v) => v[0] && setKind(v[0] as "stdio" | "remote")}
                >
                  <ToggleGroupItem value="stdio">
                    {t("capabilities:mcp.kinds.stdio")}
                  </ToggleGroupItem>
                  <ToggleGroupItem value="remote">
                    {t("capabilities:mcp.kinds.remote")}
                  </ToggleGroupItem>
                </ToggleGroup>
              </Field>
              {kind === "stdio" ? (
                <McpStdioFields
                  tenant={tenant}
                  projectId={projectId}
                  serverName={name}
                  editing={Boolean(initial)}
                  advancedArgs={advancedArgs}
                  onAdvancedArgsChange={setAdvancedArgs}
                  canUseSingleLine={canUseSingleLine}
                  cmdLine={cmdLine}
                  onCmdLineChange={setCmdLine}
                  cmdLineError={cmdLineError}
                  onCmdLineErrorChange={setCmdLineError}
                  command={command}
                  onCommandChange={setCommand}
                  argsText={argsText}
                  onArgsTextChange={setArgsText}
                  effectiveArgs={effectiveArgs}
                  detectedInstall={detectedInstall}
                  install={install}
                  onInstallChange={setInstall}
                  env={env}
                  onEnvChange={setEnv}
                  secretOptions={secretOptions}
                  legacyPlaintextKeys={legacyStdioPlaintextKeys}
                />
              ) : (
                <McpRemoteFields
                  tenant={tenant}
                  projectId={projectId}
                  initial={initial}
                  serverName={name}
                  deliveryMode={deliveryMode}
                  onDeliveryModeChange={setDeliveryMode}
                  remoteMode={remoteMode}
                  onRemoteModeChange={setRemoteMode}
                  url={url}
                  onUrlChange={setUrl}
                  transport={transport}
                  onTransportChange={setTransport}
                  wsProvider={wsProvider}
                  onWsProviderChange={setWsProvider}
                  wsSecretId={wsSecretId}
                  onWsSecretIdChange={setWsSecretId}
                  wsBaseUrl={wsBaseUrl}
                  onWsBaseUrlChange={setWsBaseUrl}
                  wsMaxResultsText={wsMaxResultsText}
                  onWsMaxResultsTextChange={setWsMaxResultsText}
                  oauthIssuerUrl={oauthIssuerUrl}
                  onOauthIssuerUrlChange={setOauthIssuerUrl}
                  oauthAuthUrl={oauthAuthUrl}
                  onOauthAuthUrlChange={setOauthAuthUrl}
                  oauthTokenUrl={oauthTokenUrl}
                  onOauthTokenUrlChange={setOauthTokenUrl}
                  oauthClientId={oauthClientId}
                  onOauthClientIdChange={setOauthClientId}
                  oauthClientSecretId={oauthClientSecretId}
                  onOauthClientSecretIdChange={setOauthClientSecretId}
                  oauthScopesText={oauthScopesText}
                  onOauthScopesTextChange={setOauthScopesText}
                  oauthTokenScope={oauthTokenScope}
                  onOauthTokenScopeChange={setOauthTokenScope}
                  discoveringOAuth={discoveringOAuth}
                  onDiscoveringOAuthChange={setDiscoveringOAuth}
                  headers={headers}
                  onHeadersChange={setHeaders}
                  secretOptions={secretOptions}
                  legacyPlaintextKeys={legacyPlaintextKeys}
                  onError={setError}
                />
              )}
              <McpDisabledToolsField
                tenant={tenant}
                initial={initial}
                disabledToolsText={disabledToolsText}
                onDisabledToolsTextChange={setDisabledToolsText}
                discoveringTools={discoveringTools}
                onDiscoveringToolsChange={setDiscoveringTools}
                discoveredTools={discoveredTools}
                onDiscoveredToolsChange={setDiscoveredTools}
                discoveredTruncated={discoveredTruncated}
                onDiscoveredTruncatedChange={setDiscoveredTruncated}
                onError={setError}
              />
              <AgentPicker
                tenant={tenant}
                capability="mcp"
                idPrefix="mcp-agent"
                value={agents}
                onChange={setAgents}
              />
              {initial ? null : (
                <Field>
                  <FieldLabel>{t("capabilities:fields.mode")}</FieldLabel>
                  <ToggleGroup
                    variant="outline"
                    size="sm"
                    aria-label={t("capabilities:fields.mode")}
                    value={[mode]}
                    onValueChange={(v) => v[0] && setMode(v[0] as "default" | "optional")}
                  >
                    <ToggleGroupItem value="default">
                      {t("capabilities:modes.default")}
                    </ToggleGroupItem>
                    <ToggleGroupItem value="optional">
                      {t("capabilities:modes.optional")}
                    </ToggleGroupItem>
                  </ToggleGroup>
                </Field>
              )}
            </FieldGroup>
          </div>
        )}

        <DialogFooter>
          <Button variant="outline" disabled={save.isPending} onClick={closeGuard.requestClose}>
            {viewMode === "market" ? t("common:actions.close") : t("common:actions.cancel")}
          </Button>
          {viewMode !== "market" ? (
            <Button disabled={!valid || save.isPending} onClick={handleSave}>
              {save.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("common:actions.save")}
            </Button>
          ) : null}
        </DialogFooter>
      </DialogContent>
      <ConfirmDialog {...closeGuard.confirmProps} />
    </Dialog>
  );
}
