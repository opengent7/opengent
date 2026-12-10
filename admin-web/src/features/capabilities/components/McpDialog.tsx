import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { ChevronDownIcon, ChevronUpIcon, SparklesIcon } from "lucide-react";
import { type ClipboardEvent, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import { toast } from "~/components/ui/toast";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { capKeys, mcpQuery } from "~/features/capabilities/api";
import { AgentPicker, type AgentKind } from "~/features/capabilities/components/AgentPicker";
import {
  CapabilityDiscoverSection,
  type CustomMcpPrefill,
} from "~/features/capabilities/components/CapabilityDiscoverSection";
import { McpPasteManyDialog } from "~/features/capabilities/components/McpPasteManyDialog";
import {
  legacyPlaintextKey,
  ValueRows,
  type ValueRef,
} from "~/features/capabilities/components/ValueRows";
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
  splitCommandLine,
} from "~/features/capabilities/mcpPaste";
import { detectSensitiveCredential, filterMcpSecrets } from "~/features/capabilities/secretFilter";
import { secretsQuery } from "~/features/config/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type Mcp = components["schemas"]["McpServer"];
type Install = { type: "npm" | "pypi"; package: string; version: string };
type ViewMode = "form" | "json" | "market";
type RemoteMode = "standard" | "oauth" | "web_search";
type WebSearchProvider = "tavily" | "brave" | "exa" | "searxng";
type OAuthTokenScope = "shared" | "per_user";
const NO_INSTALL = "__none__";
const NO_SECRET = "__none__";

function webSearchCanonicalUrl(provider: WebSearchProvider, baseUrl: string): string {
  const b = baseUrl.trim();
  if (b) return b;
  if (provider === "tavily") return "https://api.tavily.com/search";
  if (provider === "brave") return "https://api.search.brave.com/res/v1/web/search";
  if (provider === "exa") return "https://api.exa.ai/search";
  return "";
}

function parseScopes(raw: string): string[] {
  return [
    ...new Set(
      raw
        .split(/[\s,]+/)
        .map((s) => s.trim())
        .filter(Boolean),
    ),
  ];
}

function parseDisabledTools(raw: string): string[] {
  return [
    ...new Set(
      raw
        .split(/[\r\n,，]+/)
        .map((s) => s.trim())
        .filter(Boolean),
    ),
  ];
}

function sameOriginUrl(a: string | undefined, b: string | undefined): boolean {
  if (!a || !b) return false;
  try {
    return new URL(a).origin === new URL(b).origin;
  } catch {
    return false;
  }
}

type ResolvedDraft = {
  name: string;
  description: string;
  kind: "stdio" | "remote";
  command: string;
  argsText: string;
  env: ValueRef[];
  install: Install | null;
  url: string;
  transport: "streamable_http" | "sse";
  deliveryMode: "direct" | "gateway";
  remoteMode: RemoteMode;
  wsProvider: WebSearchProvider;
  wsSecretId: string;
  wsBaseUrl: string;
  wsMaxResults: number;
  oauthIssuerUrl: string;
  oauthAuthUrl: string;
  oauthTokenUrl: string;
  oauthClientId: string;
  oauthClientSecretId: string;
  oauthScopesText: string;
  oauthTokenScope: OAuthTokenScope;
  headers: ValueRef[];
  disabledToolsText: string;
  agents: AgentKind[];
  mode: "default" | "optional";
};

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
  const scope = projectId ? "project" : "tenant";
  const nameRef = useRef<HTMLInputElement>(null);
  const descRef = useRef<HTMLInputElement>(null);

  const secrets = useQuery(
    secretsQuery(tenant, projectId ? { project_id: projectId } : { scope: "tenant" }),
  );
  const [pasteMany, setPasteMany] = useState<ParsedMcpServer[] | null>(null);
  const existingMcps = useQuery({
    ...mcpQuery(tenant, projectId),
    enabled: pasteMany !== null,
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
  const [cmdLineError, setCmdLineError] = useState<"unclosed_quote" | "shell_operator" | null>(
    null,
  );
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
  const [wsMaxResults, setWsMaxResults] = useState<number>(
    initial?.remote?.builtin_web_search?.max_results ?? 5,
  );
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

  const secretOptions = (() => {
    const allowed = filterMcpSecrets(secrets.data?.items, { scope, projectId });
    const byId = new Map(allowed.map((s) => [s.id, { id: s.id, name: s.name }]));
    // 保留编辑态已引用的历史密钥标签，避免筛选收紧后下拉显示为空。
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
  ]);
  // 初始化后的快照作为未保存修改的基线；切到 JSON 视图未做改动不视为脏数据。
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
        detectSensitiveCredential(e.name, e.value ?? "", "env") === "block",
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
      const canonical = webSearchCanonicalUrl(d.wsProvider, d.wsBaseUrl);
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

  const valid =
    viewMode === "json"
      ? jsonText.trim() !== ""
      : draftValid(currentDraft, !advancedArgs && Boolean(cmdLineError));

  const parseServerIntoDraft = (
    server: ParsedMcpServer,
  ): { ok: true; draft: ResolvedDraft } | { ok: false; error: string } => {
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
    return { ok: true, draft: nextDraft };
  };

  const applyDraft = (d: ResolvedDraft) => {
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
  };

  const resolveJsonDraft = ():
    | { ok: true; draft: ResolvedDraft }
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
      const formatted = formatMcpJson({
        name,
        kind,
        command,
        args: effectiveArgs,
        env,
        url,
        transport,
        headers,
        secretNamesById,
        secretNameCounts,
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
      applyDraft(res.draft);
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
    applyDraft(res.draft);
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
        // 编辑已有 stdio 参数时保留每行空串与前后空白，避免改动某行时误改兄弟参数。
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
            return {
              url: webSearchCanonicalUrl(d.wsProvider, d.wsBaseUrl),
              transport: "streamable_http",
              headers: [],
              builtin_web_search: {
                provider: d.wsProvider,
                ...(d.wsSecretId ? { secret_id: d.wsSecretId } : {}),
                ...(d.wsBaseUrl.trim() ? { base_url: d.wsBaseUrl.trim() } : {}),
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
        // 配置变更走带乐观锁的 /config（旧控制面 404，防滚动升级静默丢弃版本校验）；未切模式时省略 delivery_mode 保留原值。
        const patchRemote = remoteConfigChanged
          ? (nextGatewayRemote ?? { url: d.url, transport: d.transport, headers: d.headers })
          : undefined;
        if (stdioConfigChanged || remoteConfigChanged || disabledToolsChanged) {
          return api.mcpServers.updateConfig({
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
          gatewayRemote = {
            url: webSearchCanonicalUrl(d.wsProvider, d.wsBaseUrl),
            transport: "streamable_http",
            headers: [],
            builtin_web_search: {
              provider: d.wsProvider,
              ...(d.wsSecretId ? { secret_id: d.wsSecretId } : {}),
              ...(d.wsBaseUrl.trim() ? { base_url: d.wsBaseUrl.trim() } : {}),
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
        applyDraft(res.draft);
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
      applyDraft(res.draft);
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
                <>
                  {!advancedArgs ? (
                    <Field data-invalid={Boolean(cmdLineError)}>
                      <div className="flex items-center justify-between gap-2">
                        <FieldLabel htmlFor="mcp-command">
                          {t("capabilities:mcp.command")}
                        </FieldLabel>
                        <button
                          type="button"
                          className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
                          onClick={() => {
                            setCmdLineError(null);
                            setAdvancedArgs(true);
                          }}
                        >
                          <ChevronDownIcon className="size-3.5" />
                          {t("capabilities:mcp.expandArgs")}
                        </button>
                      </div>
                      <Input
                        id="mcp-command"
                        className="font-mono"
                        placeholder="npx -y @acme/mcp@1.2.3"
                        value={cmdLine}
                        onChange={(e) => {
                          const next = e.target.value;
                          setCmdLine(next);
                          const split = splitCommandLine(next);
                          if (split.ok) {
                            setCmdLineError(null);
                            setCommand(split.command);
                            setArgsText(split.args.join("\n"));
                          } else {
                            setCmdLineError(split.reason);
                          }
                        }}
                      />
                      <FieldDescription>{t("capabilities:mcp.commandLineHelp")}</FieldDescription>
                      {cmdLineError ? (
                        <FieldError>
                          {t(`capabilities:mcp.commandLineErrors.${cmdLineError}`)}
                        </FieldError>
                      ) : null}
                    </Field>
                  ) : (
                    <>
                      <Field>
                        <div className="flex items-center justify-between gap-2">
                          <FieldLabel htmlFor="mcp-command">
                            {t("capabilities:mcp.command")}
                          </FieldLabel>
                          {canUseSingleLine ? (
                            <button
                              type="button"
                              className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
                              onClick={() => {
                                setCmdLine(formatCommandLine(command, effectiveArgs));
                                setCmdLineError(null);
                                setAdvancedArgs(false);
                              }}
                            >
                              <ChevronUpIcon className="size-3.5" />
                              {t("capabilities:mcp.collapseArgs")}
                            </button>
                          ) : null}
                        </div>
                        <Input
                          id="mcp-command"
                          className="font-mono"
                          placeholder="npx"
                          value={command}
                          onChange={(e) => setCommand(e.target.value)}
                          onPaste={(e) => {
                            if (initial || argsText.trim() !== "") return;
                            const pasted = e.clipboardData?.getData("text/plain") ?? "";
                            if (!/\s/.test(pasted.trim()) || pasted.includes("{")) return;
                            const split = splitCommandLine(pasted);
                            if (split.ok && split.args.length > 0) {
                              e.preventDefault();
                              setCommand(split.command);
                              setArgsText(split.args.join("\n"));
                            }
                          }}
                        />
                      </Field>
                      <Field>
                        <FieldLabel htmlFor="mcp-args">{t("capabilities:mcp.args")}</FieldLabel>
                        <Textarea
                          id="mcp-args"
                          rows={3}
                          className="font-mono"
                          placeholder={"-y\n@acme/mcp@1.2.3"}
                          value={argsText}
                          onChange={(e) => setArgsText(e.target.value)}
                        />
                        <FieldDescription>{t("capabilities:mcp.argsHelp")}</FieldDescription>
                      </Field>
                    </>
                  )}
                  {detectedInstall ? (
                    <button
                      type="button"
                      className="inline-flex w-fit items-center gap-1.5 rounded-md border bg-muted/40 px-2.5 py-1 text-xs text-foreground hover:bg-muted"
                      onClick={() => setInstall(detectedInstall)}
                    >
                      <SparklesIcon className="size-3.5 text-primary" />
                      {t("capabilities:mcp.detectedInstallHint", {
                        type: detectedInstall.type === "npm" ? "npm" : "PyPI",
                        pkg: detectedInstall.package,
                        version: detectedInstall.version,
                      })}
                    </button>
                  ) : null}
                  <Field>
                    <FieldLabel>{t("capabilities:mcp.install")}</FieldLabel>
                    <div className="flex flex-wrap gap-2">
                      <OptionSelect
                        className="w-auto min-w-28"
                        label={t("capabilities:mcp.installType")}
                        value={install?.type ?? NO_INSTALL}
                        options={[
                          { value: NO_INSTALL, label: t("capabilities:mcp.noInstall") },
                          { value: "npm", label: "npm" },
                          { value: "pypi", label: "PyPI" },
                        ]}
                        onChange={(v) =>
                          setInstall(
                            v === NO_INSTALL
                              ? null
                              : {
                                  type: v as Install["type"],
                                  package: install?.package ?? "",
                                  version: install?.version ?? "",
                                },
                          )
                        }
                      />
                      {install ? (
                        <>
                          <Input
                            aria-label={t("capabilities:mcp.package")}
                            className="w-56 font-mono"
                            placeholder="@acme/mcp"
                            value={install.package}
                            onChange={(e) => setInstall({ ...install, package: e.target.value })}
                          />
                          <Input
                            aria-label={t("capabilities:mcp.version")}
                            className="w-28 font-mono"
                            placeholder="1.2.3"
                            value={install.version}
                            onChange={(e) => setInstall({ ...install, version: e.target.value })}
                          />
                        </>
                      ) : null}
                    </div>
                    <FieldDescription>{t("capabilities:mcp.installHelp")}</FieldDescription>
                  </Field>
                  <Field>
                    <FieldLabel>{t("capabilities:mcp.env")}</FieldLabel>
                    <ValueRows
                      label={t("capabilities:mcp.env")}
                      rows={env}
                      onChange={setEnv}
                      secrets={secretOptions}
                      namePlaceholder="API_TOKEN"
                      tenant={tenant}
                      projectId={projectId}
                      serverName={name}
                      fieldKind="env"
                    />
                  </Field>
                </>
              ) : (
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
                        setDeliveryMode(next);
                        if (next === "direct") setRemoteMode("standard");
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
                          setRemoteMode(next);
                          if (next === "web_search") {
                            setTransport("streamable_http");
                            if (!url) setUrl(webSearchCanonicalUrl(wsProvider, wsBaseUrl));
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
                              setWsProvider(next);
                              setUrl(webSearchCanonicalUrl(next, wsBaseUrl));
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
                            onChange={(v) => setWsSecretId(v === NO_SECRET ? "" : v)}
                          />
                        </Field>
                      </div>
                      <div className="grid gap-3 sm:grid-cols-[1fr_140px]">
                        <Field>
                          <FieldLabel htmlFor="mcp-ws-base-url">
                            {t("capabilities:mcp.webSearch.baseUrl")}
                          </FieldLabel>
                          <Input
                            id="mcp-ws-base-url"
                            className="font-mono"
                            placeholder={
                              wsProvider === "searxng"
                                ? "https://search.example.com"
                                : webSearchCanonicalUrl(wsProvider, "")
                            }
                            value={wsBaseUrl}
                            onChange={(e) => {
                              const next = e.target.value.trim();
                              setWsBaseUrl(next);
                              setUrl(webSearchCanonicalUrl(wsProvider, next));
                            }}
                          />
                          <FieldDescription>
                            {t("capabilities:mcp.webSearch.baseUrlHelp")}
                          </FieldDescription>
                        </Field>
                        <Field>
                          <FieldLabel htmlFor="mcp-ws-max-results">
                            {t("capabilities:mcp.webSearch.maxResults")}
                          </FieldLabel>
                          <Input
                            id="mcp-ws-max-results"
                            type="number"
                            min={1}
                            max={20}
                            value={wsMaxResults}
                            onChange={(e) => {
                              const n = Number.parseInt(e.target.value, 10);
                              setWsMaxResults(Number.isNaN(n) ? 5 : Math.max(1, Math.min(20, n)));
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
                            onChange={(e) => setUrl(e.target.value.trim())}
                          />
                        </Field>
                        <Field>
                          <FieldLabel>{t("capabilities:mcp.transport")}</FieldLabel>
                          <ToggleGroup
                            variant="outline"
                            size="sm"
                            aria-label={t("capabilities:mcp.transport")}
                            value={[transport]}
                            onValueChange={(v) =>
                              v[0] && setTransport(v[0] as "streamable_http" | "sse")
                            }
                          >
                            <ToggleGroupItem value="streamable_http">
                              Streamable HTTP
                            </ToggleGroupItem>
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
                                onClick={async () => {
                                  setDiscoveringOAuth(true);
                                  try {
                                    const res = await api.mcpServers.discoverOAuth({
                                      path: { mcp_server: initial.id },
                                    });
                                    if (res.issuer_url) setOauthIssuerUrl(res.issuer_url);
                                    if (res.authorization_url)
                                      setOauthAuthUrl(res.authorization_url);
                                    if (res.token_url) setOauthTokenUrl(res.token_url);
                                    if (res.scopes?.length)
                                      setOauthScopesText(res.scopes.join(" "));
                                    toast.add({
                                      type: "success",
                                      title: t("capabilities:mcp.oauth.discoverSuccess"),
                                    });
                                  } catch (err) {
                                    setError(err);
                                  } finally {
                                    setDiscoveringOAuth(false);
                                  }
                                }}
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
                                onChange={(e) => setOauthAuthUrl(e.target.value.trim())}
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
                                onChange={(e) => setOauthTokenUrl(e.target.value.trim())}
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
                                onChange={(e) => setOauthClientId(e.target.value)}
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
                                onChange={(v) => setOauthClientSecretId(v === NO_SECRET ? "" : v)}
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
                                onChange={(e) => setOauthScopesText(e.target.value)}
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
                                onChange={(v) => setOauthTokenScope(v as OAuthTokenScope)}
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
                              onChange={(e) => setOauthIssuerUrl(e.target.value.trim())}
                            />
                          </Field>
                        </div>
                      ) : null}
                      <Field>
                        <FieldLabel>{t("capabilities:mcp.headers")}</FieldLabel>
                        <ValueRows
                          label={t("capabilities:mcp.headers")}
                          rows={headers}
                          onChange={setHeaders}
                          secrets={secretOptions}
                          namePlaceholder="Authorization"
                          withPrefix
                          tenant={tenant}
                          projectId={projectId}
                          serverName={name}
                          fieldKind="header"
                          legacyPlaintextKeys={legacyPlaintextKeys}
                        />
                      </Field>
                    </>
                  )}
                </>
              )}
              <Field>
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <FieldLabel htmlFor="mcp-disabled-tools">
                    {t("capabilities:mcp.disabledTools.label")}
                  </FieldLabel>
                  {initial && initial.kind === "remote" ? (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      disabled={discoveringTools}
                      onClick={async () => {
                        setDiscoveringTools(true);
                        try {
                          const res = await api.mcpServers.test({
                            path: { mcp_server: initial.id },
                          });
                          if (!res.ok) {
                            const reason = res.error_class
                              ? t(`capabilities:mcp.errorClasses.${res.error_class}`, {
                                  defaultValue: res.error_class,
                                })
                              : t("capabilities:mcp.errorClasses.internal");
                            toast.add({
                              type: "error",
                              title: t("capabilities:mcp.disabledTools.discoverFailed", {
                                reason: res.status_code
                                  ? `${reason} (HTTP ${res.status_code})`
                                  : reason,
                              }),
                            });
                            return;
                          }
                          setDiscoveredTools(res.tools ?? []);
                          setDiscoveredTruncated(Boolean(res.tools_truncated));
                        } catch (err) {
                          setError(err);
                        } finally {
                          setDiscoveringTools(false);
                        }
                      }}
                    >
                      {discoveringTools ? <Spinner data-icon="inline-start" /> : null}
                      {t(
                        discoveringTools
                          ? "capabilities:mcp.disabledTools.discovering"
                          : "capabilities:mcp.disabledTools.discoverAction",
                      )}
                    </Button>
                  ) : null}
                </div>
                {discoveredTools ? (
                  discoveredTools.length === 0 ? (
                    <p className="text-xs text-muted-foreground">
                      {t("capabilities:mcp.disabledTools.discoveredEmpty")}
                    </p>
                  ) : (
                    <div className="flex flex-col gap-2 rounded-md border bg-muted/20 p-3">
                      <p className="text-xs font-medium text-muted-foreground">
                        {t("capabilities:mcp.disabledTools.discoveredSummary", {
                          count: discoveredTools.length,
                        })}
                      </p>
                      {discoveredTruncated ? (
                        <p className="text-xs text-muted-foreground">
                          {t("capabilities:mcp.disabledTools.discoveredTruncated")}
                        </p>
                      ) : null}
                      <div className="flex max-h-48 flex-col gap-1.5 overflow-y-auto pr-1">
                        {discoveredTools.map((tool) => {
                          const disabledSet = new Set(parseDisabledTools(disabledToolsText));
                          const enabled = !disabledSet.has(tool.name);
                          return (
                            <label
                              key={tool.name}
                              className="flex cursor-pointer items-start gap-2 rounded px-1.5 py-1 text-xs hover:bg-muted/60"
                            >
                              <input
                                type="checkbox"
                                className="mt-0.5 size-3.5 shrink-0"
                                checked={enabled}
                                onChange={(e) => {
                                  const next = new Set(parseDisabledTools(disabledToolsText));
                                  if (e.target.checked) next.delete(tool.name);
                                  else next.add(tool.name);
                                  setDisabledToolsText([...next].join("\n"));
                                }}
                              />
                              <span className="flex min-w-0 flex-col">
                                <span className="font-mono font-medium text-foreground">
                                  {tool.name}
                                </span>
                                {tool.description ? (
                                  <span className="line-clamp-2 text-muted-foreground">
                                    {tool.description}
                                  </span>
                                ) : null}
                              </span>
                            </label>
                          );
                        })}
                      </div>
                    </div>
                  )
                ) : null}
                <Textarea
                  id="mcp-disabled-tools"
                  rows={2}
                  className="font-mono text-xs"
                  placeholder={t("capabilities:mcp.disabledTools.placeholder")}
                  value={disabledToolsText}
                  onChange={(e) => setDisabledToolsText(e.target.value)}
                />
                <FieldDescription>{t("capabilities:mcp.disabledTools.help")}</FieldDescription>
              </Field>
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
